package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// A finished planning run pushes the vision to the repository; a failed
// push is shown and leaves the plan in place.
func TestPlanningPublishesVision(t *testing.T) {
	ctx := context.Background()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"type": "message", "role": "assistant", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": `{"modules":[{"key":"cart","title":"Cart","summary":"s","body_md":"b"}],"relations":[],"questions":[]}`}},
			"usage":   map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	defer model.Close()
	e := newEnv(t, Options{LocalLLM: http.NotFoundHandler(), LocalLLMBaseURL: model.URL})
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	tmp := t.TempDir()
	origin, local := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "local")
	git("init", "-q", "--bare", "-b", "main", origin)
	git("clone", "-q", origin, local)
	git("-C", local, "commit", "-q", "--allow-empty", "-m", "first")
	git("-C", local, "push", "-q", "origin", "HEAD:main")
	// The example project's own repository has no checkout and is passed over.
	if _, err := e.st.AddRepository(ctx, store.Repository{ProjectID: 1, Name: "app", URL: "https://github.com/o/app",
		DefaultBranch: "main", LocalPath: local}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	vision, _ := e.st.ContextByName(ctx, "vision")
	plan := func(body string) (store.Run, string) {
		t.Helper()
		if err := e.st.SaveDocument(ctx, 1, vision.ID, e.actor.ID, body); err != nil {
			t.Fatal(err)
		}
		if res, _ := e.post(t, "/projects/1/planning/runs", nil); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("start planning: %s", res.Status)
		}
		for range 1000 {
			if strings.Contains(get(t, e.ts.URL+"/projects/1/planning/status"), `"running":false`) {
				runs, _ := e.st.Runs(ctx, 1, 1)
				return runs[0], get(t, e.ts.URL+"/projects/1/planning")
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("planning didn't end")
		return store.Run{}, ""
	}

	run, page := plan("# A shop")
	if run.Status != "done" || !strings.Contains(page, "VISION.md was committed to app (main) and pushed") {
		t.Fatalf("run %s %q note %q", run.Status, run.Error, run.Note)
	}
	if got := git("-C", origin, "show", "main:VISION.md"); got != "# A shop" {
		t.Errorf("VISION.md: %q", got)
	}

	git("-C", local, "remote", "set-url", "origin", filepath.Join(tmp, "gone"))
	run, page = plan("# A bigger shop")
	if run.Status != "done" || !strings.Contains(page, "wasn&#39;t updated in the repository") {
		t.Fatalf("run %s note %q", run.Status, run.Note)
	}
}
