// Package instrument makes Shipwerk report its own telemetry over OTLP:
// HTTP requests it serves (Handler), database queries it makes
// (WrapDriver) and business events (Event). It is configured with the
// standard OpenTelemetry variables, the same ones Shipwerk's deployer gives
// apps, so a Shipwerk deployed by Shipwerk reports to it:
//
//	OTEL_EXPORTER_OTLP_ENDPOINT   base URL; /v1/traces and /v1/logs are added
//	OTEL_EXPORTER_OTLP_{TRACES,LOGS}_ENDPOINT   full URLs, per signal
//	OTEL_EXPORTER_OTLP_HEADERS    k=v,k=v (percent-encoded), e.g. the token
//	OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES
//	OTEL_{TRACES,LOGS}_EXPORTER=none, OTEL_SDK_DISABLED=true turn parts off
//
// Without an endpoint nothing is recorded and every call returns at once.
// Recording never waits: records go to a bounded buffer that one goroutine
// sends in batches (gzipped OTLP/protobuf over HTTP), and when the buffer
// is full they are dropped.
package instrument

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// Config is where and how to send; FromEnv reads it from the environment.
type Config struct {
	TracesURL, LogsURL string // empty: that signal is off
	Headers            map[string]string
	Resource           map[string]string
	// BatchEvery and BatchSize bound how long and how much is held before
	// sending (defaults 5s and 512); Buffer is the most held (default 4096).
	BatchEvery time.Duration
	BatchSize  int
	Buffer     int
	Client     *http.Client
}

// FromEnv reads the standard OpenTelemetry variables. version names the
// build when OTEL_RESOURCE_ATTRIBUTES has no service.version. ok is false
// when telemetry is off.
func FromEnv(version string) (cfg Config, ok bool, err error) {
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return cfg, false, nil
	}
	if p := os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL"); p != "" && p != "http/protobuf" {
		return cfg, false, fmt.Errorf("OTEL_EXPORTER_OTLP_PROTOCOL=%s: only http/protobuf is supported", p)
	}
	base := strings.TrimRight(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "/")
	signal := func(name, path string) string {
		if os.Getenv("OTEL_"+name+"_EXPORTER") == "none" {
			return ""
		}
		if u := os.Getenv("OTEL_EXPORTER_OTLP_" + name + "_ENDPOINT"); u != "" {
			return u
		}
		if base == "" {
			return ""
		}
		return base + path
	}
	cfg.TracesURL, cfg.LogsURL = signal("TRACES", "/v1/traces"), signal("LOGS", "/v1/logs")
	if cfg.TracesURL == "" && cfg.LogsURL == "" {
		return cfg, false, nil
	}
	cfg.Headers = parseList(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"))
	cfg.Resource = parseList(os.Getenv("OTEL_RESOURCE_ATTRIBUTES"))
	if cfg.Resource == nil {
		cfg.Resource = map[string]string{}
	}
	cfg.Resource["service.name"] = "shipwerk"
	if n := os.Getenv("OTEL_SERVICE_NAME"); n != "" {
		cfg.Resource["service.name"] = n
	}
	if cfg.Resource["service.version"] == "" {
		if version == "" {
			version = os.Getenv("APP_VERSION")
		}
		if version == "" {
			if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "(devel)" {
				version = bi.Main.Version
			}
		}
		if version != "" {
			cfg.Resource["service.version"] = version
		}
	}
	return cfg, true, nil
}

// parseList reads k=v,k=v with percent-encoded keys and values.
func parseList(s string) map[string]string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	m := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k, _ = url.PathUnescape(strings.TrimSpace(k))
		v, _ = url.PathUnescape(strings.TrimSpace(v))
		if k != "" {
			m[k] = v
		}
	}
	return m
}

// exporter holds records and sends them in batches.
type exporter struct {
	cfg      Config
	resource *resourcepb.Resource
	spans    chan *tracepb.Span
	logs     chan *logspb.LogRecord
	stop     chan struct{}
	done     chan struct{}
	dropped  atomic.Int64
	lastErr  atomic.Int64 // unix seconds of the last logged send error
	stopOnce sync.Once
}

