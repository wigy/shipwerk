package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
)

// Apps export telemetry to /otlp/ with their project's token, outside
// sign-in; the project's telemetry pages show it.
func TestTelemetry(t *testing.T) {
	ctx := context.Background()
	g := newFakeGoogle(t)
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tdb, err := telemetry.Open(ctx, filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tdb.Close() })
	collector := telemetry.NewCollector(tdb, 10)
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { collector.Run(cctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	otlp := &telemetry.Receiver{Collector: collector, Project: TelemetrySource(st)}
	actor, _ := st.ActorByName(ctx, "wigy")
	srv, err := New(st, actor, Options{Telemetry: tdb, OTLP: otlp, Auth: &Auth{GoogleClientID: "cid", GoogleClientSecret: "secret",
		Admins: []string{"boss@example.com"}, ClaimActor: "wigy",
		AuthURL: g.URL + "/auth", TokenURL: g.URL + "/token", UserInfoURL: g.URL + "/userinfo"}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.opts.Auth.PublicURL = ts.URL
	e := &testEnv{st: st, actor: actor, srv: srv, ts: ts}

	token, err := st.EnsureTelemetryToken(ctx, 1, actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute).UnixNano()
	body := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.version","value":{"stringValue":"v1.0.0"}}]},
		"scopeSpans":[{"spans":[{"name":"GET /orders/{id}","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",
		"attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/orders/{id}"}}]}]}]}]}`,
		at, at+int64(40*time.Millisecond))
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/otlp/v1/traces", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Origin", "https://app.example.com") // not a sign-in and not same-origin: still accepted
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("export: %s %s", res.Status, b)
	}
	if err := collector.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// Signed out, the pages need a sign-in.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if res, _ := noRedirect.Get(ts.URL + "/projects/1/telemetry"); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("signed out: %s", res.Status)
	}
	c, _ := e.browser(t, g, "boss@example.com")
	page := func(path string) string {
		t.Helper()
		res, err := c.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Fatalf("GET %s: %s", path, res.Status)
		}
		return string(b)
	}
	p := page("/projects/1/telemetry")
	for _, want := range []string{"GET /orders/{id}", "40 ms", "v1.0.0", token, "OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20" + token} {
		if !strings.Contains(p, want) {
			t.Errorf("telemetry page lacks %q", want)
		}
	}
	if p := page("/projects/1/telemetry?window=7d&env=&version=v1.0.0&compare=v0.9.0"); !strings.Contains(p, "p95 in v0.9.0") {
		t.Errorf("no comparison column")
	}
	p = page("/projects/1/telemetry/http?name=GET+%2Forders%2F%7Bid%7D&window=1h")
	if !strings.Contains(p, "By version") || !strings.Contains(p, "<code>v1.0.0</code>") || !strings.Contains(p, "40 ms") {
		t.Errorf("name page:\n%s", p)
	}
	if res, _ := c.Get(ts.URL + "/projects/1/telemetry/nope?name=x"); res.StatusCode != 404 {
		t.Errorf("unknown kind: %s", res.Status)
	}

	// The tick boxes choose what the project keeps.
	p = page("/projects/1/telemetry")
	if !strings.Contains(p, `name="http" checked`) || strings.Contains(p, "not collected") {
		t.Errorf("all kinds should be ticked at first")
	}
	put, _ := http.NewRequest(http.MethodPut, ts.URL+"/projects/1/telemetry/kinds", strings.NewReader("event=on"))
	put.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res, err := c.Do(put); err != nil || res.StatusCode != 200 {
		t.Fatalf("save kinds: %v %v", res, err)
	}
	if k, _ := st.TelemetryKinds(ctx, 1); k != (store.TelemetryKinds{Events: true}) {
		t.Errorf("kinds = %+v", k)
	}
	p = page("/projects/1/telemetry")
	if strings.Count(p, "not collected") != 2 || !strings.Contains(p, `name="event" checked`) || strings.Contains(p, `name="http" checked`) {
		t.Errorf("after unticking HTTP and queries:\n%s", p)
	}
	// The next export's HTTP span is dropped.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/otlp/v1/traces", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 200 {
		t.Fatalf("export: %v %v", res, err)
	}
	collector.Sync(ctx)
	if stats, _ := tdb.Stats(ctx, telemetry.Filter{ProjectID: 1, Since: time.Now().Add(-time.Hour), Kind: telemetry.KindHTTP}); len(stats) != 1 || stats[0].Count != 1 {
		t.Errorf("HTTP stats after unticking: %+v", stats)
	}

	// Replacing the token stops the old one.
	res, err = c.Post(ts.URL+"/projects/1/telemetry/token", "application/x-www-form-urlencoded", nil)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("replace: %v %v", res, err)
	}
	if _, _, err := st.TelemetryProject(ctx, token); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old token: %v", err)
	}
}
