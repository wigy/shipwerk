// Package specwriter runs the module_to_specs agent: for one module of the
// plan, or a work item, it writes implementation specs, which then wait for
// human approval, and asks questions about what it needs to know. It runs
// through the Claude Code CLI with read-only tools in a copy of the
// project's code, so it specifies only what is missing.
package specwriter

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/agentkit"
	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
)

const AgentKey = "module_to_specs"

// Tools let the spec writer read the code and nothing else.
const Tools = "Read,Glob,Grep"

// codeGuide tells the spec writer how to use the code; it is fixed, like the
// output contract.
const codeGuide = `## The code

The working directory holds the project's code: the default branch of each repository, as listed under "Code" in the input. Read the code the work touches before you write specs: find what already exists and specify only what is missing, in terms of the actual files, functions, routes and tables. When the request is already done, or only part of it is missing, say so in the spec's summary and specify only the missing part; when nothing is missing, ask a question instead of writing a spec. You can't change files or run commands, and the copy has no Git history.`

// MaxSpecs caps how many specs one run may add.
const MaxSpecs = 12

const outputContract = `## Output format

Reply with one JSON object and nothing else (no Markdown fences, no commentary):

{
  "specs": [
    {
      "title": "short imperative name of the unit of work",
      "summary": "one or two sentences",
      "plan": "the full spec in Markdown",
      "manual_test": "how a tester checks this spec on the running server, in Markdown (see Manual testing in the input)",
      "depends_on": [the numbers of specs listed under "Specs other work will deliver" that must be merged before this one; empty if none]
    }
  ],
  "questions": [
    {"question": "what you need to know", "reason": "how the answer affects what is built", "suggestion": "the answer you would pick, written so the person can use it as it is"}
  ]
}

Return only new specs, in implementation order. Your own specs are built one after another in that order, so don't list them in depends_on. When you lack information, ask the human instead of guessing. Return specs, questions or both, but at least one of them; use an empty array for the other.
Questions:
- Ask about every choice that is the person's to make: what users or operators would notice (behaviour, limits, how long data is kept, what happens on failure, what has to be set up around the app), what affects security or cost, and what is hard to change later. Give each a suggestion.
- When you can write the spec on your suggestion, do, and say so under "Assumptions"; the person's answer reaches the coding agent and wins. When the answer would change the spec itself, ask and leave the spec for the next run.
- Don't ask about technical details or how modules fit together: decide, from the code and the other specs.
- A spec has no "Open questions" section. What you assumed or decided goes under "Assumptions" in the spec's plan, as statements ("Records are kept for 7 days."), never as questions: whoever approves the spec approves them.
- Do not ask again anything already listed in the input, answered or not, including planning questions.`

// Input is what a spec run is based on.
type Input struct {
	Vision        string
	Decisions     []store.Item
	Milestones    []store.Item
	Repositories  []store.Repository
	Code          []string // where each repository's code is, from Code.Notes
	Module        store.Module
	Modules       []store.Module // the whole plan, to describe neighbours
	Relations     []store.Relation
	ExistingSpecs []store.Spec // already written for this module (or work item)

	// WorkItem, when set, is the feature or bug to write specs for; Module
	// is then the module it belongs to, if any, and Feedback holds the
	// comments of people who rejected earlier specs.
	WorkItem *store.WorkItem
	// Task, when set, is what the service agent does instead (task.go), and
	// TaskNotes what looking at the code beforehand gave.
	Task      *Task
	TaskNotes string
	// Request, when set, is what the project's app sent as WorkItem.
	Request  *store.AppRequest
	Feedback []string

	Questions         []store.Question // asked by the spec writer about this module
	PlanningQuestions []store.Question
	OtherAnswers      []store.Question // to questions about other modules and work items

	// ManualTesting says each spec needs a manual testing section: the
	// project tests work by hand (a person or the QA agent) on a server.
	ManualTesting bool
	// AutomatedTests is the project's automated test level
	// (checkpoint.Tests*).
	AutomatedTests string
	// Telemetry is what the running app reported (telemetry.DB.Brief);
	// empty: nothing.
	Telemetry string
	// Crashes: the project collects crashes, so the code reports every
	// exception it catches (telemetry.CrashReporting).
	Crashes bool
	// OtherSpecs are the specs of other modules and work items that are
	// still to be built (not rejected, not implemented): the spec writer
	// builds on them and may name them in depends_on.
	OtherSpecs []store.Spec
	// AutoAnswers: the project answers the spec writer's questions with its
	// own suggestions (the answer_questions checkpoint).
	AutoAnswers bool
	// QARunner is set when the project's QA server is a QA Runner, which
	// builds each commit as the repository's shipwerk.yml says.
	QARunner *RunnerManifest
	// TestGuide is how to test the running app, by the repositories'
	// manifests (manifest.Guide), as found in the run's copy of the code.
	TestGuide string
}