var current atomic.Pointer[exporter]

// Enabled tells whether anything is recorded.
func Enabled() bool { return current.Load() != nil }

// Start begins sending with cfg and returns a function that sends what is
// held and stops. Only one configuration is active at a time.
func Start(cfg Config) (shutdown func(context.Context) error) {
	if cfg.BatchEvery == 0 {
		cfg.BatchEvery = 5 * time.Second
	}
	if cfg.BatchSize == 0 {
		cfg.BatchSize = 512
	}
	if cfg.Buffer == 0 {
		cfg.Buffer = 4096
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 10 * time.Second}
	}
	e := &exporter{cfg: cfg, resource: &resourcepb.Resource{Attributes: kvs(cfg.Resource)},
		spans: make(chan *tracepb.Span, cfg.Buffer), logs: make(chan *logspb.LogRecord, cfg.Buffer),
		stop: make(chan struct{}), done: make(chan struct{})}
	go e.run()
	current.Store(e)
	return func(ctx context.Context) error {
		current.CompareAndSwap(e, nil)
		e.stopOnce.Do(func() { close(e.stop) })
		select {
		case <-e.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Dropped counts records dropped because the buffer was full.
func Dropped() int64 {
	if e := current.Load(); e != nil {
		return e.dropped.Load()
	}
	return 0
}

func (e *exporter) run() {
	defer close(e.done)
	tick := time.NewTicker(e.cfg.BatchEvery)
	defer tick.Stop()
	var spans []*tracepb.Span
	var logs []*logspb.LogRecord
	send := func() {
		if len(spans) > 0 {
			e.send(e.cfg.TracesURL, &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: e.resource,
				ScopeSpans: []*tracepb.ScopeSpans{{Scope: scope, Spans: spans}}}}})
			spans = nil
		}
		if len(logs) > 0 {
			e.send(e.cfg.LogsURL, &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: e.resource,
				ScopeLogs: []*logspb.ScopeLogs{{Scope: scope, LogRecords: logs}}}}})
			logs = nil
		}
	}
	for {
		select {
		case s := <-e.spans:
			if spans = append(spans, s); len(spans) >= e.cfg.BatchSize {
				send()
			}
		case l := <-e.logs:
			if logs = append(logs, l); len(logs) >= e.cfg.BatchSize {
				send()
			}
		case <-tick.C:
			send()
		case <-e.stop:
			for {
				select {
				case s := <-e.spans:
					spans = append(spans, s)
				case l := <-e.logs:
					logs = append(logs, l)
				default:
					send()
					return
				}
			}
		}
	}
}

var scope = &commonpb.InstrumentationScope{Name: "github.com/wigy/shipwerk/internal/instrument"}

func (e *exporter) send(target string, m proto.Message) {
	if target == "" {
		return
	}
	err := e.post(target, m)
	if err == nil {
		return
	}
	// One line a minute at most: a missing collector shouldn't flood the log.
	now := time.Now().Unix()
	if last := e.lastErr.Load(); now-last >= 60 && e.lastErr.CompareAndSwap(last, now) {
		log.Printf("telemetry: sending to %s: %v (data dropped)", target, err)
	}
}

func (e *exporter) post(target string, m proto.Message) error {
	raw, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	gz.Write(raw)
	gz.Close()
	req, err := http.NewRequest(http.MethodPost, target, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "gzip")
	for k, v := range e.cfg.Headers {
		req.Header.Set(k, v)
	}
	res, err := e.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		return errors.New(res.Status)
	}
	return nil
}

func (e *exporter) addSpan(s *tracepb.Span) {
	select {
	case e.spans <- s:
	default:
		e.dropped.Add(1)
	}
}

func (e *exporter) addLog(l *logspb.LogRecord) {
	select {
	case e.logs <- l:
	default:
		e.dropped.Add(1)
	}
}

