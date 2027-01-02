package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

// RunnerToken is a QA Runner's API token. It is never shown or logged.
type RunnerToken string

func (RunnerToken) String() string   { return "[token]" }
func (RunnerToken) GoString() string { return "[token]" }

// validateRunner checks a QA Runner target. The API gets repository
// credentials, so it must be https unless it is on this machine.
func (t *DeployTarget) validateRunner() error {
	t.Host, t.Dir, t.Container, t.RunArgs, t.URL, t.BuildCmd, t.StartCmd, t.Port = "", "", "", "", "", "", "", 22
	t.RunnerAPI = strings.TrimRight(strings.TrimSpace(t.RunnerAPI), "/")
	t.RunnerToken = RunnerToken(strings.TrimSpace(string(t.RunnerToken)))
	if t.Env != EnvQA {
		return ValidationError("QA Runner is only for testing: its deployments expire")
	}
	u, err := url.Parse(t.RunnerAPI)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ValidationError("QA Runner address: expected https://…")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == "http" && u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return ValidationError("QA Runner address: must be https, because it is sent repository credentials")
	}
	if strings.ContainsAny(string(t.RunnerToken), " \t\r\n\x00") {
		return ValidationError("API token: no spaces or line breaks")
	}
	return nil
}

// Runner reports whether the target is a QA Runner.
func (t DeployTarget) Runner() bool { return t.Kind == TargetRunner }

// KeepRunnerToken fills in the stored token when t has none and its QA
// Runner's address is unchanged; a token is never sent to another address.
func (s *Store) KeepRunnerToken(ctx context.Context, t *DeployTarget) error {
	if t.Kind != TargetRunner || strings.TrimSpace(string(t.RunnerToken)) != "" {
		return nil
	}
	if cur, err := s.DeployTarget(ctx, t.ProjectID, t.Env); err == nil &&
		cur.Runner() && cur.RunnerAPI == strings.TrimRight(strings.TrimSpace(t.RunnerAPI), "/") && cur.RunnerToken != "" {
		t.RunnerToken = cur.RunnerToken
		return nil
	}
	return ValidationError("API token: give the one QA Runner's configuration has for Shipwerk")
}

// SetDeploymentRunner records which of a QA Runner's deployments this is.
func (s *Store) SetDeploymentRunner(ctx context.Context, id int64, api, runnerID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET runner_api = ?, runner_id = ? WHERE id = ?`, api, runnerID, id)
	return err
}

// SetDeploymentURL records where a deployment is reached.
func (s *Store) SetDeploymentURL(ctx context.Context, id int64, url string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET url = ? WHERE id = ?`, url, id)
	return err
}

// EndDeployment records why a QA Runner's deployment runs no more. A job
// that waits for a person to test it says so, and keeps what the QA agent
// said about it.
func (s *Store) EndDeployment(ctx context.Context, id int64, why string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE deployments SET ended = ? WHERE id = ? AND ended = ''`, why, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err // it ended before
	}
	var job int64
	var reason string
	var asks bool
	err = tx.QueryRowContext(ctx, `SELECT j.id, j.reason, j.asks FROM jobs j JOIN deployments d ON d.id = j.qa_deployment
		WHERE d.id = ? AND d.status = 'done' AND j.stage = 'qa' AND j.status = 'waiting'`, id).Scan(&job, &reason, &asks)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET reason = ? WHERE id = ?`, PersonReason(reason, "Its test deployment runs no more: "+why+". Deploy it again to test it, or continue without testing.", asks), job); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RunnerDeployment is a deployment that may still run on a QA Runner.
type RunnerDeployment struct {
	Deployment
	// Needed: it is its environment's latest, and is being tested or was
	// made by hand; or it is the one kept for a person (PersonJobs).
	Needed bool
	Why    string // why it isn't needed
}

// RunnerDeployments returns the finished deployments that haven't ended on
// their QA Runner, of all projects.
func (s *Store) RunnerDeployments(ctx context.Context) ([]RunnerDeployment, error) {
	ds, err := s.queryDeployments(ctx, `WHERE d.runner_id != '' AND d.ended = '' AND d.status != 'running' ORDER BY d.id`)
	if err != nil {
		return nil, err
	}
	var out []RunnerDeployment
	for _, d := range ds {
		r := RunnerDeployment{Deployment: d, Why: "stopped, as nobody tests it any more"}
		if d.ForPerson != ForTest {
			if err := s.personNeeds(ctx, &r); err != nil {
				return nil, err
			}
			out = append(out, r)
			continue
		}
		err := s.db.QueryRowContext(ctx, `
			SELECT d.status = 'done'
			  AND NOT EXISTS (SELECT 1 FROM deployments n WHERE n.project_id = d.project_id AND n.env = d.env AND n.id > d.id
			       AND n.for_person = 0 AND n.ended = '')
			  AND (d.job_id IS NULL OR EXISTS (SELECT 1 FROM jobs j WHERE j.id = d.job_id AND j.qa_deployment = d.id
			       AND j.stage = 'qa' AND j.status IN ('queued', 'running', 'waiting')))
			  AND (d.work_run_id IS NULL OR EXISTS (SELECT 1 FROM work_item_runs w WHERE w.id = d.work_run_id AND w.status = 'active'))
			FROM deployments d WHERE d.id = ?`, d.ID).Scan(&r.Needed)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// personNeeds sets whether r, made for a person, is the one to keep: that of
// the project's first PersonJobs.
func (s *Store) personNeeds(ctx context.Context, r *RunnerDeployment) error {
	jobs, err := s.PersonJobs(ctx, r.ProjectID)
	if err != nil || r.Status != DeployDone || !slices.ContainsFunc(jobs, func(j PersonJob) bool { return j.ID == r.JobID && j.QADeployment == r.ID }) {
		return err
	}
	if r.Needed = jobs[0].ID == r.JobID; !r.Needed {
		r.Why = fmt.Sprintf("job %d's change is up for a person first", jobs[0].ID)
	}
	return nil
}