// RunnerManifest is how a QA Runner project's shipwerk.yml stands.
type RunnerManifest struct {
	Repository string // the repository QA Runner deploys
	// Have is ManifestPresent (with a service section), ManifestMissing, or "" when Shipwerk has no
	// checkout to look in.
	Have string
	// OldName: the file is still called qa-runner.yml.
	OldName bool
	// Pending names a spec, not yet implemented, that creates it.
	Pending string
}

// RunnerManifest.Have values.
const (
	ManifestPresent = "present"
	ManifestMissing = "missing"
)

// MustCreate tells whether this run's first spec must create the manifest.
func (m *RunnerManifest) MustCreate() bool {
	return m != nil && m.Have == ManifestMissing && m.Pending == ""
}

// manifestFormat is shipwerk.yml, for the spec writer.
const manifestFormat = `The format (version 1; parsing is strict: unknown fields are refused). Specs write only the service section and test.guide, and keep the rest as it is:

` + "```yaml" + `
version: 1                 # required
project: ...               # name, description and icon, written by Shipwerk
test:
  command: ...             # written by Shipwerk
  guide: |                 # optional: how to test the running app (accounts, preparing a state, what can't be tested)
    Register an account at /register; no mail is sent.
release: ...               # the changelog's path, written by Shipwerk
service:                   # exactly one service
  build:
    context: .             # default "."; inside the repository
    dockerfile: Dockerfile # default "Dockerfile"; inside the repository
    args: {KEY: value}     # optional build args
  port: 8080               # required: the container port for HTTP traffic
  env:                     # optional static variables (the QA_ prefix is reserved)
    LOG_LEVEL: debug
  ready:                   # optional readiness check, else the port accepting connections
    path: /healthz         # HTTP GET on port
    timeout: 60s           # max 10m
  processes:               # optional extra processes in the same container
    - name: worker
      command: ["./worker"]
  dependencies:
    embedded: [sqlite]     # informational; sqlite is the only value
    sidecars:              # databases QA Runner starts next to it
      - name: db           # [a-z][a-z0-9_]{0,31}
        type: postgres     # the only type
        version: "16"      # "14", "15" or "16"
  seed:
    command: "./seed.sh"   # optional test data, run by sh -c
    timeout: 5m            # max 30m
` + "```" + `

QA Runner builds the image from the Dockerfile and runs it with QA_PUBLIC_URL, QA_DEPLOYMENT_ID, QA_GIT_HASH and QA_PROJECT set, and for each sidecar <name> QA_SIDECAR_<NAME>_URL, _HOST, _PORT, _USER, _PASSWORD and _DATABASE (<NAME> uppercased). The app must listen on port on all interfaces and read its database settings from those variables.`

// seedGuide has specs keep the data test servers start with up to date.
const seedGuide = "Every deployment there starts empty, and the seed command (service.seed.command) fills it. " +
	"When testing a spec needs data a tester can't make from outside in a few steps (an account with more rights, a record with a history, an item in a late state), " +
	"its plan adds that to the seed, or makes one if there is none, and names it in test.guide so testers find it. " +
	"When a spec changes how data that the seed makes is stored, its plan updates the seed too: a seed that fails fails the deployment, so an automated test runs it. " +
	"Keep the seed small, fixed and made up: never a copy of real users' data, and never run on production."

