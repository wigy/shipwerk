package specwriter

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/agentkit"
	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/manifest"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
)

// ProviderError means the spec writer can't run on this server.
type ProviderError struct{ Err error }

func (e ProviderError) Error() string { return "Spec writer: " + e.Err.Error() }
func (e ProviderError) Unwrap() error { return e.Err }

// Runner runs a workspace agent (the orchestrator does).
type Runner interface {
	RunAgent(ctx context.Context, agent store.Agent, dir, system, tools, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error)
}

// Launcher starts spec runs in the background: for a module of the plan, or
// for a work item. It gathers the project context for the prompt and a copy
// of the code for the agent to read.
type Launcher struct {
	Store  *store.Store
	Runs   *runctl.Controller
	Runner Runner
	// Checkouts clones repositories that have no checkout yet (nil: the agent
	// then does without their code).
	Checkouts *checkout.Checkouts
	// Timeout bounds one run, retries included; default 20 minutes.
	Timeout time.Duration
	// After, if set, runs after a module run stored its result (e.g. to
	// start coding approved specs).
	After func(ctx context.Context, projectID int64, moduleKey string)
	// Telemetry, if set, describes in the prompt what the running app
	// reported.
	Telemetry *telemetry.DB
}

func (l *Launcher) timeout() time.Duration {
	if l.Timeout > 0 {
		return l.Timeout
	}
	return 20 * time.Minute
}

// context gathers what every spec prompt includes.
func (l *Launcher) context(ctx context.Context, projectID int64) (Input, error) {
	st := l.Store
	var in Input
	var err error
	if c, err := st.ContextByName(ctx, "vision"); err == nil {
		if d, err := st.Document(ctx, projectID, c); err == nil {
			in.Vision = d.BodyMD
		}
	}
	if in.Modules, err = st.Modules(ctx, projectID); err != nil {
		return in, err
	}
	if in.Relations, err = st.Relations(ctx, projectID); err != nil {
		return in, err
	}
	if in.Decisions, err = st.Items(ctx, store.Decisions, projectID); err != nil {
		return in, err
	}
	if in.Milestones, err = st.Items(ctx, store.Milestones, projectID); err != nil {
		return in, err
	}
	if in.Repositories, err = st.Repositories(ctx, projectID); err != nil {
		return in, err
	}
	if in.PlanningQuestions, err = st.Questions(ctx, projectID, store.TopicPlanning); err != nil {
		return in, err
	}
	testing, err := st.ProjectCheckpoint(ctx, projectID, "manual_testing")
	in.ManualTesting = checkpoint.ManualTests(testing.Mode)
	if err != nil {
		return in, err
	}
	auto, err := st.ProjectCheckpoint(ctx, projectID, "automated_tests")
	in.AutomatedTests = auto.Mode
	if err != nil {
		return in, err
	}
	in.Telemetry = brief(ctx, l.Telemetry, projectID)
	kinds, err := st.TelemetryKinds(ctx, projectID)
	if err != nil {
		return in, err
	}
	in.Crashes = kinds.Crashes
	if in.QARunner, err = runnerManifest(ctx, st, projectID); err != nil {
		return in, err
	}
	return in, nil
}

// otherSpecs are the project's specs still to be built (not rejected, not
// implemented), but those of the run's own module or item (own).
func (l *Launcher) otherSpecs(ctx context.Context, projectID int64, own func(store.Spec) bool) ([]store.Spec, error) {
	all, err := l.Store.Specs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var out []store.Spec
	for _, sp := range all {
		if sp.Status != store.SpecRejected && !sp.Implemented() && !own(sp) {
			out = append(out, sp)
		}
	}
	return out, nil
}

// known are the ids depends_on may name.
func known(specs []store.Spec) map[int64]bool {
	m := map[int64]bool{}
	for _, sp := range specs {
		m[sp.ID] = true
	}
	return m
}

