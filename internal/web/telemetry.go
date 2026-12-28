package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
)

// telemetryWindows are the periods the telemetry pages offer.
var telemetryWindows = []struct {
	Key   string
	Label string
	Dur   time.Duration
}{
	{"1h", "last hour", time.Hour},
	{"24h", "last 24 hours", 24 * time.Hour},
	{"7d", "last 7 days", 7 * 24 * time.Hour},
	{"30d", "last 30 days", 30 * 24 * time.Hour},
}

// telemetryQuery is the telemetry pages' filter, from the query string.
type telemetryQuery struct {
	Window  string
	Env     string
	Version string
	Compare string // a version to compare Version (or all) with
	since   time.Time
}

func readTelemetryQuery(r *http.Request) telemetryQuery {
	q := telemetryQuery{Window: "24h", Env: r.FormValue("env"), Version: r.FormValue("version"), Compare: r.FormValue("compare")}
	dur := 24 * time.Hour
	for _, w := range telemetryWindows {
		if w.Key == r.FormValue("window") {
			q.Window, dur = w.Key, w.Dur
		}
	}
	q.since = time.Now().Add(-dur)
	return q
}

// Values is the filter as query parameters, for links.
func (q telemetryQuery) Values() template.URL {
	v := url.Values{"window": {q.Window}}
	for k, s := range map[string]string{"env": q.Env, "version": q.Version, "compare": q.Compare} {
		if s != "" {
			v.Set(k, s)
		}
	}
	return template.URL(v.Encode())
}

// statRow is a name's numbers with the compared version's, if any.
type statRow struct {
	telemetry.Stat
	Base *telemetry.Stat
}

// Change is how much the 95th percentile moved from the compared
// version's, -1… (0: none).
func (r statRow) Change() float64 {
	if r.Base == nil || r.Base.P95MS() == 0 {
		return 0
	}
	return r.P95MS()/r.Base.P95MS() - 1
}

// Slower tells a change worth pointing out: at least 20% and 5 ms slower.
func (r statRow) Slower() bool {
	return r.Change() >= 0.2 && r.P95MS()-r.Base.P95MS() >= 5
}

// Faster is the same the other way.
func (r statRow) Faster() bool {
	return r.Base != nil && r.Change() <= -0.2 && r.Base.P95MS()-r.P95MS() >= 5
}

// TelemetrySource finds a telemetry token's project and what it keeps,
// for telemetry.Receiver.
func TelemetrySource(st *store.Store) func(ctx context.Context, token string) (telemetry.Source, error) {
	return func(ctx context.Context, token string) (telemetry.Source, error) {
		id, k, err := st.TelemetryProject(ctx, token)
		if errors.Is(err, store.ErrNotFound) {
			return telemetry.Source{}, telemetry.ErrUnknownToken
		}
		return telemetry.Source{ProjectID: id, Keep: keepMap(k)}, err
	}
}

func keepMap(k store.TelemetryKinds) map[string]bool {
	return map[string]bool{telemetry.KindHTTP: k.HTTP, telemetry.KindDB: k.DB, telemetry.KindEvent: k.Events, telemetry.KindCrash: k.Crashes}
}

func telemetryURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/telemetry"
}

func (s *Server) telemetryPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := readTelemetryQuery(r)
	data := map[string]any{"Project": p, "Query": q, "Windows": telemetryWindows, "Enabled": s.opts.Telemetry != nil,
		"Kinds": telemetry.Kinds}
	if err := s.telemetrySetup(r, p, data); err != nil {
		s.fail(w, err)
		return
	}
	status, err := s.telemetryStatus(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	data["Status"], data["CanSetUp"] = status, s.opts.Work != nil
	if db := s.opts.Telemetry; db != nil {
		seen, err := db.Seen(ctx, p.ID, q.since.Add(-30*24*time.Hour))
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Seen"] = seen
		sections := map[string][]statRow{}
		for _, kind := range telemetry.Kinds {
			f := telemetry.Filter{ProjectID: p.ID, Since: q.since, Env: q.Env, Version: q.Version, Kind: kind}
			stats, err := db.Stats(ctx, f)
			if err != nil {
				s.fail(w, err)
				return
			}
			var base map[string]telemetry.Stat
			if q.Compare != "" && q.Compare != q.Version {
				f.Version = q.Compare
				bs, err := db.Stats(ctx, f)
				if err != nil {
					s.fail(w, err)
					return
				}
				base = map[string]telemetry.Stat{}
				for _, b := range bs {
					base[b.Name] = b
				}
			}
			rows := make([]statRow, 0, min(len(stats), 50))
			for _, st := range stats[:min(len(stats), 50)] {
				row := statRow{Stat: st}
				if b, ok := base[st.Name]; ok {
					row.Base = &b
				}
				rows = append(rows, row)
			}
			sections[kind] = rows
		}
		events, err := db.Samples(ctx, telemetry.Filter{ProjectID: p.ID, Since: q.since, Env: q.Env, Version: q.Version,
			Kind: telemetry.KindEvent}, false, 30)
		if err != nil {
			s.fail(w, err)
			return
		}
		crashes, err := db.Samples(ctx, telemetry.Filter{ProjectID: p.ID, Since: q.since, Env: q.Env, Version: q.Version,
			Kind: telemetry.KindCrash}, false, 30)
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Sections"], data["Events"], data["Crashes"] = sections, events, crashes
	}
	s.render(w, "telemetry", data)
}

