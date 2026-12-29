package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/cron"
	"github.com/wigy/shipwerk/internal/store"
)

// Cron jobs: what Shipwerk does for a project on a schedule. The automatic
// audit has a card of its own; a project without the job has it off.

// auditTime is when a new audit runs, unless the person says otherwise.
const auditTime = "02:00"

type cronRow struct {
	store.CronJob
	HasToken bool
	Running  bool
	Runs     []store.CronRun
	Error    string // of the form, shown open
}

func cronURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/cron"
}

func (s *Server) cronPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	s.renderCron(w, r, p, nil, "", http.StatusOK)
}

// renderCron shows the page; draft, if set, is a refused form with the
// reason in msg. Without a draft msg is about the page.
func (s *Server) renderCron(w http.ResponseWriter, r *http.Request, p store.Project, draft *store.CronJob, msg string, code int) {
	ctx := r.Context()
	jobs, err := s.store.CronJobs(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	agent, err := s.store.Agent(ctx, store.ServiceAgent)
	if err != nil {
		s.fail(w, err)
		return
	}
	rs, err := s.store.ProjectReleaseSettings(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	audit := cronRow{CronJob: store.CronJob{Kind: store.CronAudit, TZ: rs.TZ}}
	fresh := cronRow{CronJob: store.CronJob{Kind: store.CronHTTP, Method: "POST", Enabled: true, Schedule: "0 4 * * *", TZ: rs.TZ}}
	at := auditTime
	var rows []cronRow
	for _, j := range jobs {
		row := cronRow{CronJob: j, HasToken: j.Token != ""}
		if row.Runs, err = s.store.CronRuns(ctx, j.ID, 10); err != nil {
			s.fail(w, err)
			return
		}
		row.Running = len(row.Runs) > 0 && row.Runs[0].Status == store.CronRunning
		if draft != nil && draft.ID == j.ID {
			row.CronJob, row.Error = *draft, msg // HasToken stays what is stored
		}
		if j.Kind == store.CronAudit {
			audit, at = row, clockOf(row.Schedule)
			continue
		}
		rows = append(rows, row)
	}
	if draft != nil && draft.ID == 0 && draft.Kind != store.CronAudit {
		fresh.CronJob, fresh.Error = *draft, msg
	}
	pageMsg := ""
	if draft == nil || draft.Kind == store.CronAudit {
		pageMsg = msg
	}
	s.renderStatus(w, code, "cron", map[string]any{"Project": p, "Enabled": s.opts.Cron != nil, "Audit": audit, "AuditAt": at,
		"Jobs": rows, "New": fresh, "Languages": cron.Languages, "Language": cron.LanguageName(audit.Language), "Agent": agent, "Message": pageMsg,
		"Methods": []string{"POST", "GET", "PUT", "DELETE"}})
}

// cronRunPage shows one run with the agent's report or the app's reply. It
// has a page of its own so that later runs don't disturb someone reading.
func (s *Server) cronRunPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	run, err := s.store.CronRun(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	job, err := s.store.CronJob(r.Context(), p.ID, run.JobID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "cron_run", map[string]any{"Project": p, "Job": job, "Run": run})
}

// minute shows a stored time to the minute, e.g. "2026-12-29 16:27 UTC".
func minute(iso string) string {
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return iso
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// clockOf is a daily schedule's time as HH:MM.
func clockOf(schedule string) string {
	var m, h int
	if n, _ := fmt.Sscanf(schedule, "%d %d", &m, &h); n != 2 {
		return auditTime
	}
	return fmt.Sprintf("%02d:%02d", h, m)
}

// cronEnabled answers 503 when the server runs no cron jobs.
func (s *Server) cronEnabled(w http.ResponseWriter) bool {
	if s.opts.Cron == nil {
		http.Error(w, "cron jobs are not enabled on this server", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// loadCronJob finds the {job} of the path.
func (s *Server) loadCronJob(w http.ResponseWriter, r *http.Request, projectID int64) (store.CronJob, bool) {
	id, err := strconv.ParseInt(r.PathValue("job"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.CronJob{}, false
	}
	j, err := s.store.CronJob(r.Context(), projectID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return j, false
	}
	if err != nil {
		s.fail(w, err)
		return j, false
	}
	return j, true
}

// saveCronJob makes a job or changes one (form: kind (new ones), name,
// schedule, tz, enabled, token, no_token, and method, url and body for an
// API call, or task and report_url for the agent).
func (s *Server) saveCronJob(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.cronEnabled(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	j := store.CronJob{ProjectID: p.ID, Kind: r.PostFormValue("kind")}
	if r.PathValue("job") != "" {
		old, ok := s.loadCronJob(w, r, p.ID)
		if !ok {
			return
		}
		j.ID, j.Kind = old.ID, old.Kind
	}
	if j.Kind == store.CronAudit {
		http.NotFound(w, r) // it has its own form
		return
	}
	text := func(k string) string { return strings.ReplaceAll(r.PostFormValue(k), "\r\n", "\n") }
	j.Name, j.Schedule, j.TZ, j.Enabled = text("name"), text("schedule"), text("tz"), r.PostFormValue("enabled") != ""
	j.Token = store.CronToken(r.PostFormValue("token"))
	if j.Kind == store.CronHTTP {
		j.Method, j.URL, j.Body = text("method"), text("url"), text("body")
	} else {
		j.Task, j.URL = text("task"), text("report_url")
	}
	_, err := s.opts.Cron.Save(r.Context(), j, r.PostFormValue("no_token") == "", s.who(r.Context()).ID)
	s.afterCron(w, r, p, &j, err)
}

// saveAudit turns the automatic audit on or off (form: enabled, language,
// at, tz).
func (s *Server) saveAudit(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.cronEnabled(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	jobs, err := s.store.CronJobs(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	j := store.CronJob{ProjectID: p.ID, Kind: store.CronAudit, Name: "Audit", TZ: r.PostFormValue("tz"),
		Language: r.PostFormValue("language"), Enabled: r.PostFormValue("enabled") != ""}
	for _, x := range jobs {
		if x.Kind == store.CronAudit {
			j.ID = x.ID
		}
	}
	var hh, mm int
	if n, _ := fmt.Sscanf(r.PostFormValue("at"), "%d:%d", &hh, &mm); n != 2 || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		s.renderCron(w, r, p, nil, "Audit: give the time as HH:MM, such as 02:00.", http.StatusUnprocessableEntity)
		return
	}
	j.Schedule = fmt.Sprintf("%d %d * * *", mm, hh)
	_, err = s.opts.Cron.Save(r.Context(), j, true, s.who(r.Context()).ID)
	s.afterCron(w, r, p, &j, err)
}

func (s *Server) runCronJob(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.cronEnabled(w) {
		return
	}
	j, ok := s.loadCronJob(w, r, p.ID)
	if !ok {
		return
	}
	s.afterCron(w, r, p, nil, s.opts.Cron.RunNow(r.Context(), p.ID, j.ID, s.who(r.Context()).ID))
}

func (s *Server) deleteCronJob(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.cronEnabled(w) {
		return
	}
	j, ok := s.loadCronJob(w, r, p.ID)
	if !ok {
		return
	}
	s.afterCron(w, r, p, nil, s.store.DeleteCronJob(r.Context(), p.ID, j.ID))
}

func (s *Server) afterCron(w http.ResponseWriter, r *http.Request, p store.Project, draft *store.CronJob, err error) {
	switch {
	case isUserError(err):
		s.renderCron(w, r, p, draft, err.Error(), http.StatusUnprocessableEntity)
	case err != nil:
		s.fail(w, err)
	default:
		http.Redirect(w, r, cronURL(p.ID), http.StatusSeeOther)
	}
}
