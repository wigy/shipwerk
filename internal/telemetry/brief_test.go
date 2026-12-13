package telemetry

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestBrief(t *testing.T) {
	ctx := context.Background()
	e := setup(t, 10, false)
	if b, err := (*DB)(nil).Brief(ctx, 1, BriefOptions{}); b != "" || err != nil {
		t.Fatalf("nil db: %q %v", b, err)
	}
	if b, err := e.db.Brief(ctx, 1, BriefOptions{}); b != "" || err != nil {
		t.Fatalf("no data: %q %v", b, err)
	}
	now := time.Now()
	e.c.Now = func() time.Time { return now }
	var recs []Record
	add := func(env, version, kind, name string, n int, ms int, failed int) {
		for i := range n {
			recs = append(recs, Record{ProjectID: 1, Env: env, Version: version, Kind: kind, Name: name,
				At: now.Add(-time.Hour), Duration: time.Duration(ms) * time.Millisecond, Error: i < failed,
				Attrs: map[string]string{"email": "secret@example.com"}})
		}
	}
	add("production", "v1.0.0", KindHTTP, "GET /orders/{id}", 20, 20, 0)
	add("production", "v1.1.0", KindHTTP, "GET /orders/{id}", 20, 200, 2)
	add("production", "v1.1.0", KindDB, "SELECT * FROM orders WHERE id = ?", 40, 3, 0)
	add("production", "v1.1.0", KindEvent, "order.placed", 7, 0, 1)
	add("qa", "v1.2.0-rc.1", KindHTTP, "POST /orders", 3, 5, 0)
	e.c.add(recs)
	if err := e.c.flush(ctx); err != nil {
		t.Fatal(err)
	}

	b, err := e.db.Brief(ctx, 1, BriefOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"in the production environment", "`GET /orders/{id}` | 40 | 2 (5.0%)",
		"`SELECT * FROM orders WHERE id = ?` | 40 | 0", "### Failing", "`GET /orders/{id}`: 2 of 40 failed", "versions, newest first: v1.1.0, v1.0.0)",
		"### Slower in the latest version", "in v1.1.0", "in v1.0.0", "`order.placed`: 7 (1 failures)"} {
		if !strings.Contains(b, want) {
			t.Errorf("brief lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "POST /orders") || strings.Contains(b, "secret@example.com") {
		t.Errorf("brief has QA data or attribute values:\n%s", b)
	}

	// One version in one environment, as QA tests it.
	b, _ = e.db.Brief(ctx, 1, BriefOptions{Env: "qa", Version: "v1.2.0-rc.1"})
	if !strings.Contains(b, "`POST /orders`") || strings.Contains(b, "GET /orders") || strings.Contains(b, "Slower") {
		t.Errorf("QA brief:\n%s", b)
	}
	if b, _ := e.db.Brief(ctx, 1, BriefOptions{Env: "qa", Version: "v9.9.9"}); b != "" {
		t.Errorf("unknown version: %q", b)
	}
}
