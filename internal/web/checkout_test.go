package web

import (
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkout"
)

// Adding a repository clones it; a failure shows on its card with a button
// to try again, and a corrected URL clones by itself.
func TestRepositoryCheckout(t *testing.T) {
	e := newEnv(t, Options{})
	tmp := t.TempDir()
	e.srv.checkouts = &checkout.Checkouts{Store: e.st, Dir: filepath.Join(tmp, "repos")}
	good := filepath.Join(tmp, "good")
	if out, err := exec.Command("git", "init", "-q", "-b", "main", good).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	form := url.Values{"name": {"app"}, "url": {"file://" + filepath.Join(tmp, "bad")}, "default_branch": {"main"}, "local_path": {"/etc"}}
	if res, body := e.post(t, "/projects/1/repositories", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: %d %s", res.StatusCode, body)
	}
	const status = "/projects/1/repositories/2/checkout"
	await := func(want string) string {
		t.Helper()
		var page string
		for range 500 {
			if page = get(t, e.ts.URL+status); strings.Contains(page, want) {
				return page
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no %q in %s", want, page)
		return ""
	}
	if page := await("Cloning failed"); !strings.Contains(page, "Try again") {
		t.Errorf("no retry: %s", page)
	}
	for _, page := range []string{"/projects/1/settings", "/projects/1/setup/repository"} {
		if p := get(t, e.ts.URL+page); !strings.Contains(p, `data-live-url="`+status) || !strings.Contains(p, "Cloning failed") || strings.Contains(p, "local_path") {
			t.Errorf("%s doesn't show the state, or asks for a folder", page)
		}
	}
	if res, _ := e.post(t, status, nil); res.StatusCode != http.StatusSeeOther {
		t.Errorf("try again: %d", res.StatusCode)
	}
	form.Set("url", "file://"+good)
	req, _ := http.NewRequest("PUT", e.ts.URL+"/projects/1/repositories/2", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusNoContent {
		t.Fatalf("save: %v %v", res, err)
	}
	res.Body.Close()
	await("✓ Cloned")
	if r, _ := e.st.Repository(t.Context(), 1, 2); r.LocalPath != filepath.Join(tmp, "repos", "p1-app") {
		t.Errorf("cloned to %s", r.LocalPath)
	}
}
