package qa

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
)

func TestParse(t *testing.T) {
	specs := []store.Spec{{ID: 3, Title: "A"}, {ID: 4, Title: "B"}}
	reply := "Steps: I sent {\"x\":1}.\n{\"results\":[{\"spec\":3,\"passed\":true,\"notes\":\"ok\"},{\"spec\":4,\"passed\":false,\"notes\":\"step 2: 404\"}],\"summary\":\"B fails.\"}"
	r, err := Parse(reply, specs)
	if err != nil || r.Passed() {
		t.Fatalf("%+v %v", r, err)
	}
	if f := r.Failures(specs); !strings.Contains(f, "Spec 4 (B): step 2: 404") || strings.Contains(f, "Spec 3") {
		t.Errorf("%q", f)
	}
	for name, bad := range map[string]string{
		"missing spec": `{"results":[{"spec":3,"passed":true}]}`,
		"unknown spec": `{"results":[{"spec":3,"passed":true},{"spec":9,"passed":true}]}`,
		"repeated":     `{"results":[{"spec":3,"passed":true},{"spec":3,"passed":true}]}`,
		"no json":      "all good",
	} {
		if _, err := Parse(bad, specs); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Steps the agent can't follow are neither a pass nor a failure.
func TestParseUntestable(t *testing.T) {
	specs := []store.Spec{{ID: 3, Title: "A"}, {ID: 4, Title: "B"}}
	r, err := Parse(`{"results":[{"spec":3,"passed":true},{"spec":4,"passed":true,"untestable":true,"notes":"step 1 runs npm in the repository"}],"summary":"B can't be tested here."}`, specs)
	if err != nil || r.Passed() || r.Failed() {
		t.Fatalf("%+v %v", r, err)
	}
	if u := r.Untested(specs); !strings.Contains(u, "Spec 4 (B): step 1 runs npm") || strings.Contains(u, "Spec 3") {
		t.Errorf("%q", u)
	}
	r, _ = Parse(`{"results":[{"spec":3,"passed":false,"notes":"500"},{"spec":4,"passed":false,"untestable":true,"notes":"npm"}]}`, specs)
	if f := r.Failures(specs); !r.Failed() || !strings.Contains(f, "Spec 3 (A): 500") || !strings.Contains(f, "couldn't test these") {
		t.Errorf("%q", f)
	}
	v, notes, err := JobQA{}.Report(store.Job{SpecID: 4}, `{"results":[{"spec":4,"passed":false,"untestable":true,"notes":"npm"}],"summary":"Can't."}`)
	if err != nil || v != orchestrator.QAUntestable || !strings.Contains(notes, "npm") {
		t.Errorf("%v %q %v", v, notes, err)
	}
}

func TestPrompt(t *testing.T) {
	p := Prompt(store.WorkItem{Type: store.WorkFeature, Title: "Login"},
		store.Deployment{Env: store.EnvQA, Commit: "abc", URL: "http://qa"},
		[]store.Spec{{ID: 7, Title: "Form", TestMD: "1. Open /login"}}, "Register at /join.")
	for _, want := range []string{"# Feature: Login", "QA, commit abc, at http://qa", "## Spec 7: Form", "1. Open /login", "It is a test server", "# How to test this app", "Register at /join."} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
}

// The QA agent is told what the version it tests reported.
func TestPromptTelemetry(t *testing.T) {
	ctx := context.Background()
	tdb, err := telemetry.Open(ctx, filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	c := telemetry.NewCollector(tdb, 10)
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { c.Run(cctx); close(done) }()
	defer func() { cancel(); <-done }()
	c.Submit([]telemetry.Record{{ProjectID: 1, Env: store.EnvQA, Version: "v1.0.0-rc.1", Kind: telemetry.KindHTTP,
		Name: "POST /orders", At: time.Now(), Duration: 5 * time.Millisecond, Error: true}})
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	tester := &Tester{Telemetry: tdb}
	dep := store.Deployment{ProjectID: 1, Env: store.EnvQA, Version: "v1.0.0-rc.1"}
	if s := tester.telemetry(ctx, dep); !strings.Contains(s, "# What this server reported") || !strings.Contains(s, "`POST /orders`: 1 of 1 failed") {
		t.Errorf("section:\n%s", s)
	}
	dep.Version = ""
	if s := tester.telemetry(ctx, dep); s != "" {
		t.Errorf("unnamed build: %q", s)
	}
	if s := (&Tester{}).telemetry(ctx, store.Deployment{Version: "v1"}); s != "" {
		t.Errorf("no telemetry: %q", s)
	}
}

func TestDisputedPrompt(t *testing.T) {
	j := store.Job{SpecBody: "No changes to validation rules.", Summary: "The validator allows it."}
	if Disputed(j, "x") != "" {
		t.Error("a section without a dispute")
	}
	j.DisputedBy = "qa"
	p := Disputed(j, "Step 7 shows legal.")
	for _, want := range []string{"Step 7 shows legal.", "The validator allows it.", "No changes to validation rules."} {
		if !strings.Contains(p, want) {
			t.Errorf("lacks %q:\n%s", want, p)
		}
	}
}
