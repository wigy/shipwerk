package planner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

const goodReply = "```json\n" + `{
  "modules": [
    {"key": "Web UI", "title": "Web UI", "summary": "Pages.", "description": "# UI"},
    {"key": "store", "title": "Store", "summary": "Persistence.", "description": "SQLite"}
  ],
  "relations": [
    {"from": "web-ui", "to": "store", "kind": "depends_on", "label": "reads"},
    {"from": "web-ui", "to": "store", "kind": "depends_on"},
    {"from": "web-ui", "to": "ghost", "kind": "uses"},
    {"from": "store", "to": "store", "kind": "uses"},
    {"from": "store", "to": "web-ui", "kind": "weird"}
  ],
  "questions": [{"question": "Which database?", "reason": "Affects store"}, {"question": "  "}]
}` + "\n```"

func TestParse(t *testing.T) {
	p, err := Parse(goodReply)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Modules) != 2 || p.Modules[0].Key != "web-ui" || p.Modules[1].BodyMD != "SQLite" {
		t.Fatalf("modules: %+v", p.Modules)
	}
	want := []store.Relation{
		{From: "web-ui", To: "store", Kind: "depends_on", Label: "reads"},
		{From: "store", To: "web-ui", Kind: "uses"},
	}
	if len(p.Relations) != len(want) {
		t.Fatalf("relations: %+v", p.Relations)
	}
	for i := range want {
		if p.Relations[i] != want[i] {
			t.Errorf("relation %d: %+v, want %+v", i, p.Relations[i], want[i])
		}
	}
	if len(p.Questions) != 1 || p.Questions[0].Reason != "Affects store" {
		t.Fatalf("questions: %+v", p.Questions)
	}
}

func TestParseErrors(t *testing.T) {
	for name, in := range map[string]string{
		"no json":    "I need more info",
		"bad json":   "{modules: }",
		"no modules": `{"modules": []}`,
		"duplicate":  `{"modules": [{"key":"a","title":"A"},{"key":"A","title":"B"}]}`,
		"no title":   `{"modules": [{"key":"a"}]}`,
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestPrompt(t *testing.T) {
	p := Prompt(Input{
		Vision:     "Build X",
		Decisions:  []store.Item{{Title: "Use Go", Status: "accepted", BodyMD: "Single binary."}},
		Milestones: []store.Item{{Title: "Foundation", Status: "in_progress"}},
		Modules:    []store.Module{{Key: "a", Title: "A"}},
		Questions: []store.Question{
			{Question: "Q1?", Answer: "yes", AnsweredBy: "wigy"},
			{Question: "Q2?"},
		},
	})
	for _, want := range []string{"# Vision\n\nBuild X", "## Use Go (accepted)\n\nSingle binary.", "# Milestones\n\n## Foundation (in progress)", `"key": "a"`, "Q: Q1?\nA (wigy): yes", "- Q2?", "complete updated plan"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q:\n%s", want, p)
		}
	}
}

// fakeModel serves Messages API replies in order.
func fakeModel(t *testing.T, replies ...string) (*llm.Client, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req llm.Request
		json.NewDecoder(r.Body).Decode(&req)
		if !strings.Contains(req.System, "## Output format") {
			t.Errorf("system prompt lacks the output contract")
		}
		i := int(calls.Add(1)) - 1
		json.NewEncoder(w).Encode(llm.Response{Type: "message", Role: "assistant",
			Content: []llm.ContentBlock{{Type: "text", Text: replies[min(i, len(replies)-1)]}},
			Usage:   llm.Usage{InputTokens: 10, OutputTokens: 5}})
	}))
	t.Cleanup(srv.Close)
	return &llm.Client{BaseURL: srv.URL}, &calls
}

func setup(t *testing.T) (*store.Store, store.Agent, int64) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	agent, err := st.Agent(ctx, AgentKey)
	if err != nil {
		t.Fatal(err)
	}
	wigy, _ := st.ActorByName(ctx, "wigy")
	return st, agent, wigy.ID
}