// Output is what a reply asks to be stored.
type Output struct {
	Specs     []store.Spec
	Questions []store.Question // Question, Reason and Suggestion are set
	Report    string           // of a task
	Declined  string           // why a request needs no change
}

func System(agentPrompt string) string {
	return strings.TrimSpace(agentPrompt) + "\n\n" + codeGuide + "\n\n" + outputContract
}

func label(s string) string { return strings.ReplaceAll(s, "_", " ") }

// testerReach is what a manual tester can do: use the deployed app, not
// the code. The QA agent has a browser and curl only.
const testerReach = "The tester only reaches the deployed app, through its URL: they have no copy of the code and no shell on the server. " +
	"So the steps never run commands in the repository (npm scripts, test runners, build or developer tools), read files or logs, or look at the database. " +
	"They don't reach other systems either: not Shipwerk's own pages (its Telemetry page, say), logs, mail or a third party's console. " +
	"What can only be checked that way belongs in the spec's automated tests.\n\n" +
	"The tester is usually an agent with two browsers, HTTP requests and half an hour. Write steps that lead to the same place every time: " +
	"start from a new account, name the exact data, and say how to bring the app into the state the change needs, by the app's testing guide if it has one. " +
	"Never leave that to chance or a long way round (cards drawn, dice, playing on until something happens). " +
	"When there is no sure way to that state from outside, don't write steps for it: "

// testGuide tells what the repository says about testing the running app.
func testGuide(guide string) string {
	if guide == "" {
		return ""
	}
	return "\n## The app's testing guide\n\nFrom test.guide in the repository's shipwerk.yml. The tester has it too: build the steps on it. " +
		"When a spec changes what it describes, the plan updates it.\n\n" + guide + "\n"
}