// KV is an attribute.
type KV struct {
	Key   string
	Value any // string, bool, int, int64, float64; others are formatted
}

func kvs(m map[string]string) []*commonpb.KeyValue {
	out := make([]*commonpb.KeyValue, 0, len(m))
	for k, v := range m {
		out = append(out, &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}})
	}
	return out
}

func attributes(attrs []KV) []*commonpb.KeyValue {
	out := make([]*commonpb.KeyValue, 0, len(attrs))
	for _, a := range attrs {
		var v *commonpb.AnyValue
		switch x := a.Value.(type) {
		case string:
			v = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
		case bool:
			v = &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
		case int:
			v = &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
		case int64:
			v = &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
		case float64:
			v = &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
		default:
			v = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprint(x)}}
		}
		out = append(out, &commonpb.KeyValue{Key: a.Key, Value: v})
	}
	return out
}

// spanKey carries the current span in a context.
type spanKey struct{}

// suppressKey marks a context whose work isn't recorded.
type suppressKey struct{}

// Suppress returns a context in which nothing is recorded: e.g. receiving
// telemetry, which would otherwise report on itself.
func Suppress(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressKey{}, true)
}

func suppressed(ctx context.Context) bool { return ctx != nil && ctx.Value(suppressKey{}) != nil }

// Span is a started span; nil when nothing is recorded (its methods then
// do nothing).
type Span struct {
	e     *exporter
	sp    *tracepb.Span
	start time.Time
}

// StartSpan starts a span as a child of ctx's span, if any.
func StartSpan(ctx context.Context, name string, kind tracepb.Span_SpanKind, attrs ...KV) (context.Context, *Span) {
	e := current.Load()
	if e == nil || suppressed(ctx) {
		return ctx, nil
	}
	now := time.Now()
	sp := &tracepb.Span{Name: name, Kind: kind, SpanId: randomID(8), StartTimeUnixNano: uint64(now.UnixNano()),
		Attributes: attributes(attrs)}
	if parent, ok := ctx.Value(spanKey{}).(*Span); ok && parent != nil {
		sp.TraceId, sp.ParentSpanId = parent.sp.TraceId, parent.sp.SpanId
	} else {
		sp.TraceId = randomID(16)
	}
	s := &Span{e: e, sp: sp, start: now}
	return context.WithValue(ctx, spanKey{}, s), s
}

// End ends the span with more attributes; failed marks it as an error.
func (s *Span) End(failed bool, attrs ...KV) {
	if s == nil {
		return
	}
	s.sp.EndTimeUnixNano = uint64(time.Now().UnixNano())
	s.sp.Attributes = append(s.sp.Attributes, attributes(attrs)...)
	if failed {
		s.sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	}
	s.e.addSpan(s.sp)
}

// Event records a business event (an OTLP log record with an event name),
// in the trace of ctx's span if any.
func Event(ctx context.Context, name string, attrs ...KV) { event(ctx, false, name, attrs) }

// FailEvent records a business event that is a failure (severity ERROR),
// e.g. a job that failed.
func FailEvent(ctx context.Context, name string, attrs ...KV) { event(ctx, true, name, attrs) }

func event(ctx context.Context, failed bool, name string, attrs []KV) {
	e := current.Load()
	if e == nil || suppressed(ctx) {
		return
	}
	now := uint64(time.Now().UnixNano())
	l := &logspb.LogRecord{EventName: name, TimeUnixNano: now, ObservedTimeUnixNano: now, Attributes: attributes(attrs),
		SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, SeverityText: "INFO"}
	if failed {
		l.SeverityNumber, l.SeverityText = logspb.SeverityNumber_SEVERITY_NUMBER_ERROR, "ERROR"
	}
	if ctx != nil {
		if s, ok := ctx.Value(spanKey{}).(*Span); ok && s != nil {
			l.TraceId, l.SpanId = s.sp.TraceId, s.sp.SpanId
		}
	}
	e.addLog(l)
}

func randomID(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}
