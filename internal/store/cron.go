package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Cron job kinds.
const (
	CronHTTP  = "http"  // calls an app's API
	CronAgent = "agent" // gives the service agent a task people wrote
	CronAudit = "audit" // has the service agent audit the code
)

// Cron run statuses.
const (
	CronRunning = "running"
	CronDone    = "done"
	CronFailed  = "failed"
)

// ServiceAgent is the key of the agent that does the cron jobs' tasks.
const ServiceAgent = "service"

// cronKey starts the module key of specs a cron job's agent wrote. Modules'
// own keys are slugs and never have a colon.
const cronKey = "cron:"

// IsCronKey tells the module keys of cron jobs' specs.
func IsCronKey(key string) bool { return strings.HasPrefix(key, cronKey) }

// keepCronRuns is how many runs of a job are kept.
const keepCronRuns = 100

// CronToken is a secret an app's API takes; it prints as [token].
type CronToken string

func (t CronToken) String() string {
	if t == "" {
		return ""
	}
	return "[token]"
}

func (t CronToken) GoString() string { return t.String() }

// CronJob is work Shipwerk does for a project on a schedule.
type CronJob struct {
	ID        int64
	ProjectID int64
	Kind      string
	Name      string
	Enabled   bool
	Schedule  string // five cron fields
	TZ        string // IANA name; empty: the server's
	Method    string // http
	URL       string // http: what to call; agent: where to send the report, or empty
	Token     CronToken
	Body      string // http: JSON, or empty
	Task      string // agent: what to do
	Language  string // audit; empty: found from the code
	Seen      string // audit: what the last one looked at
	NextAt    time.Time
	UpdatedBy string
	UpdatedAt string
}

// SpecKey is the module key its agent's specs are filed under.
func (j CronJob) SpecKey() string { return cronKey + strconv.FormatInt(j.ID, 10) }

// Location is the job's time zone.
func (j CronJob) Location() (*time.Location, error) {
	if j.TZ == "" {
		return time.Local, nil
	}
	return time.LoadLocation(j.TZ)
}

// Next is when it runs next, in its time zone, for people.
func (j CronJob) Next() string {
	loc, err := j.Location()
	if j.NextAt.IsZero() || err != nil {
		return ""
	}
	return j.NextAt.In(loc).Format("Mon 2006-01-02 15:04 MST")
}

// Validate normalizes and checks everything but the schedule, which the
// cron package reads.
func (j *CronJob) Validate() error {
	for _, f := range []*string{&j.Name, &j.Schedule, &j.TZ, &j.URL, &j.Body, &j.Task} {
		*f = strings.TrimSpace(*f)
	}
	j.Schedule = strings.Join(strings.Fields(j.Schedule), " ")
	j.Token = CronToken(strings.TrimSpace(string(j.Token)))
	if j.Name == "" || len(j.Name) > 100 {
		return ValidationError("name: at most 100 characters, and not empty")
	}
	if _, err := j.Location(); err != nil {
		return ValidationError("time zone: not one Shipwerk knows (use a name such as Europe/Helsinki)")
	}
	switch j.Kind {
	case CronHTTP:
		if j.Method != "GET" && j.Method != "POST" && j.Method != "PUT" && j.Method != "DELETE" {
			return ValidationError("method: GET, POST, PUT or DELETE")
		}
		if j.URL == "" {
			return ValidationError("URL: give the address to call")
		}
		if j.Body != "" && !json.Valid([]byte(j.Body)) {
			return ValidationError("body: not valid JSON")
		}
	case CronAgent:
		if j.Task == "" {
			return ValidationError("task: tell the service agent what to do")
		}
	case CronAudit:
		j.URL, j.Token = "", ""
	default:
		return ValidationError("choose an API call or an agent task")
	}
	if strings.ContainsAny(string(j.Token), "\r\n") {
		return ValidationError("token: one line")
	}
	if j.URL == "" {
		j.Token = ""
		return nil
	}
	u, err := url.Parse(j.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ValidationError("URL: an http or https address, without a user name or password")
	}
	if j.Token != "" && u.Scheme == "http" && !privateHost(u.Hostname()) {
		return ValidationError("URL: use https, or the token could be read on the way")
	}
	return nil
}

