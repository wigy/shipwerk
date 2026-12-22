package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

// fakeGoogle signs in whoever its email field names.
type fakeGoogle struct {
	*httptest.Server
	email    string
	verified bool
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	g := &fakeGoogle{verified: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != "cid" || !strings.HasSuffix(q.Get("redirect_uri"), "/auth/google/callback") {
			http.Error(w, "bad request", 400)
			return
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=c-"+url.QueryEscape(g.email)+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("client_secret") != "secret" || !strings.HasPrefix(r.PostFormValue("code"), "c-") {
			http.Error(w, "bad", 400)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"access_token": "t-" + strings.TrimPrefix(r.PostFormValue("code"), "c-")})
	})
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		email := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer t-")
		json.NewEncoder(w).Encode(map[string]any{"email": email, "email_verified": g.verified})
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

func authEnv(t *testing.T) (*testEnv, *fakeGoogle) {
	t.Helper()
	g := newFakeGoogle(t)
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	actor, _ := st.ActorByName(context.Background(), "wigy")
	srv, err := New(st, actor, Options{Auth: &Auth{GoogleClientID: "cid", GoogleClientSecret: "secret",
		Admins: []string{"Boss@Example.com"}, Allowed: SplitEmails("ann@example.com, bob@example.com"), ClaimActor: "wigy",
		AuthURL: g.URL + "/auth", TokenURL: g.URL + "/token", UserInfoURL: g.URL + "/userinfo"}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.opts.Auth.PublicURL = ts.URL
	return &testEnv{st: st, actor: actor, srv: srv, ts: ts}, g
}

// browser signs in as email and returns a client with its cookies.
func (e *testEnv) browser(t *testing.T, g *fakeGoogle, email string) (*http.Client, *http.Response) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	g.email = email
	res, err := c.Get(e.ts.URL + "/auth/google?next=/settings")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return c, res
}

func TestSignIn(t *testing.T) {
	ctx := context.Background()
	e, g := authEnv(t)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// Signed out: pages send to the sign-in, writes are refused; the
	// health check, static files and the sign-in page are open.
	res, _ := noRedirect.Get(e.ts.URL + "/projects/1")
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/login?next=%2Fprojects%2F1" {
		t.Fatalf("signed out: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	res, _ = http.Post(e.ts.URL+"/projects/1/planning/runs", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("signed-out write: %d", res.StatusCode)
	}
	for _, p := range []string{"/healthz", "/login", "/static/app.css"} {
		if res, _ := noRedirect.Get(e.ts.URL + p); res.StatusCode != 200 {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
	if body := get(t, e.ts.URL+"/login"); strings.Contains(body, ">wigy<") || !strings.Contains(body, "Sign in with Google") {
		t.Error("the sign-in page shows a user")
	}

	// Strangers and unverified emails are refused.
	if _, res := e.browser(t, g, "eve@example.com"); !strings.HasSuffix(res.Request.URL.String(), "/login?m=denied") {
		t.Errorf("stranger ended at %s", res.Request.URL)
	}
	g.verified = false
	if _, res := e.browser(t, g, "ann@example.com"); !strings.HasSuffix(res.Request.URL.String(), "/login?m=failed") {
		t.Errorf("unverified ended at %s", res.Request.URL)
	}
	g.verified = true

	// The admin takes over the default actor and may change global settings.
	boss, res := e.browser(t, g, "boss@example.com")
	if res.Request.URL.Path != "/settings" {
		t.Fatalf("admin ended at %s", res.Request.URL)
	}
	if a, err := e.st.ActorByEmail(ctx, "boss@example.com"); err != nil || a.ID != e.actor.ID {
		t.Fatalf("the admin didn't take over wigy: %+v %v", a, err)
	}
	res, _ = boss.PostForm(e.ts.URL+"/settings/agents/coder", url.Values{"provider": {"claude-code"}, "model": {"claude-sonnet-5-5"},
		"max_parallel": {"1"}, "system_prompt": {"p"}})
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin save: %d", res.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPut, e.ts.URL+"/settings/checkpoints/merge_pr", strings.NewReader("mode=auto"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res, _ := boss.Do(req); res.StatusCode >= 300 {
		t.Errorf("admin checkpoint: %d", res.StatusCode)
	}

	// Others read global settings but can't change them; their own work is
	// theirs.
	ann, _ := e.browser(t, g, "ann@example.com")
	res, _ = ann.Get(e.ts.URL + "/settings")
	body := readBody(res)
	if res.StatusCode != 200 || !strings.Contains(body, "only admins can change them") || !strings.Contains(body, "<fieldset class=\"plain\" disabled>") {
		t.Fatalf("settings for a user: %d", res.StatusCode)
	}
	res, _ = ann.PostForm(e.ts.URL+"/settings/agents/coder", url.Values{"model": {"x"}})
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("user saved an agent: %d", res.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodPut, e.ts.URL+"/settings/checkpoints/merge_pr", strings.NewReader("mode=human"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res, _ := ann.Do(req); res.StatusCode != http.StatusForbidden {
		t.Errorf("user set a checkpoint: %d", res.StatusCode)
	}
	if res, _ := ann.PostForm(e.ts.URL+"/agents/coder/stop", nil); res.StatusCode != http.StatusForbidden {
		t.Errorf("user stopped an agent: %d", res.StatusCode)
	}
	if res, _ := ann.PostForm(e.ts.URL+"/projects/1/milestones", url.Values{"title": {"M1"}}); res.StatusCode != 200 {
		t.Fatalf("user creates a milestone: %d", res.StatusCode)
	}
	ms, _ := e.st.Items(ctx, store.Milestones, 1)
	annActor, _ := e.st.ActorByEmail(ctx, "ann@example.com")
	if len(ms) == 0 || ms[len(ms)-1].CreatedBy != "ann@example.com" || annActor.Name != "ann@example.com" {
		t.Fatalf("attribution: %+v %+v", ms, annActor)
	}
	if page := get2(t, ann, e.ts.URL+"/"); !strings.Contains(page, "ann@example.com") || strings.Contains(page, ">admin<") {
		t.Error("the top bar doesn't show the user")
	}

	// Signing out ends the session.
	res, _ = ann.PostForm(e.ts.URL+"/logout", nil)
	if !strings.HasSuffix(res.Request.URL.String(), "/login?m=out") {
		t.Fatalf("logout ended at %s", res.Request.URL)
	}
	if res, _ := ann.Get(e.ts.URL + "/projects/1"); res.Request.URL.Path != "/login" {
		t.Error("still signed in after signing out")
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{"/settings": "/settings", "//evil.com": "/", "https://evil.com": "/", "/\\evil.com": "/", "": "/"} {
		if got := safeNext(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func readBody(res *http.Response) string {
	defer res.Body.Close()
	var b strings.Builder
	buf := make([]byte, 32<<10)
	for {
		n, err := res.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			return b.String()
		}
	}
}

func get2(t *testing.T, c *http.Client, url string) string {
	t.Helper()
	res, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	return readBody(res)
}
