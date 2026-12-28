package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/store"
)

// A finished planning run pushes the vision to the repository; a failed
// push is shown and leaves the plan in place.
func TestPlanningPublishesVision(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"type": "message", "role": "assistant", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": `{"modules":[{"key":"cart","title":"Cart","summary":"s","body_md":"b"}],"relations":[],"questions":[],"icon":"<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'><rect width='64' height='64'/></svg>"}`}},
			"usage":   map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	defer model.Close()
	e := newEnv(t, Options{LocalLLM: http.NotFoundHandler(), LocalLLMBaseURL: model.URL})
	e.srv.checkouts = &checkout.Checkouts{Store: e.st, Dir: filepath.Join(tmp, "repos")}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin := filepath.Join(tmp, "origin.git")
	git("init", "-q", "--bare", "-b", "main", origin)
	// The project's only repository is new: empty, and without a checkout.
	// Its GitHub URL leads to the local origin.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+origin+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/wigy/shipwerk")
	repos, err := e.st.Repositories(ctx, 1)
	if err != nil || len(repos) != 1 || repos[0].LocalPath != "" {
		t.Fatalf("example project's repositories: %+v %v", repos, err)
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
	if run.Status != "done" || !strings.Contains(page, "VISION.md and shipwerk.yml were committed to shipwerk (main) and pushed") {
		t.Fatalf("run %s %q note %q", run.Status, run.Error, run.Note)
	}
	if got := git("-C", origin, "show", "main:VISION.md"); got != "# A shop" {
		t.Errorf("VISION.md: %q", got)
	}
	// The planner drew the project's icon, as it had none: pages show it
	// and the manifest keeps it.
	if got := git("-C", origin, "show", "main:shipwerk.yml"); !strings.Contains(got, "name: Shipwerk") || !strings.Contains(got, "<rect") {
		t.Errorf("shipwerk.yml: %s", got)
	}
	src := regexp.MustCompile(`<img class="side-mark" src="(/projects/1/icon\?v=[0-9a-f]+)"`).FindStringSubmatch(get(t, e.ts.URL+"/"))
	if src == nil {
		t.Fatal("the project's card has no icon")
	}
	res, err := http.Get(e.ts.URL + src[1])
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("Content-Type") != "image/svg+xml" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("icon: %s %v", res.Status, res.Header)
	}

	if repos, _ = e.st.Repositories(ctx, 1); repos[0].LocalPath != filepath.Join(tmp, "repos", "p1-shipwerk") {
		t.Fatalf("checkout not saved: %+v", repos[0])
	}

	git("-C", repos[0].LocalPath, "remote", "set-url", "origin", filepath.Join(tmp, "gone"))
	run, page = plan("# A bigger shop")
	if run.Status != "done" || !strings.Contains(page, "wasn&#39;t updated in the repository") {
		t.Fatalf("run %s note %q", run.Status, run.Note)
	}
}
