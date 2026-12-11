package store

import (
	"context"

	"errors"
	"net/url"
	"regexp"
	"strings"
)

// Deployment environments.
const (
	EnvQA         = "qa"
	EnvProduction = "production"
)

// Envs are the environments in the order they are shown.
var Envs = []string{EnvQA, EnvProduction}

// EnvLabel names an environment for people.
func EnvLabel(env string) string {
	if env == EnvQA {
		return "QA"
	}
	return "Production"
}

// DeployTarget is where one environment of a project runs: over SSH,
// Shipwerk checks a commit out in Dir, builds a container image there and
// runs it as Container.
type DeployTarget struct {
	ProjectID    int64
	Env          string
	RepositoryID int64
	Host         string // user@host or an ~/.ssh/config alias
	Port         int
	Dir          string // the server's clone of the repository
	Container    string // container and image name
	RunArgs      string // extra docker run arguments
	URL          string // where testers reach it; empty: not checked
	UpdatedBy    string
	UpdatedAt    string

	// From the repository.
	RepoName, RepoURL, Branch, LocalPath string
}

var (
	sshHost       = regexp.MustCompile(`^([A-Za-z0-9._-]+@)?[A-Za-z0-9._:\[\]-]+$`)
	containerName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
)

// Validate checks and normalizes the editable fields.
func (t *DeployTarget) Validate() error {
	t.Host = strings.TrimSpace(t.Host)
	t.Dir = strings.TrimSpace(t.Dir)
	t.Container = strings.TrimSpace(t.Container)
	t.RunArgs = strings.TrimSpace(t.RunArgs)
	t.URL = strings.TrimSpace(t.URL)
	if t.Port == 0 {
		t.Port = 22
	}
	switch {
	case t.Env != EnvQA && t.Env != EnvProduction:
		return ValidationError("unknown environment")
	case t.RepositoryID == 0:
		return ValidationError("repository: choose which repository to deploy")
	case !sshHost.MatchString(t.Host) || strings.HasPrefix(t.Host, "-"):
		return ValidationError("SSH host: expected user@host or a host name")
	case t.Port < 1 || t.Port > 65535:
		return ValidationError("SSH port: 1–65535")
	case t.Dir == "" || strings.ContainsAny(t.Dir, "\n\r\x00'"):
		return ValidationError("directory: give the path of the server's clone (no quotes or line breaks)")
	case !containerName.MatchString(t.Container):
		return ValidationError("container: use lower-case letters, digits, '.', '_' or '-'")
	case strings.ContainsAny(t.RunArgs, "\n\r\x00"):
		return ValidationError("run arguments: one line")
	}
	if t.URL != "" {
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return ValidationError("URL: expected http://… or https://…")
		}
	}
	return nil
}

// Label names the target for people: "QA (user@host)".
func (t DeployTarget) Label() string { return EnvLabel(t.Env) + " (" + t.Host + ")" }

const targetColumns = `t.project_id, t.env, t.repository_id, t.ssh_host, t.ssh_port, t.remote_dir, t.container,
	t.run_args, t.url, a.name, t.updated_at, r.name, r.url, r.default_branch, r.local_path
	FROM deploy_targets t
	JOIN actors a ON a.id = t.updated_by
	JOIN repositories r ON r.id = t.repository_id`

func scanTarget(sc interface{ Scan(...any) error }) (DeployTarget, error) {
	var t DeployTarget
	err := sc.Scan(&t.ProjectID, &t.Env, &t.RepositoryID, &t.Host, &t.Port, &t.Dir, &t.Container,
		&t.RunArgs, &t.URL, &t.UpdatedBy, &t.UpdatedAt, &t.RepoName, &t.RepoURL, &t.Branch, &t.LocalPath)
	return t, err
}

// DeployTargets returns a project's configured targets by environment.
func (s *Store) DeployTargets(ctx context.Context, projectID int64) (map[string]DeployTarget, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+targetColumns+` WHERE t.project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DeployTarget{}
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out[t.Env] = t
	}
	return out, rows.Err()
}

// DeployTarget returns one environment's target, or ErrNotFound.
func (s *Store) DeployTarget(ctx context.Context, projectID int64, env string) (DeployTarget, error) {
	t, err := scanTarget(s.db.QueryRowContext(ctx, `SELECT `+targetColumns+` WHERE t.project_id = ? AND t.env = ?`, projectID, env))
	return t, notFound(err)
}

// TestTarget is where a project's manual testing happens: its QA server, or
// production when it has none. ErrNotFound if neither is configured.
func (s *Store) TestTarget(ctx context.Context, projectID int64) (DeployTarget, error) {
	t, err := s.DeployTarget(ctx, projectID, EnvQA)
	if errors.Is(err, ErrNotFound) {
		return s.DeployTarget(ctx, projectID, EnvProduction)
	}
	return t, err
}

// SetDeployTarget validates and stores an environment's target.
func (s *Store) SetDeployTarget(ctx context.Context, t DeployTarget, actorID int64) error {
	if err := t.Validate(); err != nil {
		return err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM repositories WHERE id = ? AND project_id = ?`,
		t.RepositoryID, t.ProjectID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ValidationError("repository: not one of this project's repositories")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO deploy_targets (project_id, env, repository_id, ssh_host, ssh_port, remote_dir, container, run_args, url, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id, env) DO UPDATE SET repository_id = excluded.repository_id, ssh_host = excluded.ssh_host,
			ssh_port = excluded.ssh_port, remote_dir = excluded.remote_dir, container = excluded.container,
			run_args = excluded.run_args, url = excluded.url, updated_by = excluded.updated_by, updated_at = `+isoNow,
		t.ProjectID, t.Env, t.RepositoryID, t.Host, t.Port, t.Dir, t.Container, t.RunArgs, t.URL, actorID)
	return err
}

// DeleteDeployTarget removes an environment's target (for QA: the project
// then has no QA server).
func (s *Store) DeleteDeployTarget(ctx context.Context, projectID int64, env string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM deploy_targets WHERE project_id = ? AND env = ?`, projectID, env)
	return err
}