// runnerManifest is set when the project's QA server is a QA Runner: its
// repository, and which spec, if any, is to write its manifest. Whether
// the repository has one is found in the run's copy of the code
// (settleManifest).
func runnerManifest(ctx context.Context, st *store.Store, projectID int64) (*RunnerManifest, error) {
	t, err := st.DeployTarget(ctx, projectID, store.EnvQA)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !t.Runner()) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m := &RunnerManifest{Repository: t.RepoName}
	specs, err := st.Specs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, sp := range specs {
		if sp.Status != store.SpecRejected && !sp.Implemented() && strings.Contains(sp.Title+"\n"+sp.Summary+"\n"+sp.BodyMD, manifest.FileName) {
			m.Pending = sp.Title
			break
		}
	}
	return m, nil
}

// settleManifest sets whether the QA Runner's manifest says how to run
// it (a service section): in the copy of its default branch, or missing when the repository is
// still empty. Unknown when there is no code to look at.
func settleManifest(ctx context.Context, m *RunnerManifest, code agentkit.Code, repos []store.Repository) {
	if m == nil {
		return
	}
	if dir, ok := code.Repos[m.Repository]; ok {
		m.Have = ManifestMissing
		for _, name := range []string{manifest.FileName, manifest.OldFileName} {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err == nil && manifest.HasService(data) {
				m.Have, m.OldName = ManifestPresent, name == manifest.OldFileName
				break
			}
		}
		return
	}
	for _, r := range repos {
		if r.Name == m.Repository && r.LocalPath != "" && r.CheckoutError == "" {
			if _, err := agentkit.Git(ctx, r.LocalPath, "rev-parse", "--git-dir"); err != nil {
				return
			}
			if _, err := agentkit.Git(ctx, r.LocalPath, "rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
				m.Have = ManifestMissing // an empty repository
			}
		}
	}
}

// testGuides collects the testing guides in the repositories' manifests.
func testGuides(code agentkit.Code) string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(code.Repos)) {
		data, err := os.ReadFile(filepath.Join(code.Repos[name], manifest.FileName))
		if err != nil {
			continue
		}
		g := manifest.Guide(data)
		if g != "" && len(code.Repos) > 1 {
			g = "### " + name + "\n\n" + g
		}
		if g != "" {
			out = append(out, g)
		}
	}
	return strings.Join(out, "\n\n")
}

// brief is what the project's running app reported, for the prompt; a
// failure only leaves it out.
func brief(ctx context.Context, db *telemetry.DB, projectID int64) string {
	t, err := db.Brief(ctx, projectID, telemetry.BriefOptions{})
	if err != nil {
		log.Printf("telemetry brief for project %d: %v", projectID, err)
	}
	return t
}

func (l *Launcher) agent(ctx context.Context, key string) (store.Agent, error) {
	agent, err := l.Store.Agent(ctx, key)
	if err != nil {
		return agent, err
	}
	if l.Runner == nil {
		return agent, ProviderError{errors.New("this server can't run workspace agents")}
	}
	return agent, nil
}

// start records the run and runs it in the background: the agent reads a
// fresh copy of the code, and apply stores what it wrote.
func (l *Launcher) start(projectID, moduleID, actorID int64, agent store.Agent, in Input,
	apply func(ctx context.Context, runID int64, out Output, text string, inTok, outTok int) error, after func(context.Context)) (int64, error) {
	// The copy is made in the background; the recorded prompt says so.
	rec := in
	rec.Code = []string{"(each repository's default branch is copied when the run starts)"}
	run, err := l.Runs.Begin(context.Background(), projectID, agent, moduleID, actorID, Prompt(rec))
	if err != nil {
		return 0, err
	}
	go func() {
		defer run.End()
		ctx, cancel := context.WithTimeout(run.Context, l.timeout())
		defer cancel()
		if err := l.run(ctx, agent, run.ID, in, apply); err != nil {
			logErr(run.ID, projectID, err)
			return
		}
		if after != nil {
			after(ctx)
		}
	}()
	return run.ID, nil
}

