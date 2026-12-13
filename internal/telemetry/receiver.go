package telemetry

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// maxRequestBytes bounds an export request after decompression.
const maxRequestBytes = 16 << 20

// ErrUnknownToken is what Receiver.Project returns for a token it doesn't
// know.
var ErrUnknownToken = errors.New("unknown token")

// Source is the project a token belongs to and the kinds of records it
// keeps (nil: all).
type Source struct {
	ProjectID int64
	Keep      map[string]bool
}

func (s Source) keeps(kind string) bool { return s.Keep == nil || s.Keep[kind] }

// Receiver serves OTLP over HTTP (protobuf or JSON, optionally gzipped) at
// <prefix>/v1/traces, /v1/logs and /v1/metrics. Requests carry the
// project's token as "Authorization: Bearer <token>". Records of kinds the
// project doesn't keep are dropped. Metrics are accepted but not stored,
// with a warning in the response.
type Receiver struct {
	Collector *Collector
	// Project finds the project a token belongs to (ErrUnknownToken).
	Project func(ctx context.Context, token string) (Source, error)
}

func (rc *Receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	signal := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	if r.Method != http.MethodPost || !strings.HasSuffix(strings.TrimSuffix(r.URL.Path, signal), "/v1/") ||
		(signal != "traces" && signal != "logs" && signal != "metrics") {
		http.NotFound(w, r)
		return
	}
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/x-protobuf" && mt != "application/json" {
		http.Error(w, "Content-Type must be application/x-protobuf or application/json", http.StatusUnsupportedMediaType)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		otlpError(w, mt, http.StatusUnauthorized, "send the project's telemetry token as Authorization: Bearer <token>")
		return
	}
	src, err := rc.Project(r.Context(), strings.TrimSpace(token))
	if errors.Is(err, ErrUnknownToken) {
		otlpError(w, mt, http.StatusUnauthorized, "unknown telemetry token")
		return
	}
	if err != nil {
		log.Printf("telemetry: %v", err)
		otlpError(w, mt, http.StatusServiceUnavailable, "try again later")
		return
	}
	if !src.keeps(KindHTTP) && !src.keeps(KindDB) && !src.keeps(KindEvent) {
		respond(w, mt, "this project keeps no telemetry")
		return
	}
	project := src.ProjectID
	body, err := readBody(r)
	if err != nil {
		otlpError(w, mt, http.StatusBadRequest, err.Error())
		return
	}
	var recs []Record
	switch signal {
	case "traces":
		var d tracepb.TracesData // the same message as ExportTraceServiceRequest
		if err := decode(body, mt, &d); err != nil {
			otlpError(w, mt, http.StatusBadRequest, "not an OTLP trace export: "+err.Error())
			return
		}
		recs = FromTraces(project, &d)
	case "logs":
		var d logspb.LogsData // the same message as ExportLogsServiceRequest
		if err := decode(body, mt, &d); err != nil {
			otlpError(w, mt, http.StatusBadRequest, "not an OTLP log export: "+err.Error())
			return
		}
		recs = FromLogs(project, &d)
	case "metrics":
		respond(w, mt, "Shipwerk doesn't store metrics; it keeps traces and logs (set OTEL_METRICS_EXPORTER=none)")
		return
	}
	kept := recs[:0]
	for _, rec := range recs {
		if src.keeps(rec.Kind) {
			kept = append(kept, rec)
		}
	}
	if !rc.Collector.Submit(kept) {
		w.Header().Set("Retry-After", "10")
		otlpError(w, mt, http.StatusServiceUnavailable, "Shipwerk is busy; try again later")
		return
	}
	respond(w, mt, "")
}

func readBody(r *http.Request) ([]byte, error) {
	var in io.Reader = r.Body
	switch r.Header.Get("Content-Encoding") {
	case "", "identity":
	case "gzip":
		gz, err := gzip.NewReader(io.LimitReader(r.Body, maxRequestBytes))
		if err != nil {
			return nil, errors.New("bad gzip body")
		}
		defer gz.Close()
		in = gz
	default:
		return nil, errors.New("unsupported Content-Encoding")
	}
	b, err := io.ReadAll(io.LimitReader(in, maxRequestBytes+1))
	if err != nil {
		return nil, errors.New("reading the body: " + err.Error())
	}
	if len(b) > maxRequestBytes {
		return nil, errors.New("request too large")
	}
	return b, nil
}

func decode(body []byte, mt string, m proto.Message) error {
	if mt == "application/x-protobuf" {
		return proto.Unmarshal(body, m)
	}
	body, err := hexIDs(body)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, m)
}

// hexIDs converts trace and span ids from OTLP/JSON's hex to the base64
// that protojson expects for bytes.
func hexIDs(body []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				switch k {
				case "traceId", "spanId", "parentSpanId", "trace_id", "span_id", "parent_span_id":
					if s, ok := e.(string); ok {
						if b, err := hex.DecodeString(s); err == nil {
							x[k] = base64.StdEncoding.EncodeToString(b)
						}
					}
				default:
					walk(e)
				}
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return json.Marshal(v)
}

// respond answers a successful export. A warning goes in partial_success
// with nothing rejected. Every export response has partial_success as
// field 1 with error_message as field 2.
func respond(w http.ResponseWriter, mt, warning string) {
	w.Header().Set("Content-Type", mt)
	if mt == "application/json" {
		if warning == "" {
			io.WriteString(w, "{}")
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"partialSuccess": map[string]any{"errorMessage": warning}})
		return
	}
	if warning == "" {
		return
	}
	inner := protowire.AppendTag(nil, 2, protowire.BytesType)
	inner = protowire.AppendString(inner, warning)
	b := protowire.AppendTag(nil, 1, protowire.BytesType)
	w.Write(protowire.AppendBytes(b, inner))
}

// otlpError answers with a google.rpc.Status, as OTLP/HTTP asks: message
// is field 2.
func otlpError(w http.ResponseWriter, mt string, code int, msg string) {
	w.Header().Set("Content-Type", mt)
	w.WriteHeader(code)
	if mt == "application/json" {
		json.NewEncoder(w).Encode(map[string]any{"message": msg})
		return
	}
	b := protowire.AppendTag(nil, 2, protowire.BytesType)
	w.Write(protowire.AppendString(b, msg))
}