// privateHost tells hosts that aren't reached over the internet: this
// machine, private addresses and names without a domain (containers).
func privateHost(h string) bool {
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return !strings.Contains(h, ".") || strings.HasSuffix(h, ".localhost")
}

// CronRun is one time a cron job ran.
type CronRun struct {
	ID         int64
	JobID      int64
	Status     string
	Message    string
	Detail     string
	AgentRunID int64
	StartedBy  string
	StartedAt  string
	FinishedAt string
}

const cronColumns = `SELECT j.id, j.project_id, j.kind, j.name, j.enabled, j.schedule, j.tz, j.method, j.url, j.token, j.body, j.task,
	j.language, j.seen, j.next_at, a.name, j.updated_at FROM cron_jobs j JOIN actors a ON a.id = j.updated_by `

func (s *Store) queryCronJobs(ctx context.Context, where string, args ...any) ([]CronJob, error) {
	rows, err := s.db.QueryContext(ctx, cronColumns+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CronJob
	for rows.Next() {
		var j CronJob
		var next string
		if err := rows.Scan(&j.ID, &j.ProjectID, &j.Kind, &j.Name, &j.Enabled, &j.Schedule, &j.TZ, &j.Method, &j.URL, &j.Token, &j.Body, &j.Task,
			&j.Language, &j.Seen, &next, &j.UpdatedBy, &j.UpdatedAt); err != nil {
			return nil, err
		}
		if next != "" {
			if j.NextAt, err = time.Parse(time.RFC3339, next); err != nil {
				return nil, err
			}
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CronJobs lists a project's cron jobs, the audit first.
func (s *Store) CronJobs(ctx context.Context, projectID int64) ([]CronJob, error) {
	return s.queryCronJobs(ctx, `WHERE j.project_id = ? ORDER BY j.kind != 'audit', j.name, j.id`, projectID)
}

// CronJob returns one of a project's cron jobs, or ErrNotFound.
func (s *Store) CronJob(ctx context.Context, projectID, id int64) (CronJob, error) {
	js, err := s.queryCronJobs(ctx, `WHERE j.project_id = ? AND j.id = ?`, projectID, id)
	if err != nil {
		return CronJob{}, err
	}
	if len(js) == 0 {
		return CronJob{}, ErrNotFound
	}
	return js[0], nil
}

// DueCronJobs lists the enabled jobs of every project whose time has come
// and that aren't running, the longest due first.
func (s *Store) DueCronJobs(ctx context.Context, now time.Time) ([]CronJob, error) {
	return s.queryCronJobs(ctx, `WHERE j.enabled AND j.next_at != '' AND j.next_at <= ?
		AND NOT EXISTS (SELECT 1 FROM cron_runs r WHERE r.job_id = j.id AND r.status = 'running') ORDER BY j.next_at, j.id`, isoTime(now))
}

func cronTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return isoTime(t)
}

// SaveCronJob validates and stores a job, a new one when its ID is 0, and
// returns the id. NextAt is the caller's to work out.
func (s *Store) SaveCronJob(ctx context.Context, j CronJob, actorID int64) (int64, error) {
	if err := j.Validate(); err != nil {
		return 0, err
	}
	if !j.Enabled {
		j.NextAt = time.Time{}
	}
	if j.ID == 0 {
		res, err := s.db.ExecContext(ctx, `INSERT INTO cron_jobs (project_id, kind, name, enabled, schedule, tz, method, url, token, body, task,
			language, next_at, updated_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			j.ProjectID, j.Kind, j.Name, j.Enabled, j.Schedule, j.TZ, j.Method, j.URL, string(j.Token), j.Body, j.Task, j.Language, cronTime(j.NextAt), actorID)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	res, err := s.db.ExecContext(ctx, `UPDATE cron_jobs SET name = ?, enabled = ?, schedule = ?, tz = ?, method = ?, url = ?, token = ?, body = ?,
		task = ?, language = ?, seen = CASE WHEN language = ? THEN seen ELSE '' END, next_at = ?, updated_by = ?, updated_at = `+isoNow+`
		WHERE id = ? AND project_id = ?`,
		j.Name, j.Enabled, j.Schedule, j.TZ, j.Method, j.URL, string(j.Token), j.Body, j.Task, j.Language, j.Language, cronTime(j.NextAt), actorID, j.ID, j.ProjectID)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, err
	} else if n == 0 {
		return 0, ErrNotFound
	}
	return j.ID, nil
}

// DeleteCronJob removes a job and its runs. Specs its agent wrote stay.
func (s *Store) DeleteCronJob(ctx context.Context, projectID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM cron_jobs WHERE id = ? AND project_id = ?`, id, projectID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrCronRunning refuses to run a job that runs already.
var ErrCronRunning = ValidationError("this job is running already")

// SetCronNext moves a job's next time.
func (s *Store) SetCronNext(ctx context.Context, id int64, next time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE cron_jobs SET next_at = ? WHERE id = ? AND enabled`, cronTime(next), id)
	return err
}

// StartCronRun records that a job runs now and returns the run's id.
func (s *Store) StartCronRun(ctx context.Context, jobID, actorID int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO cron_runs (job_id, started_by) VALUES (?, ?)`, jobID, actorID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ErrCronRunning
		}
		return 0, err
	}
	return res.LastInsertId()
}

// NoteCronRun updates what a running run says about itself.
func (s *Store) NoteCronRun(ctx context.Context, id, agentRunID int64, message string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE cron_runs SET message = ?, agent_run_id = COALESCE(?, agent_run_id) WHERE id = ? AND status = 'running'`,
		message, nullID(agentRunID), id)
	return err
}

// FinishCronRun ends a run, and drops the job's oldest runs. seen, when set,
// is what an audit looked at.
func (s *Store) FinishCronRun(ctx context.Context, r CronRun, seen string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE cron_runs SET status = ?, message = ?, detail = ?, agent_run_id = COALESCE(?, agent_run_id),
		finished_at = `+isoNow+` WHERE id = ? AND status = 'running'`, r.Status, r.Message, r.Detail, nullID(r.AgentRunID), r.ID); err != nil {
		return err
	}
	if seen != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE cron_jobs SET seen = ? WHERE id = ?`, seen, r.JobID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cron_runs WHERE job_id = ?1 AND id NOT IN
		(SELECT id FROM cron_runs WHERE job_id = ?1 ORDER BY id DESC LIMIT ?2)`, r.JobID, keepCronRuns); err != nil {
		return err
	}
	return tx.Commit()
}

const cronRunColumns = `SELECT r.id, r.job_id, r.status, r.message, r.detail, COALESCE(r.agent_run_id, 0), a.name, r.started_at, r.finished_at
	FROM cron_runs r JOIN actors a ON a.id = r.started_by `

func scanCronRun(scan func(...any) error) (r CronRun, err error) {
	err = scan(&r.ID, &r.JobID, &r.Status, &r.Message, &r.Detail, &r.AgentRunID, &r.StartedBy, &r.StartedAt, &r.FinishedAt)
	return r, err
}

// CronRuns returns a job's latest runs, the newest first.
func (s *Store) CronRuns(ctx context.Context, jobID int64, limit int) ([]CronRun, error) {
	rows, err := s.db.QueryContext(ctx, cronRunColumns+`WHERE r.job_id = ? ORDER BY r.id DESC LIMIT ?`, jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CronRun
	for rows.Next() {
		r, err := scanCronRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CronRun returns one run of a project's job.
func (s *Store) CronRun(ctx context.Context, projectID, id int64) (CronRun, error) {
	r, err := scanCronRun(s.db.QueryRowContext(ctx, cronRunColumns+`JOIN cron_jobs j ON j.id = r.job_id
		WHERE r.id = ? AND j.project_id = ?`, id, projectID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// FailStaleCronRuns ends the runs a restart interrupted.
func (s *Store) FailStaleCronRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE cron_runs SET status = 'failed', message = 'interrupted by a restart of Shipwerk',
		finished_at = `+isoNow+` WHERE status = 'running'`)
	return err
}