// run copies the code, runs the agent in it and applies a usable reply. An
// unusable reply is sent back once with the reason.
func (l *Launcher) run(ctx context.Context, agent store.Agent, runID int64, in Input,
	apply func(ctx context.Context, runID int64, out Output, text string, inTok, outTok int) error) error {
	bg := context.WithoutCancel(ctx)
	code, err := l.copyCode(ctx, &in)
	if err != nil {
		return l.Store.FailRun(bg, runID, "", "copying the code: "+err.Error(), 0, 0)
	}
	defer code.Remove()
	if in.Request != nil {
		if _, err := agentkit.Attach(ctx, l.Store, in.Request.WorkItemID, filepath.Join(code.Dir, requestDir)); err != nil {
			return l.Store.FailRun(bg, runID, "", "copying the request's files: "+err.Error(), 0, 0)
		}
	}
	return l.ask(ctx, agent, runID, in, code, apply)
}

// ask runs the agent in its copy of the code and applies a usable reply.
func (l *Launcher) ask(ctx context.Context, agent store.Agent, runID int64, in Input, code agentkit.Code,
	apply func(ctx context.Context, runID int64, out Output, text string, inTok, outTok int) error) error {
	bg := context.WithoutCancel(ctx)
	if in.QARunner != nil {
		m := *in.QARunner // in is shared with the recorded prompt
		settleManifest(ctx, &m, code, in.Repositories)
		in.QARunner = &m
	}
	in.TestGuide = testGuides(code)
	prompt, parse := Prompt(in), Parser(Rules{ManualTest: in.ManualTesting, AutomatedTests: checkpoint.TestsRequirement(in.AutomatedTests) != "",
		RunnerManifest: in.QARunner.MustCreate(), Known: known(in.OtherSpecs), Task: in.Task != nil, Request: in.Request != nil})
	system := System(agent.SystemPrompt)
	if in.Task != nil {
		system = taskSystem(agent.SystemPrompt)
	}
	var text string
	var inTok, outTok int
	for attempt := 0; attempt < 2; attempt++ {
		res, err := l.Runner.RunAgent(ctx, agent, code.Dir, system, Tools, prompt, func(string, ...any) {})
		text, inTok, outTok = res.Result, inTok+res.Usage.InputTokens, outTok+res.Usage.OutputTokens
		switch {
		case ctx.Err() != nil:
			return errors.Join(ctx.Err(), l.Store.FailRun(bg, runID, text, "cancelled", inTok, outTok))
		case err != nil:
			return errors.Join(err, l.Store.FailRun(bg, runID, text, err.Error(), inTok, outTok))
		case res.IsError:
			return l.Store.FailRun(bg, runID, text, "the agent reported an error: "+clip(text), inTok, outTok)
		}
		out, perr := parse(text)
		if perr == nil && out.Declined != "" {
			return l.Store.FailRun(bg, runID, text, DeclinedPrefix+out.Declined, inTok, outTok)
		}
		if perr == nil {
			if err := apply(ctx, runID, out, text, inTok, outTok); err != nil {
				return errors.Join(err, l.Store.FailRun(bg, runID, text, "saving result: "+err.Error(), inTok, outTok))
			}
			return nil
		}
		prompt = Prompt(in) + "\n\n# Your previous reply\n\n" + text + "\n\nIt could not be used: " + perr.Error() +
			". Reply again with only the JSON object described in the output format."
		if attempt == 1 {
			return l.Store.FailRun(bg, runID, text, "unusable reply: "+perr.Error(), inTok, outTok)
		}
	}
	return nil
}

