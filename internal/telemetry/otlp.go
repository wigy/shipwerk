package telemetry

import (
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// Kinds of records.
const (
	KindHTTP  = "http"  // an HTTP request the app served
	KindDB    = "db"    // a database query the app made
	KindEvent = "event" // a business event: a log record or span event with a name
)

// Kinds lists the kinds in the order pages show them.
var Kinds = []string{KindHTTP, KindDB, KindEvent}

// maxDetailLen bounds a sample's detail (e.g. the full SQL statement).
const maxDetailLen = 4000

// Record is one thing the app reported, reduced to what Shipwerk keeps.
type Record struct {
	ProjectID int64
	Env       string // deployment.environment.name
	Version   string // service.version
	Kind      string
	Name      string // route, query fingerprint or event name
	At        time.Time
	Duration  time.Duration // zero for events
	Error     bool
	Detail    string            // e.g. the full statement, or "500 /users/42"
	Attrs     map[string]string // the record's own attributes, for samples and events
	TraceID   string
}

// resourceInfo is what a resource says about where the data comes from.
type resourceInfo struct{ env, version string }

func resourceOf(r *resourcepb.Resource) resourceInfo {
	a := attrs(r.GetAttributes())
	env := a["deployment.environment.name"]
	if env == "" {
		env = a["deployment.environment"]
	}
	return resourceInfo{env: env, version: a["service.version"]}
}

// FromTraces turns spans into records: HTTP server spans, database client
// spans and span events (other than exceptions) are kept; other spans are
// not.
func FromTraces(projectID int64, d *tracepb.TracesData) []Record {
	var out []Record
	for _, rs := range d.GetResourceSpans() {
		res := resourceOf(rs.GetResource())
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				out = append(out, fromSpan(projectID, res, sp)...)
			}
		}
	}
	return out
}

func fromSpan(projectID int64, res resourceInfo, sp *tracepb.Span) []Record {
	var out []Record
	a := attrs(sp.GetAttributes())
	trace := hex.EncodeToString(sp.GetTraceId())
	base := Record{ProjectID: projectID, Env: res.env, Version: res.version, At: unixNano(sp.GetStartTimeUnixNano()),
		TraceID: trace, Attrs: a}
	if end, start := sp.GetEndTimeUnixNano(), sp.GetStartTimeUnixNano(); end > start {
		base.Duration = time.Duration(end - start)
	}
	failed := sp.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR
	switch {
	case first(a, "db.system.name", "db.system") != "":
		r := base
		r.Kind = KindDB
		stmt := first(a, "db.query.text", "db.statement")
		switch {
		case stmt != "":
			r.Name = Fingerprint(stmt)
		case a["db.query.summary"] != "":
			r.Name = a["db.query.summary"]
		default:
			r.Name = sp.GetName()
		}
		r.Detail = truncate(stmt, maxDetailLen)
		r.Error = failed
		r.Attrs = nil // the statement is the detail; values may be personal
		out = append(out, r)
	case sp.GetKind() == tracepb.Span_SPAN_KIND_SERVER && first(a, "http.request.method", "http.method") != "":
		r := base
		r.Kind = KindHTTP
		method := first(a, "http.request.method", "http.method")
		route := a["http.route"]
		switch {
		case strings.HasPrefix(route, method+" "): // Go 1.22 patterns carry the method
			r.Name = route
		case route != "":
			r.Name = method + " " + route
		case strings.HasPrefix(sp.GetName(), method+" "):
			r.Name = sp.GetName()
		default:
			r.Name = method // no route: one row per method rather than one per URL
		}
		status, _ := strconv.Atoi(first(a, "http.response.status_code", "http.status_code"))
		r.Error = failed || status >= 500
		r.Detail = strings.TrimSpace(strconv.Itoa(status) + " " + first(a, "url.path", "http.target"))
		if status == 0 {
			r.Detail = first(a, "url.path", "http.target")
		}
		r.Attrs = nil
		out = append(out, r)
	}
	for _, ev := range sp.GetEvents() {
		if ev.GetName() == "" || ev.GetName() == "exception" {
			continue
		}
		r := Record{ProjectID: projectID, Env: res.env, Version: res.version, Kind: KindEvent, Name: truncate(ev.GetName(), maxNameLen),
			At: unixNano(ev.GetTimeUnixNano()), Attrs: attrs(ev.GetAttributes()), TraceID: trace}
		out = append(out, r)
	}
	for i := range out {
		out[i].Name = truncate(out[i].Name, maxNameLen)
	}
	return out
}

// FromLogs turns log records that name an event (the event name field, or
// an event.name attribute) into event records; other log records are not
// kept.
func FromLogs(projectID int64, d *logspb.LogsData) []Record {
	var out []Record
	for _, rl := range d.GetResourceLogs() {
		res := resourceOf(rl.GetResource())
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				a := attrs(lr.GetAttributes())
				name := lr.GetEventName()
				if name == "" {
					name = a["event.name"]
				}
				if name == "" {
					continue
				}
				delete(a, "event.name")
				at := lr.GetTimeUnixNano()
				if at == 0 {
					at = lr.GetObservedTimeUnixNano()
				}
				out = append(out, Record{ProjectID: projectID, Env: res.env, Version: res.version, Kind: KindEvent,
					Name: truncate(name, maxNameLen), At: unixNano(at), Attrs: a, Detail: truncate(value(lr.GetBody()), maxDetailLen),
					Error: lr.GetSeverityNumber() >= logspb.SeverityNumber_SEVERITY_NUMBER_ERROR, TraceID: hex.EncodeToString(lr.GetTraceId())})
			}
		}
	}
	return out
}

func unixNano(n uint64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, int64(n)).UTC()
}

func first(a map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := a[k]; v != "" {
			return v
		}
	}
	return ""
}

// attrs flattens attributes into strings.
func attrs(kvs []*commonpb.KeyValue) map[string]string {
	if len(kvs) == 0 {
		return nil
	}
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		m[kv.GetKey()] = truncate(value(kv.GetValue()), 1000)
	}
	return m
}

func value(v *commonpb.AnyValue) string {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue)
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10)
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'g', -1, 64)
	case *commonpb.AnyValue_BytesValue:
		return hex.EncodeToString(x.BytesValue)
	case *commonpb.AnyValue_ArrayValue, *commonpb.AnyValue_KvlistValue:
		b, _ := json.Marshal(plain(v))
		return string(b)
	}
	return ""
}

// plain turns a nested value into plain Go values for JSON.
func plain(v *commonpb.AnyValue) any {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_ArrayValue:
		var out []any
		for _, e := range x.ArrayValue.GetValues() {
			out = append(out, plain(e))
		}
		return out
	case *commonpb.AnyValue_KvlistValue:
		out := map[string]any{}
		for _, kv := range x.KvlistValue.GetValues() {
			out[kv.GetKey()] = plain(kv.GetValue())
		}
		return out
	}
	return value(v)
}
