package web

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
)

// The Telemetry page says which part of the setup is missing, and its button
// hands the app's part to the agents as one work item.
func TestSetUpTelemetry(t *testing.T) {
	ctx := context.Background()
	e, d, repoID := deployEnv(t)
	d.TelemetryURL = "https://shipwerk.example.com"
	tdb, err := telemetry.Open(ctx, filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tdb.Close() })
	e.srv.opts.Telemetry = tdb
	const path, button = "/projects/1/telemetry", `action="/projects/1/telemetry/setup"`
	page := func(wants ...string) string {
		t.Helper()
		body := get(t, e.ts.URL+path)
		for _, w := range wants {
			if !strings.Contains(body, w) {
				t.Errorf("page lacks %q", w)
			}
		}
		return body
	}
	page("No server is configured", button)

	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvProduction, RepositoryID: repoID,
		Host: "h", Dir: "/srv/app", Container: "app", URL: e.ts.URL + "/healthz"}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	page("Production: not deployed yet")
	if _, err := d.Start(ctx, 1, store.EnvProduction, 0, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	d.Wait()
	page("Production: the latest deployment passed the settings to the app", "HTTP requests: nothing has arrived", "Crashes: nothing has arrived", button)

	res, _ := e.post(t, path+"/setup", url.Values{})
	first := res.Header.Get("Location")
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(first, "/projects/1/work/") {
		t.Fatalf("%d %q", res.StatusCode, first)
	}
	items, _ := e.st.WorkItems(ctx, 1, store.WorkFilter{})
	if len(items) != 1 || items[0].Title != telemetry.SetupTitle || items[0].State == store.WorkNew ||
		!strings.Contains(items[0].DescriptionMD, "http.route") || !strings.Contains(items[0].DescriptionMD, "arrives there") {
		t.Fatalf("%+v", items)
	}
	// Once under way, the page links to it and pressing again makes no second one.
	if body := page(`href="` + first + `"`); strings.Contains(body, button) {
		t.Error("still offers the button")
	}
	if res, _ := e.post(t, path+"/setup", url.Values{}); res.Header.Get("Location") != first {
		t.Errorf("second press: %q", res.Header.Get("Location"))
	}
}

// With everything the project keeps arriving, there is nothing to set up; an
// app that reports but has no crashes is fine.
func TestTelemetryAllArrives(t *testing.T) {
	ctx := context.Background()
	e := workEnv(t)
	tdb, err := telemetry.Open(ctx, filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tdb.Close() })
	e.srv.opts.Telemetry = tdb
	c := telemetry.NewCollector(tdb, 10)
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { c.Run(cctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	c.Submit([]telemetry.Record{{ProjectID: 1, Kind: telemetry.KindHTTP, Name: "GET /", At: time.Now(), Duration: time.Millisecond}})
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetTelemetryKinds(ctx, 1, store.TelemetryKinds{HTTP: true, Crashes: true}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	body := get(t, e.ts.URL+"/projects/1/telemetry")
	if !strings.Contains(body, "HTTP requests: arriving") || !strings.Contains(body, "Crashes: none in the last 30 days") || strings.Contains(body, "telemetry/setup") {
		t.Error("page offers a setup with everything arriving")
	}
	e.post(t, "/projects/1/telemetry/setup", url.Values{})
	if items, _ := e.st.WorkItems(ctx, 1, store.WorkFilter{}); len(items) != 0 {
		t.Errorf("made %+v", items)
	}
}