func TestRunAppliesPlanAndRetriesBadReply(t *testing.T) {
	ctx := context.Background()
	st, agent, wigy := setup(t)
	client, calls := fakeModel(t, "Sorry, here you go:", goodReply)

	runID, err := st.StartRun(ctx, 1, agent, 0, wigy, "prompt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartRun(ctx, 1, agent, 0, wigy, "prompt"); err != store.ErrRunActive {
		t.Fatalf("second run: %v", err)
	}
	if err := Run(ctx, st, client, agent, 1, runID, "prompt"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2 (one retry)", calls.Load())
	}
	mods, _ := st.Modules(ctx, 1)
	rels, _ := st.Relations(ctx, 1)
	qs, _ := st.Questions(ctx, 1, store.TopicPlanning)
	if len(mods) != 2 || mods[0].UpdatedBy != "vision-to-plan" || mods[0].Status != "planned" || len(rels) != 2 || len(qs) != 1 || qs[0].AskedBy != "vision-to-plan" {
		t.Fatalf("plan: %+v %+v %+v", mods, rels, qs)
	}
	runs, _ := st.Runs(ctx, 1, 1)
	if runs[0].Status != "done" || runs[0].InputTokens != 20 || runs[0].StartedBy != "wigy" {
		t.Fatalf("run: %+v", runs[0])
	}

	if err := st.SetModuleStatus(ctx, 1, mods[1].ID, "in_progress", wigy); err != nil {
		t.Fatal(err)
	}
	if err := st.SetModuleStatus(ctx, 1, mods[1].ID, "done", wigy); err == nil {
		t.Fatal("milestone status accepted for a module")
	}
	if err := st.SetModuleStatus(ctx, 2, mods[1].ID, "complete", wigy); err != store.ErrNotFound {
		t.Fatalf("other project: %v", err)
	}
	if p := Prompt(Input{Modules: []store.Module{{Key: "store", Status: "in_progress"}}}); !strings.Contains(p, `"status": "in_progress"`) {
		t.Errorf("prompt lacks module status:\n%s", p)
	}

	// Re-planning keeps module identity and status by key and removes dropped modules.
	client2, _ := fakeModel(t, `{"modules":[{"key":"store","title":"Storage","summary":"s"}],"relations":[],"questions":[]}`)
	runID, _ = st.StartRun(ctx, 1, agent, 0, wigy, "p2")
	if err := Run(ctx, st, client2, agent, 1, runID, "p2"); err != nil {
		t.Fatal(err)
	}
	mods2, _ := st.Modules(ctx, 1)
	if len(mods2) != 1 || mods2[0].ID != mods[1].ID || mods2[0].Title != "Storage" || mods2[0].Status != "in_progress" {
		t.Fatalf("replanned: %+v (before %+v)", mods2, mods)
	}
	if rels, _ := st.Relations(ctx, 1); len(rels) != 0 {
		t.Fatalf("relations not replaced: %+v", rels)
	}
}

func TestRunFailureIsRecorded(t *testing.T) {
	ctx := context.Background()
	st, agent, wigy := setup(t)
	client, _ := fakeModel(t, "no json at all")
	runID, _ := st.StartRun(ctx, 1, agent, 0, wigy, "prompt")
	if err := Run(ctx, st, client, agent, 1, runID, "prompt"); err == nil {
		t.Fatal("expected error")
	}
	runs, _ := st.Runs(ctx, 1, 1)
	if runs[0].Status != "failed" || !strings.Contains(runs[0].Error, "no JSON") || runs[0].Response != "no json at all" {
		t.Fatalf("run: %+v", runs[0])
	}
	// A failed run doesn't block the next one.
	if _, err := st.StartRun(ctx, 1, agent, 0, wigy, "again"); err != nil {
		t.Fatal(err)
	}
}

func TestAnswerQuestion(t *testing.T) {
	ctx := context.Background()
	st, agent, wigy := setup(t)
	client, _ := fakeModel(t, goodReply)
	runID, _ := st.StartRun(ctx, 1, agent, 0, wigy, "p")
	if err := Run(ctx, st, client, agent, 1, runID, "p"); err != nil {
		t.Fatal(err)
	}
	qs, _ := st.Questions(ctx, 1, store.TopicPlanning)
	if err := st.AnswerQuestion(ctx, 1, qs[0].ID, "SQLite", wigy); err != nil {
		t.Fatal(err)
	}
	if err := st.AnswerQuestion(ctx, 2, qs[0].ID, "x", wigy); err != store.ErrNotFound {
		t.Fatalf("other project: %v", err)
	}
	qs, _ = st.Questions(ctx, 1, store.TopicPlanning)
	if qs[0].Answer != "SQLite" || qs[0].AnsweredBy != "wigy" || qs[0].Topic != store.TopicPlanning {
		t.Fatalf("answer: %+v", qs[0])
	}
	if other, _ := st.Questions(ctx, 1, "maintenance"); len(other) != 0 {
		t.Fatalf("questions leaked across topics: %+v", other)
	}
}

// A stopped run makes no further requests and saves nothing.
func TestStoppedRunSavesNothing(t *testing.T) {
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
	agent, _ := st.Agent(ctx, AgentKey)

	release := make(chan struct{})
	requested := make(chan struct{}, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- struct{}{}
		select {
		case <-r.Context().Done():
			return
		case <-release:
		}
		json.NewEncoder(w).Encode(llm.Response{Content: []llm.ContentBlock{{Type: "text",
			Text: `{"modules":[{"key":"a","title":"A","summary":"s","description":"d"}],"relations":[],"questions":[]}`}}})
	}))
	defer model.Close()
	defer close(release)

	c := runctl.New(st)
	run, err := c.Begin(ctx, 1, agent, 0, wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Run(run.Context, st, &llm.Client{BaseURL: model.URL}, agent, 1, run.ID, "p") }()
	<-requested
	if _, err := c.StopRun(ctx, run.ID, wigy.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("stopped run reported success")
	}
	run.End()
	if mods, _ := st.Modules(ctx, 1); len(mods) != 0 {
		t.Fatal("a stopped run saved modules")
	}
	if r, _ := st.Run(ctx, run.ID); r.Outcome() != "stopped" {
		t.Fatalf("outcome %s", r.Outcome())
	}
	if len(requested) != 0 {
		t.Fatal("stopped run sent another request")
	}
}

func TestPromptTelemetry(t *testing.T) {
	if strings.Contains(Prompt(Input{Vision: "v"}), "What the running app reports") {
		t.Error("section without telemetry")
	}
	p := Prompt(Input{Vision: "v", Telemetry: "### Business events, by count\n\n- `order.placed`: 7"})
	if !strings.Contains(p, "# What the running app reports") || !strings.Contains(p, "`order.placed`: 7") ||
		!strings.HasSuffix(p, "Return the complete updated plan.") {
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