// telemetrySetup adds what the setup card shows: the token and the
// variables deployments give the app.
func (s *Server) telemetrySetup(r *http.Request, p store.Project, data map[string]any) error {
	tok, err := s.store.TelemetryToken(r.Context(), p.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	base, local := "", ""
	if d := s.opts.Deployer; d != nil {
		base, local = d.TelemetryURL, d.LocalTelemetryURL
	}
	shown := base
	if shown == "" {
		shown = local
	}
	token := tok.Token
	if token == "" {
		token = "<token>"
	}
	example := shown
	if example == "" {
		example = "<Shipwerk's URL>"
	}
	kinds, err := s.store.TelemetryKinds(r.Context(), p.ID)
	if err != nil {
		return err
	}
	data["Collect"], data["Keep"] = kinds, keepMap(kinds)
	data["Token"], data["TelemetryURL"], data["LocalTelemetryURL"] = tok, base, local
	vars := deploy.TelemetryEnv(example, token, "<repository>", "production", "<version>")
	if !kinds.Logs() {
		vars = append(vars, "OTEL_LOGS_EXPORTER=none")
	}
	data["EnvVars"] = vars
	return nil
}

// telemetryNamePage shows one route, query or event: its numbers per
// version and its samples.
func (s *Server) telemetryNamePage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	kind, name := r.PathValue("kind"), r.FormValue("name")
	if !slices.Contains(telemetry.Kinds, kind) || name == "" || s.opts.Telemetry == nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	q := readTelemetryQuery(r)
	f := telemetry.Filter{ProjectID: p.ID, Since: q.since, Env: q.Env, Kind: kind, Name: name}
	versions, err := s.opts.Telemetry.VersionStats(ctx, f)
	if err != nil {
		s.fail(w, err)
		return
	}
	f.Version = q.Version
	slowest, err := s.opts.Telemetry.Samples(ctx, f, telemetry.Timed(kind), 20)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "telemetry_name", map[string]any{"Project": p, "Query": q, "Windows": telemetryWindows, "Kind": kind,
		"Name": name, "Versions": versions, "Samples": slowest})
}

// saveTelemetryKinds chooses what the project keeps (autosaved form:
// http, db and event checkboxes).
func (s *Server) saveTelemetryKinds(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	k := store.TelemetryKinds{HTTP: r.PostForm.Has(telemetry.KindHTTP), DB: r.PostForm.Has(telemetry.KindDB),
		Events: r.PostForm.Has(telemetry.KindEvent), Crashes: r.PostForm.Has(telemetry.KindCrash)}
	if err := s.store.SetTelemetryKinds(r.Context(), p.ID, k, s.who(r.Context()).ID); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("Saved"))
}

// replaceTelemetryToken makes the project a new token (or its first).
func (s *Server) replaceTelemetryToken(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	if _, err := s.store.ReplaceTelemetryToken(r.Context(), p.ID, s.who(r.Context()).ID); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, telemetryURL(p.ID)+"#setup", http.StatusSeeOther)
}

// formatMS shows a duration in milliseconds the way people read it.
func formatMS(ms float64) string {
	switch {
	case ms == 0:
		return "0"
	case ms < 10:
		return fmt.Sprintf("%.1f ms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.0f ms", ms)
	case ms < 60000:
		return fmt.Sprintf("%.2f s", ms/1000)
	}
	return fmt.Sprintf("%.1f min", ms/60000)
}

// formatPct shows a share (0–1) or a change (-1…) as a percentage.
func formatPct(f float64) string {
	switch {
	case f == 0:
		return "0%"
	case f > -0.001 && f < 0.001:
		return "<0.1%"
	case f > -0.1 && f < 0.1:
		return fmt.Sprintf("%.1f%%", f*100)
	}
	return fmt.Sprintf("%.0f%%", f*100)
}
