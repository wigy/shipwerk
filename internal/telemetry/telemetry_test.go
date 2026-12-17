package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

func TestFingerprint(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT * FROM users WHERE id = 42":                        "SELECT * FROM users WHERE id = ?",
		"select *\n  from users\twhere name = 'O''Brien' -- who\n": "select * from users where name = ?",
		"SELECT a FROM t WHERE id IN (1, 2, 3) AND x = -1.5":       "SELECT a FROM t WHERE id IN (?) AND x = -?",
		"INSERT INTO t (a, b) VALUES (1, 'x'), (2, 'y'), (3, 'z')": "INSERT INTO t (a, b) VALUES (?)",
		"SELECT * FROM t2 WHERE c1 = $1 AND c2 = :id2 AND c3 = ?":  "SELECT * FROM t2 WHERE c1 = $1 AND c2 = :id2 AND c3 = ?",
		`SELECT "col 1" FROM "table" /* hint 5 */ WHERE v = 0x1F`:  `SELECT "col 1" FROM "table" WHERE v = ?`,
		"SELECT * FROM t WHERE a = ?1 AND b = ?2 AND c = 3":        "SELECT * FROM t WHERE a = ?1 AND b = ?2 AND c = ?",
		"UPDATE t SET n = n + 1 WHERE id = 7":                      "UPDATE t SET n = n + ? WHERE id = ?",
	} {
		if got := Fingerprint(in); got != want {
			t.Errorf("Fingerprint(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Fingerprint(strings.Repeat("x", 1000)); len(got) > maxNameLen+len("…") {
		t.Errorf("not truncated: %d bytes", len(got))
	}
}

func TestPercentile(t *testing.T) {
	// 100 records: 90 between 5 and 10 ms, 10 between 250 and 500 ms.
	st := Stat{Count: 100, MaxMS: 400, Buckets: make([]int64, len(Bounds)+1)}
	st.Buckets[bucket(8)] = 90
	st.Buckets[bucket(300)] = 10
	if p := st.Percentile(0.5); p < 5 || p > 10 {
		t.Errorf("p50 = %v", p)
	}
	if p := st.P95MS(); p < 250 || p > 400 {
		t.Errorf("p95 = %v", p)
	}
	if p := st.Percentile(0.999); p > 400 {
		t.Errorf("p99.9 = %v, above the max", p)
	}
}

type env struct {
	db  *DB
	c   *Collector
	srv *httptest.Server
	now time.Time
}

func setup(t *testing.T, queue int, run bool) *env {
	t.Helper()
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := &env{db: db, now: time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)}
	e.c = NewCollector(db, queue)
	if run {
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { e.c.Run(cctx); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	rc := &Receiver{Collector: e.c, Project: func(_ context.Context, token string) (Source, error) {
		switch token {
		case "good":
			return Source{ProjectID: 7}, nil
		case "http-only":
			return Source{ProjectID: 8, Keep: map[string]bool{KindHTTP: true}}, nil
		case "nothing":
			return Source{ProjectID: 9, Keep: map[string]bool{}}, nil
		}
		return Source{}, ErrUnknownToken
	}}
	e.srv = httptest.NewServer(http.StripPrefix("/otlp", rc))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) post(t *testing.T, signal, contentType, token string, body []byte, gz bool) *http.Response {
	t.Helper()
	if gz {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Write(body)
		w.Close()
		body = b.Bytes()
	}
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/otlp/v1/"+signal, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if gz {
		req.Header.Set("Content-Encoding", "gzip")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res
}

func kv(k string, v any) *commonpb.KeyValue {
	var av *commonpb.AnyValue
	switch x := v.(type) {
	case string:
		av = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
	case int:
		av = &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	}
	return &commonpb.KeyValue{Key: k, Value: av}
}

func span(at time.Time, d time.Duration, kind tracepb.Span_SpanKind, name string, attrs ...*commonpb.KeyValue) *tracepb.Span {
	return &tracepb.Span{TraceId: bytes.Repeat([]byte{0xab}, 16), SpanId: []byte{1, 2, 3, 4, 5, 6, 7, 8}, Name: name, Kind: kind,
		StartTimeUnixNano: uint64(at.UnixNano()), EndTimeUnixNano: uint64(at.Add(d).UnixNano()), Attributes: attrs}
}

func traces(version string, spans ...*tracepb.Span) []byte {
	b, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "app"),
			kv("service.version", version), kv("deployment.environment.name", "production")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}})
	if err != nil {
		panic(err)
	}
	return b
}