// Prompt builds the user message for a spec run.
func Prompt(in Input) string {
	var b strings.Builder
	b.WriteString("# Vision\n\n" + strings.TrimSpace(in.Vision) + "\n")
	items := func(heading string, list []store.Item) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n# %s\n", heading)
		for _, it := range list {
			fmt.Fprintf(&b, "\n## %s (%s)\n", it.Title, label(it.Status))
			if body := strings.TrimSpace(it.BodyMD); body != "" {
				b.WriteString("\n" + body + "\n")
			}
		}
	}
	items("Decisions already made (follow them; superseded ones are history)", in.Decisions)
	items("Milestones", in.Milestones)
	if len(in.Repositories) > 0 {
		b.WriteString("\n# Git repositories\n\n")
		for _, r := range in.Repositories {
			fmt.Fprintf(&b, "- %s: %s (default branch %s)\n", r.Name, r.URL, r.DefaultBranch)
		}
	}
	b.WriteString("\n# Code\n\n")
	if len(in.Code) == 0 {
		b.WriteString("No code is available: the working directory is empty. Work from the plan.\n")
	} else {
		b.WriteString(strings.Join(in.Code, "\n") + "\n")
	}

	m := in.Module
	w := in.WorkItem
	if w != nil {
		kind := "Feature to implement"
		if w.Type == store.WorkBug {
			kind = "Bug to fix"
		}
		fmt.Fprintf(&b, "\n# %s: %s\n", kind, w.Title)
		if in.Request != nil {
			b.WriteString(requestPrompt(*w, *in.Request))
		} else if d := strings.TrimSpace(w.DescriptionMD); d != "" {
			b.WriteString("\n" + d + "\n")
		}
	}
	if t := in.Task; t != nil {
		fmt.Fprintf(&b, "\n# Your task: %s\n\n%s\n", t.Title, strings.TrimSpace(t.Body))
		if n := strings.TrimSpace(in.TaskNotes); n != "" {
			b.WriteString("\n" + n + "\n")
		}
	}
	if m.Key != "" {
		heading := "Module to implement"
		if w != nil {
			heading = "Module it belongs to"
		}
		fmt.Fprintf(&b, "\n# %s: %s (key %q, status %s)\n\n%s\n", heading, m.Title, m.Key, label(m.Status), m.Summary)
		if body := strings.TrimSpace(m.BodyMD); body != "" {
			b.WriteString("\n" + body + "\n")
		}
	}

	byKey := map[string]store.Module{}
	for _, x := range in.Modules {
		byKey[x.Key] = x
	}
	var rel []string
	for _, r := range in.Relations {
		var other store.Module
		var line string
		switch m.Key {
		case r.From:
			other = byKey[r.To]
			line = fmt.Sprintf("this module %s %s", label(r.Kind), other.Title)
		case r.To:
			other = byKey[r.From]
			line = fmt.Sprintf("%s %s this module", other.Title, label(r.Kind))
		default:
			continue
		}
		if r.Label != "" {
			line += " (" + r.Label + ")"
		}
		rel = append(rel, fmt.Sprintf("- %s. %s [%s]: %s", line, other.Title, label(other.Status), other.Summary))
	}
	if len(rel) > 0 {
		b.WriteString("\n# Related modules\n\n" + strings.Join(rel, "\n") + "\n")
	}

	if len(in.ExistingSpecs) > 0 {
		if in.Task != nil {
			b.WriteString("\n# Specs earlier runs of this task wrote (never report the same thing again: not one that waits, is being built or is implemented, and not one a person rejected, unless the code has changed so that their reason no longer holds)\n")
		} else if w != nil {
			b.WriteString("\n# Specs already written for this item (do not repeat approved ones; replace rejected ones)\n")
		} else {
			b.WriteString("\n# Specs this module already has (do not repeat them)\n")
		}
		for _, sp := range in.ExistingSpecs {
			fmt.Fprintf(&b, "\n## %s (%s)\n\n%s\n", sp.Title, label(sp.Status), sp.Summary)
			if sp.Status == store.SpecRejected && sp.DecisionNote != "" {
				fmt.Fprintf(&b, "\nRejected by %s: %s\n", sp.DecidedBy, sp.DecisionNote)
			}
		}
	}
	if len(in.OtherSpecs) > 0 {
		b.WriteString("\n# Specs other work will deliver (not merged yet)\n\n" +
			"Other modules and work items have these specs, written and not yet in the code. Build on them: " +
			"don't specify again what one of them sets up (the project skeleton, test tooling, CI, build files, shared helpers), " +
			"and write against the interfaces they describe. When a spec of yours needs one of them merged first, put its number in that spec's depends_on: " +
			"Shipwerk then starts it only after that one is merged. Name only what it really needs.\n\n")
		for _, sp := range in.OtherSpecs {
			where := "module " + sp.ModuleKey
			if sp.WorkItemID != 0 {
				where = fmt.Sprintf("work item %d", sp.WorkItemID)
			}
			fmt.Fprintf(&b, "- %d: %s (%s, %s)", sp.ID, sp.Title, where, label(sp.Status))
			if s := strings.TrimSpace(sp.Summary); s != "" {
				b.WriteString(": " + strings.ReplaceAll(s, "\n", " "))
			}
			b.WriteString("\n")
		}
	}
	questions := func(heading string, list []store.Question) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n# %s\n", heading)
		for _, q := range list {
			if answer := q.AnswerText(); answer != "" {
				fmt.Fprintf(&b, "\nQ: %s\nA (%s): %s\n", q.Question, q.AnsweredBy, answer)
			} else {
				fmt.Fprintf(&b, "\nQ: %s\nNot answered yet.\n", q.Question)
			}
		}
	}
	if len(in.Feedback) > 0 {
		b.WriteString("\n# Why earlier specs were rejected (address this)\n\n")
		for _, f := range in.Feedback {
			b.WriteString("- " + strings.ReplaceAll(strings.TrimSpace(f), "\n", "\n  ") + "\n")
		}
	}
	about := "this module"
	if w != nil {
		about = "this item"
	} else if in.Task != nil {
		about = "this task"
	}
	questions("Your earlier questions about "+about+" (do not ask again)", in.Questions)
	questions("Planning questions of the project (do not ask again)", in.PlanningQuestions)
	if answers := agentkit.Answers(in.OtherAnswers); answers != "" {
		fmt.Fprintf(&b, "\n# Answers about other parts of the project (do not ask again)\n\n%s\n\n%s", agentkit.AnswersGuide, answers)
	}
	if in.AutoAnswers {
		b.WriteString("\n# Your questions\n\nThis project answers your questions with your own suggestion, at once: nobody reads them first. " +
			"So don't leave any spec for a later run: write every spec now on your suggestions, and state them under \"Assumptions\". " +
			"Still list each question with its suggestion, so people can see and change the choice; a changed answer reaches the coding agent.\n")
	}
	b.WriteString("\n# Automated tests\n\n")
	if req := checkpoint.TestsRequirement(in.AutomatedTests); req == "" {
		b.WriteString("This project requires no automated tests: specs have no Automated tests section, and none sets up a test framework.\n")
	} else {
		b.WriteString("The project requires " + strings.ToLower(req[:1]) + req[1:] + "\n\n" +
			"Every spec's plan has a section \"## Automated tests\" naming the tests it adds or changes, at that level, and what each one checks. " +
			"Follow the style of the existing tests.\n\n" +
			"If the code has no test setup for this level yet (no test framework, or no tests), the first spec sets it up: the framework, " +
			"a first test of existing behaviour, one command that runs every test, and, for a repository on GitHub, a CI workflow that runs it. " +
			"Name that command in the spec's summary, so it is clear what Shipwerk will run as the repository's test command.\n")
	}
	if t := strings.TrimSpace(in.Telemetry); t != "" {
		b.WriteString("\n# What the running app reports\n\n" + t + "\n\n" +
			"Use this where it bears on the work: a bug's failing route or query, a query this work makes more frequent or slower, " +
			"a route that already fails or got slower and that the work touches. Name the route or query in the spec when you do, " +
			"and say what should change. Don't write specs only because something here is slow unless the work asks for it; " +
			"mention it under \"Assumptions\" instead, as left out.\n")
	}
	if in.Crashes {
		b.WriteString("\n" + telemetry.CrashReporting + "\n" +
			"Specs follow this: a spec whose code catches errors says that it reports them, and when the code has no OpenTelemetry setup yet, " +
			"the first spec that adds server-side code adds it, with the helper the catch clauses call.\n")
	}
	if m := in.QARunner; m != nil {
		fmt.Fprintf(&b, "\n# QA Runner\n\nThe project's QA server is a QA Runner: it builds and runs each commit of the repository %s as the file shipwerk.yml in its root says, from a Dockerfile. ", m.Repository)
		switch {
		case m.Pending != "":
			fmt.Fprintf(&b, "The spec %q writes shipwerk.yml's service section: don't write it again. When a spec changes how the app is built or started, its port, its readiness path or the database it needs, its plan updates shipwerk.yml to match.\n", m.Pending)
		case m.Have == ManifestPresent:
			if m.OldName {
				b.WriteString("The repository's manifest still has its old name, qa-runner.yml: the first spec that changes it renames it to shipwerk.yml, with every reference to it. ")
			} else {
				b.WriteString("The repository has shipwerk.yml with a service section. ")
			}
			b.WriteString("When a spec changes how the app is built or started, its port, its readiness path or the database it needs, its plan updates shipwerk.yml (and the Dockerfile) to match.\n")
		case m.Have == ManifestMissing:
			b.WriteString("The repository has no shipwerk.yml with a service section yet, so nothing can be tested there. The first spec you write adds it (creating the file if there is none), before anything else: " +
				"the service section and, if the repository has none, a Dockerfile that builds and runs the app, with the port, a readiness path if the app has one, " +
				"the database it needs (sqlite embedded, or a postgres sidecar) and a seed command if testers need data. " +
				"Name shipwerk.yml in that spec's title or summary. If there is no app to run yet, it creates the smallest server that answers on the port.\n")
		default:
			b.WriteString("If the code has no shipwerk.yml with a service section, the first spec you write adds it, and a Dockerfile if there is none. " +
				"Otherwise, when a spec changes how the app is built or started, its port, its readiness path or the database it needs, its plan updates shipwerk.yml to match.\n")
		}
		if in.ManualTesting && !m.MustCreate() {
			b.WriteString("\n" + seedGuide + "\n")
		}
		b.WriteString("\n" + manifestFormat + "\n")
	}
	if in.ManualTesting && checkpoint.TestsRequirement(in.AutomatedTests) != "" {
		b.WriteString("\n# Manual testing\n\nA spec with something a tester can see or try on the running server (a page, a screen, an HTTP route) is tested by hand there " +
			"(QA, or production without one) before it merges. Give it a manual_test section: numbered steps a tester follows from the outside (browser, HTTP requests), " +
			"each with the result that shows the spec works. Include how to reach the feature and any data the test needs.\n\n" +
			"A spec with nothing to see or try from outside (logic only other code reaches, such as a model, rules or calculations not yet shown anywhere, " +
			"or a developer tool, script or command run in the repository) " +
			"is checked by its automated tests only: leave its manual_test empty, and make its \"## Automated tests\" section cover what it does. " +
			"Don't invent pages or debug views just to have something to test by hand.\n\n" + testerReach +
			"leave manual_test empty, or keep only the steps that can be reached, and cover the rest with automated tests.\n" + testGuide(in.TestGuide))
	} else if in.ManualTesting {
		b.WriteString("\n# Manual testing\n\nEvery spec is tested by hand on a running server (QA, or production without one) before it merges. " +
			"Give each spec a manual_test section: numbered steps a tester follows from the outside (browser, HTTP requests), " +
			"each with the result that shows the spec works. Include how to reach the feature and any data the test needs. " +
			"For changes nobody can observe from outside, say how their effect shows on the running server.\n\n" + testerReach +
			"check the nearest thing that can be reached surely, and say what stays unchecked.\n" + testGuide(in.TestGuide))
	} else {
		b.WriteString("\n# Manual testing\n\nThis project does no manual testing: leave manual_test empty.\n")
	}
	switch {
	case in.Task != nil:
		b.WriteString("\nDo your task now, write its report, and write specs only for what should change.")
	case w != nil && w.Type == store.WorkBug:
		b.WriteString("\nWrite the specs to fix this bug: usually one small spec, including a test that reproduces it.")
	case w != nil:
		b.WriteString("\nWrite the specs to implement this feature.")
	default:
		b.WriteString("\nWrite the specs to implement this module.")
	}
	return b.String()
}

