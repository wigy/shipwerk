package specwriter

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/store"
)

// applyReply stores a reply for module m of project 1, as a run does.
func applyReply(ctx context.Context, st *store.Store, agent store.Agent, runID int64, m store.Module, reply string) error {
	out, err := Parse(reply)
	if err != nil {
		return err
	}
	return st.ApplySpecs(ctx, 1, runID, agent.ActorID, m, out.Specs, out.Questions, reply, 7, 3)
}

func TestParse(t *testing.T) {
	const spec = `{"title":" Schema ","summary":"s","plan":"# Plan"}`
	const question = `{"question":" Which format? ","reason":"r","suggestion":" YAML "}`
	for name, c := range map[string]struct {
		in               string
		specs, questions int
	}{
		"specs only":      {`Here: {"specs":[` + spec + `]}`, 1, 0},
		"empty questions": {`{"specs":[` + spec + `],"questions":[]}`, 1, 0},
		"questions only":  {`{"questions":[` + question + `]}`, 0, 1},
		"empty specs":     {`{"specs":[],"questions":[` + question + `,{"question":"  "}]}`, 0, 1},
		"both":            {`{"specs":[` + spec + `],"questions":[` + question + `]}`, 1, 1},
	} {
		out, err := Parse(c.in)
		if err != nil || len(out.Specs) != c.specs || len(out.Questions) != c.questions {
			t.Errorf("%s: %+v %v", name, out, err)
			continue
		}
		if c.specs > 0 && (out.Specs[0].Title != "Schema" || out.Specs[0].BodyMD != "# Plan") {
			t.Errorf("%s: spec %+v", name, out.Specs[0])
		}
		if c.questions > 0 && (out.Questions[0].Question != "Which format?" || out.Questions[0].Reason != "r" || out.Questions[0].Suggestion != "YAML") {
			t.Errorf("%s: question %+v", name, out.Questions[0])
		}
	}
	for name, in := range map[string]string{
		"neither":        `{"specs":[],"questions":[]}`,
		"blank question": `{"questions":[{"question":" "}]}`,
		"no plan":        `{"specs":[{"title":"x"}]}`,
		"not json":       "sorry",
		"too many":       `{"specs":[` + strings.Repeat(`{"title":"t","plan":"p"},`, MaxSpecs) + `{"title":"t","plan":"p"}]}`,
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestParseManualTest(t *testing.T) {
	const reply = `{"specs":[{"title":"A","plan":"p","manual_test":" 1. Open /x "},{"title":"B","plan":"p"}]}`
	if _, err := Parser(Rules{ManualTest: true})(reply); err == nil || !strings.Contains(err.Error(), "(B) has no manual_test") {
		t.Fatalf("missing section accepted: %v", err)
	}
	out, err := Parser(Rules{})(reply)
	if err != nil || out.Specs[0].TestMD != "1. Open /x" || out.Specs[1].TestMD != "" {
		t.Fatalf("%+v %v", out, err)
	}
	if p := Prompt(Input{ManualTesting: true}); !strings.Contains(p, "Give each spec a manual_test section") {
		t.Error("prompt doesn't ask for testing sections")
	}
	if p := Prompt(Input{}); !strings.Contains(p, "leave manual_test empty") {
		t.Error("prompt asks for testing sections without testing")
	}
	// With automated tests, a spec with nothing to see goes without one.
	withTests := `{"specs":[{"title":"A","plan":"p\n\n## Automated tests\n\nt","manual_test":"1. Open /x"},{"title":"B","plan":"p\n\n## Automated tests\n\nt"}]}`
	if _, err := Parser(Rules{ManualTest: true, AutomatedTests: true})(withTests); err != nil {
		t.Errorf("logic-only spec refused: %v", err)
	}
	if p := Prompt(Input{ManualTesting: true, AutomatedTests: "unit"}); !strings.Contains(p, "is checked by its automated tests only: leave its manual_test empty") {
		t.Errorf("prompt doesn't allow logic-only specs:\n%s", p)
	}
	// Testing steps reach the deployed app, never the repository.
	for _, in := range []Input{{ManualTesting: true}, {ManualTesting: true, AutomatedTests: "unit"}} {
		if p := Prompt(in); !strings.Contains(p, "never run commands in the repository") {
			t.Errorf("prompt allows repository commands as testing steps (%+v)", in)
		}
	}
}

func TestPrompt(t *testing.T) {
	p := Prompt(Input{
		Vision:       "Build X",
		Decisions:    []store.Item{{Title: "Use Go", Status: "accepted"}},
		Repositories: []store.Repository{{Name: "x", URL: "https://h/x", DefaultBranch: "main"}},
		Module:       store.Module{Key: "store", Title: "Store", Summary: "Persists.", BodyMD: "Details", Status: "planned"},
		Modules:      []store.Module{{Key: "store", Title: "Store"}, {Key: "ui", Title: "UI", Summary: "Pages.", Status: "complete"}},
		Relations:    []store.Relation{{From: "ui", To: "store", Kind: "depends_on", Label: "reads"}, {From: "ui", To: "zzz", Kind: "uses"}},
		ExistingSpecs: []store.Spec{{Title: "Old", Status: store.SpecRejected, Summary: "s",
			DecisionNote: "too big", DecidedBy: "wigy"}},
		Questions: []store.Question{{Question: "Which format?", Answer: "JSON", AnsweredBy: "wigy"},
			{Question: "Which limit?"}},
		PlanningQuestions: []store.Question{{Question: "Who uses it?", Answer: "Me", AnsweredBy: "wigy"},
			{Question: "Offline?"}},
	})
	for _, want := range []string{"# Vision\n\nBuild X", "## Use Go (accepted)", "- x: https://h/x (default branch main)",
		`# Module to implement: Store (key "store", status planned)`, "Details",
		"- UI depends on this module (reads). UI [complete]: Pages.", "## Old (rejected)", "Rejected by wigy: too big",
		"Q: Which format?\nA (wigy): JSON", "Q: Which limit?\nNot answered yet.",
		"Q: Who uses it?\nA (wigy): Me", "Q: Offline?\nNot answered yet."} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "zzz") {
		t.Errorf("unrelated relation included:\n%s", p)
	}
}

func TestRunStoresSpecsForApproval(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	defer st.Close()
	wigy, _ := st.ActorByName(ctx, "wigy")
	plannerAgent, _ := st.Agent(ctx, planner.AgentKey)
	agent, err := st.Agent(ctx, AgentKey)
	if err != nil {
		t.Fatal(err)
	}
	// A module to work on.
	pr, _ := st.StartRun(ctx, 1, plannerAgent, 0, wigy.ID, "p")
	if err := st.ApplyPlan(ctx, 1, pr, plannerAgent.ActorID,
		store.Plan{Modules: []store.Module{{Key: "store", Title: "Store"}}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	mods, _ := st.Modules(ctx, 1)
	m := mods[0]

	// Planning and spec writing for a module may run at the same time; the
	// same agent on the same module may not.
	planRun, err := st.StartRun(ctx, 1, plannerAgent, 0, wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	runID, err := st.StartRun(ctx, 1, agent, m.ID, wigy.ID, "prompt")
	if err != nil {
		t.Fatalf("spec run blocked by planning run %d: %v", planRun, err)
	}
	if _, err := st.StartRun(ctx, 1, agent, m.ID, wigy.ID, "again"); err != store.ErrRunActive {
		t.Fatalf("second spec run for the module: %v", err)
	}

	if err := applyReply(ctx, st, agent, runID, m, `{"specs":[{"title":"Schema","summary":"Tables","plan":"# Schema"},{"title":"API","plan":"# API"}]}`); err != nil {
		t.Fatal(err)
	}
	specs, _ := st.ModuleSpecs(ctx, 1, "store")
	if len(specs) != 2 || specs[0].Title != "Schema" || specs[1].Title != "API" ||
		specs[0].Status != store.SpecWaiting || specs[0].CreatedBy != "spec-writer" || specs[0].ModuleID != m.ID {
		t.Fatalf("specs: %+v", specs)
	}
	mods, _ = st.Modules(ctx, 1)
	if mods[0].Status != "in_progress" || mods[0].UpdatedBy != "spec-writer" {
		t.Fatalf("module after specs: %+v", mods[0])
	}
	// A complete module is not moved back by more specs.
	if err := st.SetModuleStatus(ctx, 1, m.ID, "complete", wigy.ID); err != nil {
		t.Fatal(err)
	}
	run2, err := st.StartRun(ctx, 1, agent, m.ID, wigy.ID, "more")
	if err != nil {
		t.Fatal(err)
	}
	if err := applyReply(ctx, st, agent, run2, m, `{"specs":[{"title":"Extra","plan":"p"}]}`); err != nil {
		t.Fatal(err)
	}
	if mods, _ = st.Modules(ctx, 1); mods[0].Status != "complete" {
		t.Fatalf("complete module changed to %s", mods[0].Status)
	}
	if n, _ := st.CountSpecs(ctx, 1, store.SpecWaiting); n != 3 {
		t.Fatalf("waiting = %d", n)
	}
	runs, _ := st.ActiveRuns(ctx, 1)
	if len(runs) != 1 || runs[0].ID != planRun {
		t.Fatalf("active runs: %+v", runs)
	}

	if err := st.DecideSpec(ctx, 1, specs[0].ID, store.SpecReject, "too big", 0, wigy.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DecideSpec(ctx, 1, specs[1].ID, store.SpecReopen, "", 0, wigy.ID); err == nil {
		t.Fatal("waiting is not a decision")
	}
	if err := st.DecideSpec(ctx, 2, specs[1].ID, store.SpecApprove, "", 0, wigy.ID); err != store.ErrNotFound {
		t.Fatalf("other project: %v", err)
	}
	sp, _ := st.Spec(ctx, 1, specs[0].ID)
	if sp.Status != store.SpecRejected || sp.DecisionNote != "too big" || sp.DecidedBy != "wigy" {
		t.Fatalf("decision: %+v", sp)
	}

	// Re-planning that drops the module keeps its specs, unlinked.
	if err := st.FailRun(ctx, planRun, "", "x", 0, 0); err != nil {
		t.Fatal(err)
	}
	pr2, err := st.StartRun(ctx, 1, plannerAgent, 0, wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyPlan(ctx, 1, pr2, plannerAgent.ActorID,
		store.Plan{Modules: []store.Module{{Key: "other", Title: "Other"}}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	specs, _ = st.ModuleSpecs(ctx, 1, "store")
	if len(specs) != 3 || specs[0].ModuleID != 0 || specs[0].ModuleTitle != "Store" {
		t.Fatalf("specs after module removal: %+v", specs)
	}
}

func TestCheckpointsShapeSpecRun(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	defer st.Close()
	wigy, _ := st.ActorByName(ctx, "wigy")
	plannerAgent, _ := st.Agent(ctx, planner.AgentKey)
	agent, _ := st.Agent(ctx, AgentKey)
	pr, _ := st.StartRun(ctx, 1, plannerAgent, 0, wigy.ID, "p")
	if err := st.ApplyPlan(ctx, 1, pr, plannerAgent.ActorID,
		store.Plan{Modules: []store.Module{{Key: "store", Title: "Store"}}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	mods, _ := st.Modules(ctx, 1)

	// Specs approved automatically; module status left to humans. The first
	// comes from the project's override, over an opposite global mode.
	if err := st.SetCheckpoint(ctx, "spec_approval", "human", wigy.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectCheckpoint(ctx, 1, "spec_approval", "auto", wigy.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectCheckpoint(ctx, 1, "module_in_progress", "human", wigy.ID); err != nil {
		t.Fatal(err)
	}
	runID, _ := st.StartRun(ctx, 1, agent, mods[0].ID, wigy.ID, "p")
	if err := applyReply(ctx, st, agent, runID, mods[0], `{"specs":[{"title":"A","plan":"p"}]}`); err != nil {
		t.Fatal(err)
	}
	specs, _ := st.ModuleSpecs(ctx, 1, "store")
	if len(specs) != 1 || specs[0].Status != store.SpecApproved || specs[0].DecidedBy != "spec-writer" ||
		specs[0].DecidedAt == "" || specs[0].DecisionNote == "" {
		t.Fatalf("spec: %+v", specs[0])
	}
	if mods, _ = st.Modules(ctx, 1); mods[0].Status != "planned" {
		t.Fatalf("module status changed to %s", mods[0].Status)
	}
}

func TestPromptTelemetry(t *testing.T) {
	in := Input{Vision: "v", Module: store.Module{Key: "orders", Title: "Orders"}}
	if strings.Contains(Prompt(in), "What the running app reports") {
		t.Error("section without telemetry")
	}
	in.Telemetry = "### Failing\n\n- `GET /orders/{id}`: 2 of 40 failed (5.0%)"
	p := Prompt(in)
	if !strings.Contains(p, "# What the running app reports") || !strings.Contains(p, "`GET /orders/{id}`: 2 of 40 failed") {
		t.Errorf("prompt:\n%s", p)
	}
}

// Answers to questions about other parts of the project reach the prompt.
func TestPromptOtherAnswers(t *testing.T) {
	p := Prompt(Input{OtherAnswers: []store.Question{{Question: "Format?", Answer: "YAML.", SourceKind: store.SourceModule, SourceRef: "files"}}})
	if !strings.Contains(p, "About module files\nQ: Format?\nA: YAML.") {
		t.Errorf("prompt lacks the answer:\n%s", p)
	}
}

// The prompt lists other work's specs, and depends_on keeps only their
// numbers, once each.
func TestDependsOn(t *testing.T) {
	other := []store.Spec{
		{ID: 57, Title: "Set up the project", ModuleKey: "core", Status: store.SpecApproved, Summary: "Vite and Vitest."},
		{ID: 60, Title: "Fix input", WorkItemID: 4, Status: store.SpecWaiting},
	}
	p := Prompt(Input{OtherSpecs: other})
	for _, want := range []string{"# Specs other work will deliver", "- 57: Set up the project (module core, approved): Vite and Vitest.", "- 60: Fix input (work item 4,"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(Prompt(Input{}), "Specs other work will deliver") {
		t.Error("section without other specs")
	}
	out, err := Parser(Rules{Known: map[int64]bool{57: true, 60: true}})(`{"specs":[{"title":"A","plan":"p","depends_on":[57,"#60",57,3,"x",1.5]}],"questions":[]}`)
	if err != nil || !slices.Equal(out.Specs[0].DependsOn, []int64{57, 60}) {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestCrashReportingPrompt(t *testing.T) {
	if p := Prompt(Input{Crashes: true}); !strings.Contains(p, "# Crash reporting") || !strings.Contains(p, "Every catch clause") {
		t.Error("prompt lacks crash reporting")
	}
	if strings.Contains(Prompt(Input{}), "# Crash reporting") {
		t.Error("crash reporting without crashes collected")
	}
}