// Deployment statuses.
const (
	DeployRunning = "running"
	DeployDone    = "done"
	DeployFailed  = "failed"
)

// Deployment is one deployment of a commit to an environment.
type Deployment struct {
	ID         int64
	ProjectID  int64
	Env        string
	WorkRunID  int64
	Repository string
	Commit     string
	Version    string // release version, or a release candidate's
	Host       string
	URL        string
	Status     string
	Log        string
	Error      string
	StartedBy  string
	StartedAt  string
	FinishedAt string
}

// ErrDeployRunning refuses a deployment while another one to the same
// environment runs.
var ErrDeployRunning = errors.New("another deployment to this environment is running")

// StartDeployment records a running deployment and returns its id.
func (s *Store) StartDeployment(ctx context.Context, d Deployment, actorID int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO deployments (project_id, env, work_run_id, repository, commit_sha, version, host, url, started_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ProjectID, d.Env, nullID(d.WorkRunID), d.Repository, d.Commit, d.Version, d.Host, d.URL, actorID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ErrDeployRunning
		}
		return 0, err
	}
	return res.LastInsertId()
}

// AppendDeployLog adds output to a deployment's log.
func (s *Store) AppendDeployLog(ctx context.Context, id int64, text string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET log = log || ? WHERE id = ?`, text, id)
	return err
}

// FinishDeployment ends a running deployment as done, or failed with errMsg.
func (s *Store) FinishDeployment(ctx context.Context, id int64, errMsg string) error {
	status := DeployDone
	if errMsg != "" {
		status = DeployFailed
	}
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET status = ?, error = ?, finished_at = `+isoNow+`
		WHERE id = ? AND status = 'running'`, status, errMsg, id)
	return err
}

// FailStaleDeployments fails deployments a restart interrupted.
func (s *Store) FailStaleDeployments(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET status = 'failed',
		error = 'interrupted: Shipwerk restarted during the deployment', finished_at = `+isoNow+`
		WHERE status = 'running'`)
	return err
}

const deploymentColumns = `d.id, d.project_id, d.env, COALESCE(d.work_run_id, 0), d.repository, d.commit_sha, d.version, d.host, d.url,
	d.status, d.log, d.error, a.name, d.started_at, COALESCE(d.finished_at, '')
	FROM deployments d JOIN actors a ON a.id = d.started_by`

func (s *Store) queryDeployments(ctx context.Context, where string, args ...any) ([]Deployment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deploymentColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		var d Deployment
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.Env, &d.WorkRunID, &d.Repository, &d.Commit, &d.Version, &d.Host, &d.URL,
			&d.Status, &d.Log, &d.Error, &d.StartedBy, &d.StartedAt, &d.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Deployment returns one of a project's deployments.
func (s *Store) Deployment(ctx context.Context, projectID, id int64) (Deployment, error) {
	ds, err := s.queryDeployments(ctx, `WHERE d.project_id = ? AND d.id = ?`, projectID, id)
	if err != nil {
		return Deployment{}, err
	}
	if len(ds) == 0 {
		return Deployment{}, ErrNotFound
	}
	return ds[0], nil
}

// Deployments returns a project's latest deployments, newest first.
func (s *Store) Deployments(ctx context.Context, projectID int64, limit int) ([]Deployment, error) {
	return s.queryDeployments(ctx, `WHERE d.project_id = ? ORDER BY d.id DESC LIMIT ?`, projectID, limit)
}

// RunDeployment returns the latest deployment made for a work item run, or
// ErrNotFound.
func (s *Store) RunDeployment(ctx context.Context, workRunID int64) (Deployment, error) {
	ds, err := s.queryDeployments(ctx, `WHERE d.work_run_id = ? ORDER BY d.id DESC LIMIT 1`, workRunID)
	if err != nil {
		return Deployment{}, err
	}
	if len(ds) == 0 {
		return Deployment{}, ErrNotFound
	}
	return ds[0], nil
}
