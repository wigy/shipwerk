package instrument_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/wigy/shipwerk/internal/instrument"
	"github.com/wigy/shipwerk/internal/telemetry"
)

var registerOnce sync.Once

// openDB opens a SQLite database through the wrapped driver.
func openDB(t *testing.T) *sql.DB {
	t.Helper()
	registerOnce.Do(func() {
		plain, _ := sql.Open("sqlite", "")
		sql.Register("sqlite-test", instrument.WrapDriver(plain.Driver(), "sqlite"))
		plain.Close()
	})
	db, err := sql.Open("sqlite-test", filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
		t.Fatal(err)
	}
	return db
}

// collector is Shipwerk's own receiver, keeping everything for project 1.
func collector(t *testing.T) (*telemetry.DB, *telemetry.Collector, *httptest.Server) {
	t.Helper()
	tdb, err := telemetry.Open(context.Background(), filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tdb.Close() })
	c := telemetry.NewCollector(tdb, 100)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	rc := &telemetry.Receiver{Collector: c, Project: func(_ context.Context, token string) (telemetry.Source, error) {
		if token != "tok" {
			return telemetry.Source{}, telemetry.ErrUnknownToken
		}
		return telemetry.Source{ProjectID: 1}, nil
	}}
	srv := httptest.NewServer(http.StripPrefix("/otlp", rc))
	t.Cleanup(srv.Close)
	return tdb, c, srv
}

func TestFromEnv(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	if _, ok, err := instrument.FromEnv("v1"); ok || err != nil {
		t.Fatalf("no endpoint: %v %v", ok, err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://shipwerk.example.com/otlp/")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer%20swt_x,X-Other=a%2Cb")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=production,service.version=v1.2.0%2Bab")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")
	cfg, ok, err := instrument.FromEnv("dev")
	if !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if cfg.TracesURL != "https://shipwerk.example.com/otlp/v1/traces" || cfg.LogsURL != "" ||
		cfg.Headers["Authorization"] != "Bearer swt_x" || cfg.Headers["X-Other"] != "a,b" ||
		cfg.Resource["service.version"] != "v1.2.0+ab" || cfg.Resource["service.name"] != "shipwerk" ||
		cfg.Resource["deployment.environment.name"] != "production" {
		t.Fatalf("%+v", cfg)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	if _, ok, err := instrument.FromEnv(""); ok || err == nil {
		t.Errorf("grpc: %v %v", ok, err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	t.Setenv("OTEL_SDK_DISABLED", "true")
	if _, ok, _ := instrument.FromEnv(""); ok {
		t.Error("disabled SDK is on")
	}
}

// HTTP requests, the queries they make and events are reported in one
// trace, and Shipwerk's receiver files them under the route, the query's
// shape and the event's name.
func TestReports(t *testing.T) {
	ctx := context.Background()
	db := openDB(t) // created before Start: its CREATE isn't reported
	tdb, c, srv := collector(t)
	shutdown := instrument.Start(instrument.Config{TracesURL: srv.URL + "/otlp/v1/traces", LogsURL: srv.URL + "/otlp/v1/logs",
		Headers: map[string]string{"Authorization": "Bearer tok"}, Resource: map[string]string{"service.version": "v9.9.9"},
		BatchEvery: time.Hour})
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			shutdown(ctx)
		}
	})
	if !instrument.Enabled() {
		t.Fatal("not enabled")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		var n int
		db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM items WHERE id = ?`, r.PathValue("id")).Scan(&n)
		db.ExecContext(r.Context(), `INSERT INTO items (name) VALUES (?)`, "x")
		instrument.Event(r.Context(), "item.viewed", instrument.KV{Key: "id", Value: r.PathValue("id")})
		io.WriteString(w, "ok")
	})
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	app := httptest.NewServer(instrument.Handler(mux))
	defer app.Close()
	for _, path := range []string{"/items/1", "/items/2", "/boom", "/nope", "/static/x.css", "/healthz"} {
		res, err := http.Get(app.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	// Work in a suppressed context isn't reported.
	db.ExecContext(instrument.Suppress(ctx), `DELETE FROM items`)

	if err := shutdown(ctx); err != nil { // sends what is held
		t.Fatal(err)
	}
	stopped = true
	if instrument.Enabled() {
		t.Error("still enabled after shutdown")
	}
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-time.Hour)
	stats := func(kind string) map[string]telemetry.Stat {
		t.Helper()
		ss, err := tdb.Stats(ctx, telemetry.Filter{ProjectID: 1, Since: since, Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]telemetry.Stat{}
		for _, s := range ss {
			m[s.Name] = s
		}
		return m
	}
	httpStats := stats(telemetry.KindHTTP)
	if len(httpStats) != 3 || httpStats["GET /items/{id}"].Count != 2 || httpStats["GET /boom"].Errors != 1 {
		t.Errorf("http: %+v", httpStats) // and the unmatched /static/ and /healthz aren't there
	}
	if _, ok := httpStats["GET"]; !ok {
		t.Errorf("a request no pattern matched is named by its method: %+v", httpStats)
	}
	dbStats := stats(telemetry.KindDB)
	if dbStats["SELECT COUNT(*) FROM items WHERE id = ?"].Count != 2 || dbStats["INSERT INTO items (name) VALUES (?)"].Count != 2 || len(dbStats) != 2 {
		t.Errorf("db: %+v", dbStats)
	}
	if ev := stats(telemetry.KindEvent); ev["item.viewed"].Count != 2 {
		t.Errorf("events: %+v", ev)
	}
	// The query and the event are in the request's trace.
	reqs, _ := tdb.Samples(ctx, telemetry.Filter{ProjectID: 1, Since: since, Kind: telemetry.KindHTTP, Name: "GET /items/{id}"}, true, 10)
	evs, _ := tdb.Samples(ctx, telemetry.Filter{ProjectID: 1, Since: since, Kind: telemetry.KindEvent}, false, 10)
	if len(reqs) == 0 || len(evs) == 0 || reqs[0].Version != "v9.9.9" {
		t.Fatalf("samples: %+v %+v", reqs, evs)
	}
	traces := map[string]bool{}
	for _, e := range evs {
		traces[e.TraceID] = true
	}
	if !traces[reqs[0].TraceID] {
		t.Errorf("request trace %s not among the events' %v", reqs[0].TraceID, traces)
	}
}

// Without Start nothing is recorded and the wrappers pass through.
func TestDisabled(t *testing.T) {
	if instrument.Enabled() {
		t.Fatal("enabled")
	}
	db := openDB(t)
	if _, err := db.Exec(`INSERT INTO items (name) VALUES (?)`, "a"); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM items`).Scan(&name); err != nil || name != "a" {
		t.Fatalf("%q %v", name, err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO items (name) VALUES (?)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stmt.Exec("b"); err != nil {
		t.Fatal(err)
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	instrument.Event(context.Background(), "nothing") // no exporter: returns
	h := instrument.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Body.String() != "ok" {
		t.Error(rec.Body.String())
	}
}

// A full buffer drops records rather than waiting.
func TestFullBufferDrops(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	shutdown := instrument.Start(instrument.Config{LogsURL: srv.URL, BatchEvery: time.Hour, BatchSize: 1, Buffer: 2,
		Client: &http.Client{Timeout: 200 * time.Millisecond}})
	start := time.Now()
	for range 50 {
		instrument.Event(context.Background(), "e", instrument.KV{Key: "k", Value: strings.Repeat("x", 10)})
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Errorf("recording waited %s", time.Since(start))
	}
	if instrument.Dropped() == 0 {
		t.Error("nothing dropped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdown(ctx)
}