// HTTP and database spans are rolled up by name and version, with the
// slowest record and the first error kept; other spans are not kept.
func TestTraces(t *testing.T) {
	ctx := context.Background()
	e := setup(t, 10, true)
	at := e.now
	server, client := tracepb.Span_SPAN_KIND_SERVER, tracepb.Span_SPAN_KIND_CLIENT
	get := func(d time.Duration, status int) *tracepb.Span {
		return span(at, d, server, "GET /users/{id}", kv("http.request.method", "GET"), kv("http.route", "/users/{id}"),
			kv("http.response.status_code", status), kv("url.path", "/users/42"))
	}
	withEvent := get(20*time.Millisecond, 200)
	withEvent.Events = []*tracepb.Span_Event{{Name: "order.placed", TimeUnixNano: uint64(at.UnixNano()),
		Attributes: []*commonpb.KeyValue{kv("amount", 12)}}, {Name: "exception"}}
	body := traces("v1.2.0", get(10*time.Millisecond, 200), withEvent, get(300*time.Millisecond, 500),
		span(at, 4*time.Millisecond, client, "SELECT", kv("db.system.name", "postgresql"), kv("db.query.text", "SELECT * FROM users WHERE id = 1")),
		span(at, 6*time.Millisecond, client, "SELECT", kv("db.system", "postgresql"), kv("db.statement", "SELECT * FROM users WHERE id = 2")),
		span(at, time.Millisecond, tracepb.Span_SPAN_KIND_INTERNAL, "render"))
	if res := e.post(t, "traces", "application/x-protobuf", "good", body, true); res.StatusCode != 200 {
		t.Fatalf("export: %s", res.Status)
	}
	// The same route in the next version, from a router whose route has
	// the method in it.
	e.post(t, "traces", "application/x-protobuf", "good", traces("v1.3.0", span(at, 50*time.Millisecond, server, "GET",
		kv("http.request.method", "GET"), kv("http.route", "GET /users/{id}"))), false)
	// Projects keep only the kinds they chose.
	e.post(t, "traces", "application/x-protobuf", "http-only", body, false)
	e.post(t, "traces", "application/x-protobuf", "nothing", body, false)
	if err := e.c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	for project, kinds := range map[int64]map[string]int{8: {KindHTTP: 1, KindDB: 0, KindEvent: 0}, 9: {KindHTTP: 0, KindDB: 0, KindEvent: 0}} {
		for kind, want := range kinds {
			if stats, _ := e.db.Stats(ctx, Filter{ProjectID: project, Since: at.Add(-time.Hour), Kind: kind}); len(stats) != want {
				t.Errorf("project %d keeps %d %s names, want %d", project, len(stats), kind, want)
			}
		}
	}

	f := Filter{ProjectID: 7, Since: at.Add(-time.Hour), Kind: KindHTTP}
	stats, err := e.db.Stats(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 || stats[0].Name != "GET /users/{id}" || stats[0].Count != 4 || stats[0].Errors != 1 || stats[0].MaxMS != 300 {
		t.Fatalf("http stats = %+v", stats)
	}
	f.Version = "v1.2.0"
	if stats, _ := e.db.Stats(ctx, f); len(stats) != 1 || stats[0].Count != 3 || math.Abs(stats[0].AvgMS()-110) > 0.01 {
		t.Fatalf("v1.2.0 stats = %+v", stats)
	}
	f.Version = ""
	f.Name = "GET /users/{id}"
	versions, err := e.db.VersionStats(ctx, f)
	if err != nil || len(versions) != 2 {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
	samples, err := e.db.Samples(ctx, f, true, 10)
	if err != nil {
		t.Fatal(err)
	}
	// The slowest of each version; in v1.2.0 it is also the first error.
	if len(samples) != 2 || samples[0].DurationMS != 300 || !samples[0].Error || samples[0].Detail != "500 /users/42" ||
		samples[0].TraceID != strings.Repeat("ab", 16) {
		t.Fatalf("samples = %+v", samples)
	}

	f = Filter{ProjectID: 7, Since: at.Add(-time.Hour), Kind: KindDB}
	if stats, _ := e.db.Stats(ctx, f); len(stats) != 1 || stats[0].Name != "SELECT * FROM users WHERE id = ?" || stats[0].Count != 2 {
		t.Fatalf("db stats = %+v", stats)
	}
	f.Kind = KindEvent
	if stats, _ := e.db.Stats(ctx, f); len(stats) != 1 || stats[0].Name != "order.placed" || stats[0].Count != 1 {
		t.Fatalf("event stats = %+v", stats)
	}
	if ev, _ := e.db.Samples(ctx, f, false, 10); len(ev) != 1 || ev[0].Attrs["amount"] != "12" || ev[0].Env != "production" {
		t.Fatalf("events = %+v", ev)
	}
	seen, err := e.db.Seen(ctx, 7, at.Add(-time.Hour))
	if err != nil || len(seen.Envs) != 1 || len(seen.Versions) != 2 || seen.Last.IsZero() {
		t.Fatalf("seen = %+v, %v", seen, err)
	}
	// Another project sees none of it.
	if stats, _ := e.db.Stats(ctx, Filter{ProjectID: 10, Since: at.Add(-time.Hour), Kind: KindHTTP}); len(stats) != 0 {
		t.Fatalf("project 10 sees %+v", stats)
	}
}

// OTLP/JSON log records with an event name are business events; trace ids
// are hex in OTLP/JSON.
func TestJSONLogs(t *testing.T) {
	ctx := context.Background()
	e := setup(t, 10, true)
	at := e.now.UnixNano()
	body := fmt.Sprintf(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.version","value":{"stringValue":"v2.0.0"}}]},
		"scopeLogs":[{"logRecords":[
		 {"timeUnixNano":"%d","eventName":"user.signed_up","traceId":"0102030405060708090a0b0c0d0e0f10","body":{"stringValue":"welcome"},
		  "attributes":[{"key":"plan","value":{"stringValue":"pro"}},{"key":"seats","value":{"intValue":"3"}}]},
		 {"timeUnixNano":"%d","attributes":[{"key":"event.name","value":{"stringValue":"payment.failed"}}],"severityNumber":17},
		 {"timeUnixNano":"%d","body":{"stringValue":"just a log line"}}]}]}]}`, at, at, at)
	if res := e.post(t, "logs", "application/json", "good", []byte(body), false); res.StatusCode != 200 {
		t.Fatalf("export: %s", res.Status)
	}
	if err := e.c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	f := Filter{ProjectID: 7, Since: e.now.Add(-time.Hour), Kind: KindEvent}
	stats, _ := e.db.Stats(ctx, f)
	if len(stats) != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	f.Name = "user.signed_up"
	ev, err := e.db.Samples(ctx, f, false, 10)
	if err != nil || len(ev) != 1 || ev[0].Attrs["plan"] != "pro" || ev[0].Attrs["seats"] != "3" || ev[0].Detail != "welcome" ||
		ev[0].TraceID != "0102030405060708090a0b0c0d0e0f10" || ev[0].Version != "v2.0.0" {
		t.Fatalf("events = %+v, %v", ev, err)
	}
	f.Name = "payment.failed"
	if stats, _ := e.db.Stats(ctx, f); len(stats) != 1 || stats[0].Errors != 1 {
		t.Fatalf("payment.failed = %+v", stats)
	}
}

func TestReceiverRefuses(t *testing.T) {
	e := setup(t, 1, false) // nothing takes from the queue
	body := traces("v1.0.0", span(e.now, time.Millisecond, tracepb.Span_SPAN_KIND_SERVER, "GET /", kv("http.request.method", "GET")))
	for _, c := range []struct {
		signal, ct, token string
		body              []byte
		want              int
	}{
		{"traces", "application/x-protobuf", "", body, 401},
		{"traces", "application/x-protobuf", "bad", body, 401},
		{"traces", "text/plain", "good", body, 415},
		{"traces", "application/x-protobuf", "good", []byte("not protobuf \xff\xff"), 400},
		{"metrics", "application/x-protobuf", "good", nil, 200}, // accepted, not stored
		{"profiles", "application/x-protobuf", "good", body, 404},
		{"traces", "application/x-protobuf", "good", body, 200}, // fills the queue
		{"traces", "application/x-protobuf", "good", body, 503}, // queue full: the exporter retries later
	} {
		res := e.post(t, c.signal, c.ct, c.token, c.body, false)
		if res.StatusCode != c.want {
			t.Errorf("%s %s token %q: %s, want %d", c.signal, c.ct, c.token, res.Status, c.want)
		}
	}
	if e.c.Dropped() != 1 {
		t.Errorf("dropped = %d", e.c.Dropped())
	}
	res, _ := http.Post(e.srv.URL+"/otlp/v1/metrics", "application/json", strings.NewReader("{}"))
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Errorf("metrics without a token: %s %s", res.Status, b)
	}
}

// Rollups written in two flushes for the same minute add up; names beyond
// the limit are counted as (other); old data is removed.
func TestCollectorMergesAndPrunes(t *testing.T) {
	ctx := context.Background()
	e := setup(t, 10, false)
	now := e.now.Add(30 * time.Second)
	e.c.Now = func() time.Time { return now }
	rec := func(name string, ms int) Record {
		return Record{ProjectID: 1, Kind: KindHTTP, Name: name, At: e.now, Duration: time.Duration(ms) * time.Millisecond}
	}
	e.c.add([]Record{rec("GET /a", 10)})
	if err := e.c.flush(ctx); err != nil {
		t.Fatal(err)
	}
	e.c.add([]Record{rec("GET /a", 1000)})
	var many []Record
	for i := range maxNames + 5 {
		many = append(many, rec(fmt.Sprintf("GET /x/%d", i), 1))
	}
	e.c.add(many)
	if err := e.c.flush(ctx); err != nil {
		t.Fatal(err)
	}
	f := Filter{ProjectID: 1, Since: e.now.Add(-time.Hour), Kind: KindHTTP, Name: "GET /a"}
	stats, _ := e.db.Stats(ctx, f)
	if len(stats) != 1 || stats[0].Count != 2 || stats[0].MaxMS != 1000 || stats[0].Buckets[bucket(10)] != 1 || stats[0].Buckets[bucket(1000)] != 1 {
		t.Fatalf("merged = %+v", stats)
	}
	f.Name = OtherName
	if stats, _ := e.db.Stats(ctx, f); len(stats) != 1 || stats[0].Count != 6 { // GET /a took one of the names
		t.Fatalf("other = %+v", stats)
	}
	// Records from a clock far off are filed under now.
	e.c.add([]Record{{ProjectID: 1, Kind: KindHTTP, Name: "GET /future", At: now.Add(24 * time.Hour)}})
	e.c.flush(ctx)
	f.Name, f.Since = "GET /future", now.Add(-time.Minute)
	if stats, _ := e.db.Stats(ctx, f); len(stats) != 1 || stats[0].First.After(now) {
		t.Fatalf("future = %+v", stats)
	}

	now = now.Add(100 * 24 * time.Hour)
	e.c.pruned = time.Time{}
	if err := e.c.flush(ctx); err != nil {
		t.Fatal(err)
	}
	f.Name, f.Since = "", time.Time{}
	if stats, _ := e.db.Stats(ctx, f); len(stats) != 0 {
		t.Fatalf("not pruned: %+v", stats)
	}
	if s, _ := e.db.Samples(ctx, f, false, 10); len(s) != 0 {
		t.Fatalf("samples not pruned: %+v", s)
	}
}

// Exceptions, as span events and as log records, are kept as crashes,
// named by type and function, with message and stack trace as detail.
func TestCrashes(t *testing.T) {
	ctx := context.Background()
	e := setup(t, 10, true)
	at := e.now.UnixNano()
	logs := fmt.Sprintf(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.version","value":{"stringValue":"v2.0.0"}}]},
		"scopeLogs":[{"logRecords":[
		 {"timeUnixNano":"%d","severityNumber":17,"attributes":[{"key":"exception.type","value":{"stringValue":"TypeError"}},
		  {"key":"exception.message","value":{"stringValue":"x is undefined"}},{"key":"exception.stacktrace","value":{"stringValue":"at race.js:10"}},
		  {"key":"code.function.name","value":{"stringValue":"startRace"}}]}]}]}]}`, at)
	if res := e.post(t, "logs", "application/json", "good", []byte(logs), false); res.StatusCode != 200 {
		t.Fatalf("logs: %s", res.Status)
	}
	traces := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.version","value":{"stringValue":"v2.0.0"}}]},
		"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"work","kind":1,
		 "startTimeUnixNano":"%d","endTimeUnixNano":"%d","events":[{"timeUnixNano":"%d","name":"exception",
		  "attributes":[{"key":"exception.type","value":{"stringValue":"TypeError"}},{"key":"exception.message","value":{"stringValue":"y"}}]}]}]}]}]}`, at, at+1000, at)
	if res := e.post(t, "traces", "application/json", "good", []byte(traces), false); res.StatusCode != 200 {
		t.Fatalf("traces: %s", res.Status)
	}
	if err := e.c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	f := Filter{ProjectID: 7, Since: e.now.Add(-time.Hour), Kind: KindCrash}
	stats, _ := e.db.Stats(ctx, f)
	if len(stats) != 2 || stats[0].Count != 1 || stats[0].Errors != 1 {
		t.Fatalf("crashes = %+v", stats)
	}
	f.Name = "TypeError in startRace"
	cr, err := e.db.Samples(ctx, f, false, 10)
	if err != nil || len(cr) != 1 || cr[0].Detail != "x is undefined\nat race.js:10" || cr[0].Attrs["exception.stacktrace"] != "" {
		t.Fatalf("samples = %+v, %v", cr, err)
	}
	if ev, _ := e.db.Stats(ctx, Filter{ProjectID: 7, Since: e.now.Add(-time.Hour), Kind: KindEvent}); len(ev) != 0 {
		t.Errorf("exceptions counted as events: %+v", ev)
	}
	brief, err := e.db.Brief(ctx, 7, BriefOptions{Since: e.now.Add(-time.Hour)})
	if err != nil || !strings.Contains(brief, "### Crashes") || !strings.Contains(brief, "`TypeError in startRace`: 1") {
		t.Errorf("brief: %v\n%s", err, brief)
	}
}
