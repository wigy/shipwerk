package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestQARunnerSettings(t *testing.T) {
	ctx := context.Background()
	e, _, repoID := deployEnv(t)
	api := func() *httptest.Server {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			code, msg := 404, "deployment not found"
			if r.Header.Get("Authorization") != "Bearer good-token" {
				code, msg = 401, "missing or invalid bearer token"
			}
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"error":{"code":"x","message":%q}}`, msg)
		}))
		t.Cleanup(ts.Close)
		return ts
	}
	one, two := api(), api()
	save := func(env, addr, token, want string) {
		t.Helper()
		res, body := e.post(t, "/projects/1/deploy/"+env, url.Values{"repository": {strconv.FormatInt(repoID, 10)}, "kind": {"runner"},
			"runner_api": {addr}, "runner_token": {token}, "action": {"save"}})
		if want == "" && res.StatusCode != http.StatusSeeOther || want != "" && (res.StatusCode != 422 || !strings.Contains(body, want)) {
			t.Errorf("%s %s %q: %d, want %q", env, addr, token, res.StatusCode, want)
		}
		if token != "" && strings.Contains(body, token) {
			t.Error("the page shows the token")
		}
	}
	save("production", one.URL, "good-token", "only for testing")
	save("qa", "http://qa.example.com", "good-token", "must be https")
	save("qa", one.URL, "", "API token: give")
	save("qa", one.URL, "bad-token", "accept it")
	save("qa", one.URL, "good-token", "")
	save("qa", one.URL+"/", "", "")            // keeps the token
	save("qa", two.URL, "", "API token: give") // but never for another address
	tg, err := e.st.TestTarget(ctx, 1)
	if err != nil || !tg.Runner() || tg.RunnerToken != "good-token" || tg.RunnerAPI != one.URL {
		t.Fatalf("%+v %v", tg, err)
	}
	if s := fmt.Sprintf("%v %+v %#v", tg, tg, tg); strings.Contains(s, "good-token") {
		t.Error("printing a target shows the token")
	}
	body := get(t, e.ts.URL+"/projects/1/settings")
	if !strings.Contains(body, `value="`+one.URL+`"`) || !strings.Contains(body, "leave empty to keep it") || strings.Contains(body, "good-token") {
		t.Error("settings page")
	}
	// Another kind forgets the token.
	tg.Kind, tg.Dir, tg.StartCmd, tg.URL = store.TargetLocal, "/tmp/qa", "./app", "http://127.0.0.1:8099"
	if err := e.st.SetDeployTarget(ctx, tg, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	if tg, _ = e.st.TestTarget(ctx, 1); tg.RunnerToken != "" || tg.RunnerAPI != "" {
		t.Error("a local target keeps the QA Runner's token")
	}
}