func clip(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// Module starts the spec writer on module m and returns the run id. It
// returns store.ErrRunActive if one runs already, and the refusals of
// runctl (busy, stopped).
func (l *Launcher) Module(ctx context.Context, projectID int64, m store.Module, actorID int64) (int64, error) {
	agent, err := l.agent(ctx, AgentKey)
	if err != nil {
		return 0, err
	}
	in, err := l.context(ctx, projectID)
	if err != nil {
		return 0, err
	}
	in.Module = m
	if in.OtherSpecs, err = l.otherSpecs(ctx, projectID, func(sp store.Spec) bool { return sp.WorkItemID == 0 && sp.ModuleKey == m.Key }); err != nil {
		return 0, err
	}
	if in.AutoAnswers, err = l.Store.AnswerWithSuggestions(ctx, projectID, store.SourceModule, m.Key); err != nil {
		return 0, err
	}
	if in.ExistingSpecs, err = l.Store.ModuleSpecs(ctx, projectID, m.Key); err != nil {
		return 0, err
	}
	if in.Questions, err = l.Store.SourceQuestions(ctx, projectID, store.TopicSpecs, store.SourceModule, m.Key); err != nil {
		return 0, err
	}
	if in.OtherAnswers, err = l.Store.OtherAnswers(ctx, projectID, store.SourceModule, m.Key); err != nil {
		return 0, err
	}
	apply := func(ctx context.Context, runID int64, out Output, text string, inTok, outTok int) error {
		return l.Store.ApplySpecs(ctx, projectID, runID, agent.ActorID, m, out.Specs, out.Questions, text, inTok, outTok)
	}
	var after func(context.Context)
	if l.After != nil {
		after = func(ctx context.Context) { l.After(ctx, projectID, m.Key) }
	}
	return l.start(projectID, m.ID, actorID, agent, in, apply, after)
}

// WorkItem starts the spec writer on a work item and returns the run id.
// feedback are comments on rejected earlier specs; approveNote, if set,
// approves the new specs with that note.
func (l *Launcher) WorkItem(ctx context.Context, w store.WorkItem, feedback []string, approveNote string, actorID int64) (int64, error) {
	agent, err := l.agent(ctx, AgentKey)
	if err != nil {
		return 0, err
	}
	in, err := l.context(ctx, w.ProjectID)
	if err != nil {
		return 0, err
	}
	in.WorkItem, in.Feedback = &w, feedback
	for _, m := range in.Modules {
		if m.ID == w.ModuleID {
			in.Module = m
		}
	}
	if w.Requested {
		r, err := l.Store.AppRequest(ctx, w.ID)
		if err != nil {
			return 0, err
		}
		in.Request = &r
	}
	if in.ExistingSpecs, err = l.Store.WorkItemSpecs(ctx, w.ProjectID, w.ID); err != nil {
		return 0, err
	}
	if in.OtherSpecs, err = l.otherSpecs(ctx, w.ProjectID, func(sp store.Spec) bool { return sp.WorkItemID == w.ID }); err != nil {
		return 0, err
	}
	if in.AutoAnswers, err = l.Store.AnswerWithSuggestions(ctx, w.ProjectID, store.SourceWorkItem, strconv.FormatInt(w.ID, 10)); err != nil {
		return 0, err
	}
	if in.Questions, err = l.Store.SourceQuestions(ctx, w.ProjectID, store.TopicSpecs, store.SourceWorkItem, strconv.FormatInt(w.ID, 10)); err != nil {
		return 0, err
	}
	if in.OtherAnswers, err = l.Store.OtherAnswers(ctx, w.ProjectID, store.SourceWorkItem, strconv.FormatInt(w.ID, 10)); err != nil {
		return 0, err
	}
	apply := func(ctx context.Context, runID int64, out Output, text string, inTok, outTok int) error {
		return l.Store.ApplyWorkItemSpecs(ctx, w, runID, agent.ActorID, out.Specs, out.Questions, approveNote, text, inTok, outTok)
	}
	return l.start(w.ProjectID, w.ModuleID, actorID, agent, in, apply, nil)
}

// Stop stops a spec run.
func (l *Launcher) Stop(ctx context.Context, runID, actorID int64) error {
	_, err := l.Runs.StopRun(ctx, runID, actorID)
	return err
}

func logErr(runID, projectID int64, err error) {
	if errors.Is(err, store.ErrRunEnded) || errors.Is(err, context.Canceled) {
		log.Printf("spec run %d (project %d) was stopped", runID, projectID)
		return
	}
	log.Printf("spec run %d (project %d): %v", runID, projectID, err)
}
