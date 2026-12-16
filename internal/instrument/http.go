package instrument

import (
	"net/http"
	"strings"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// Handler records a server span for each request next serves, named by
// the ServeMux pattern that matched (e.g. "GET /projects/{id}"). Static
// files, the health check and pages' polling for changes aren't recorded. The pattern is read from
// the request next received, so next must pass the request it gets on to
// the ServeMux (a copy made with WithContext would hide it).
func Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !Enabled() || strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/healthz" || r.URL.Path == "/changes" {
			next.ServeHTTP(w, r)
			return
		}
		ctx, span := StartSpan(r.Context(), r.Method, tracepb.Span_SPAN_KIND_SERVER,
			KV{"http.request.method", r.Method}, KV{"url.path", r.URL.Path})
		if span == nil {
			next.ServeHTTP(w, r)
			return
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		r = r.WithContext(ctx)
		defer func() {
			if p := recover(); p != nil {
				span.End(true, KV{"http.route", r.Pattern}, KV{"http.response.status_code", 500})
				panic(p)
			}
			if r.Pattern != "" {
				span.sp.Name = r.Pattern
			}
			span.End(sw.status >= 500, KV{"http.route", r.Pattern}, KV{"http.response.status_code", sw.status})
		}()
		next.ServeHTTP(sw, r)
	})
}

// statusWriter remembers the response's status.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