// Parse validates a reply into specs and questions. Blank questions are
// dropped; a reply must have at least one spec or question.
func Parse(text string) (Output, error) { return parse(text, Rules{}) }

// Rules are what every spec of a reply must have.
type Rules struct {
	// ManualTest: a manual_test section; with AutomatedTests, only specs
	// with something to see from outside have one (the agent decides).
	ManualTest     bool
	AutomatedTests bool // an "Automated tests" section in its plan
	// Known are the spec ids depends_on may name (Input.OtherSpecs);
	// others are dropped.
	Known map[int64]bool
	// RunnerManifest: the first spec creates shipwerk.yml (its title,
	// summary or plan names it).
	RunnerManifest bool
	// Task: the reply has a report, and may have nothing else.
	Task bool
	// Request: the reply may decline instead.
	Request bool
}

// Parser returns a parser that also applies rules.
func Parser(rules Rules) func(string) (Output, error) {
	return func(text string) (Output, error) { return parse(text, rules) }
}

// automatedTests finds a plan's "Automated tests" heading.
var automatedTests = regexp.MustCompile(`(?im)^#{1,6}[ \t]*automated tests\b`)

func parse(text string, rules Rules) (Output, error) {
	raw, err := agentkit.ExtractJSON(text)
	if err != nil {
		return Output{}, err
	}
	var r struct {
		Report  string `json:"report"`
		Decline string `json:"decline"`
		Specs   []struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
			Plan    string `json:"plan"`
			Test    string `json:"manual_test"`
			Deps    []any  `json:"depends_on"`
		} `json:"specs"`
		Questions []struct {
			Question string `json:"question"`
			Reason   string `json:"reason"`
			Suggest  string `json:"suggestion"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return Output{}, fmt.Errorf("reply is not valid JSON: %w", err)
	}
	if len(r.Specs) > MaxSpecs {
		return Output{}, fmt.Errorf("reply has %d specs; write at most %d larger ones", len(r.Specs), MaxSpecs)
	}
	var out Output
	if rules.Task {
		if len(r.Specs) > MaxTaskSpecs {
			return Output{}, fmt.Errorf("reply has %d specs; keep the %d most important", len(r.Specs), MaxTaskSpecs)
		}
		if out.Report = strings.TrimSpace(r.Report); out.Report == "" {
			return Output{}, errors.New("reply has no report")
		}
	}
	for i, sp := range r.Specs {
		title, plan := strings.TrimSpace(sp.Title), strings.TrimSpace(sp.Plan)
		if title == "" || plan == "" {
			return Output{}, fmt.Errorf("spec %d has no title or plan", i+1)
		}
		test := strings.TrimSpace(sp.Test)
		if rules.ManualTest && !rules.AutomatedTests && test == "" {
			return Output{}, fmt.Errorf("spec %d (%s) has no manual_test section; every spec needs one", i+1, title)
		}
		if rules.AutomatedTests && !automatedTests.MatchString(plan) {
			return Output{}, fmt.Errorf(`spec %d (%s) has no "## Automated tests" section in its plan; every spec needs one`, i+1, title)
		}
		if i == 0 && rules.RunnerManifest && !strings.Contains(title+"\n"+sp.Summary+"\n"+plan, "shipwerk.yml") {
			return Output{}, fmt.Errorf("spec 1 (%s) doesn't write shipwerk.yml; the repository's has no service section and the QA Runner needs it, so the first spec adds it", title)
		}
		var deps []int64
		for _, d := range sp.Deps {
			id, ok := specNumber(d)
			if ok && rules.Known[id] && !slices.Contains(deps, id) {
				deps = append(deps, id)
			}
		}
		out.Specs = append(out.Specs, store.Spec{Title: title, Summary: strings.TrimSpace(sp.Summary), BodyMD: plan, TestMD: test, DependsOn: deps})
	}
	for _, q := range r.Questions {
		if t := strings.TrimSpace(q.Question); t != "" {
			out.Questions = append(out.Questions, store.Question{Question: t, Reason: strings.TrimSpace(q.Reason), Suggestion: strings.TrimSpace(q.Suggest)})
		}
	}
	if d := strings.TrimSpace(r.Decline); d != "" && rules.Request {
		if len(out.Specs) > 0 || len(out.Questions) > 0 {
			return Output{}, errors.New("reply declines the request and also has specs or questions; choose one")
		}
		out.Declined = d
		return out, nil
	}
	if !rules.Task && len(out.Specs) == 0 && len(out.Questions) == 0 {
		return Output{}, errors.New("reply has no specs and no questions")
	}
	return out, nil
}

// specNumber reads a depends_on entry: a number, or a string such as "57"
// or "#57".
func specNumber(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), x == float64(int64(x)) && x > 0
	case string:
		n, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(x), "#"), 10, 64)
		return n, err == nil && n > 0
	}
	return 0, false
}
