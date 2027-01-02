package store

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/wigy/shipwerk/internal/instrument"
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

// Deploy target kinds.
const (
	TargetSSH    = "ssh"    // a server reached over SSH, running a Docker container
	TargetLocal  = "local"  // a server on this machine, built and started by commands
	TargetRunner = "runner" // a QA Runner, which launches deployments by API (QA only)
)

// DeployTarget is where one environment of a project runs. Over SSH,
// Shipwerk checks a commit out in Dir, builds a container image there and
// runs it as Container. Locally, it checks the commit out under Dir, runs
// BuildCmd and starts StartCmd, which keeps running on its own port.
type DeployTarget struct {
	ProjectID    int64
	Env          string
	Kind         string // TargetSSH, TargetLocal or TargetRunner
	RepositoryID int64
	Host         string // user@host or an ~/.ssh/config alias
	Port         int
	Dir          string // the server's clone of the repository
	Container    string // container and image name
	RunArgs      string // extra docker run arguments
	URL          string // where testers reach it; empty: not checked
	BuildCmd     string // local: build command, run in the checkout
	StartCmd     string // local: command that runs the server, in the checkout
	RunnerAPI    string // runner: the API's URL
	RunnerToken  RunnerToken
	// SSH: the registry repository (e.g. Docker Hub's org/app) the image is
	// pushed to as it is built; empty: it stays on the server.
	Image string
	// SSH: bash run on the server in the clone, before the build and after
	// the app answers.
	PreScript, PostScript string
	UpdatedBy             string
	UpdatedAt             string

	// From the repository.
	RepoName, RepoURL, Branch, LocalPath string
}

var (
	sshHost       = regexp.MustCompile(`^([A-Za-z0-9._-]+@)?[A-Za-z0-9._:\[\]-]+$`)
	containerName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	// imageName is a registry repository: [host[:port]/]path, lower case.
	imageName = regexp.MustCompile(`^([a-z0-9.-]+(:[0-9]+)?/)?[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
)

// Validate checks and normalizes the editable fields.
func (t *DeployTarget) Validate() error {
	t.Host = strings.TrimSpace(t.Host)
	t.Dir = strings.TrimSpace(t.Dir)
	t.Container = strings.TrimSpace(t.Container)
	t.RunArgs = strings.TrimSpace(t.RunArgs)
	t.URL = strings.TrimSpace(t.URL)
	t.BuildCmd = strings.TrimSpace(t.BuildCmd)
	t.StartCmd = strings.TrimSpace(t.StartCmd)
	t.Image = strings.TrimSpace(t.Image)
	t.PreScript = strings.TrimSpace(strings.ReplaceAll(t.PreScript, "\r\n", "\n"))
	t.PostScript = strings.TrimSpace(strings.ReplaceAll(t.PostScript, "\r\n", "\n"))
	if t.Kind == "" {
		t.Kind = TargetSSH
	}
	if t.Port == 0 {
		t.Port = 22
	}
	switch {
	case t.Env != EnvQA && t.Env != EnvProduction:
		return ValidationError("unknown environment")
	case t.Kind != TargetSSH && t.Kind != TargetLocal && t.Kind != TargetRunner:
		return ValidationError("unknown kind of server")
	case t.RepositoryID == 0:
		return ValidationError("repository: choose which repository to deploy")
	}
	if t.Kind != TargetSSH {
		t.Image, t.PreScript, t.PostScript = "", "", ""
	}
	if t.Kind == TargetRunner {
		return t.validateRunner()
	}
	t.RunnerAPI, t.RunnerToken = "", ""
	if t.Kind == TargetLocal {
		return t.validateLocal()
	}
	switch {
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
	case t.Image != "" && (!imageName.MatchString(t.Image) || len(t.Image) > 255):
		return ValidationError("image: a registry repository such as myorg/app, without a tag")
	case strings.ContainsRune(t.PreScript+t.PostScript, 0):
		return ValidationError("scripts: no NUL characters")
	}
	if t.URL != "" {
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return ValidationError("URL: expected http://… or https://…")
		}
	}
	return nil
}

func (t *DeployTarget) validateLocal() error {
	t.Host, t.Container, t.RunArgs, t.Port = "", "", "", 22
	if rest, ok := strings.CutPrefix(t.Dir, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			t.Dir = filepath.Join(home, rest)
		}
	}
	switch {
	case !filepath.IsAbs(t.Dir) || strings.ContainsAny(t.Dir, "\n\r\x00"):
		return ValidationError("directory: an absolute path or one starting with ~/")
	case t.StartCmd == "":
		return ValidationError("start command: how to run the server, e.g. ./app -addr 127.0.0.1:8081")
	case strings.ContainsAny(t.BuildCmd+t.StartCmd, "\n\r\x00"):
		return ValidationError("commands: one line each")
	case t.URL == "":
		return ValidationError("URL: where the server answers, e.g. http://127.0.0.1:8081")
	}
	t.Dir = filepath.Clean(t.Dir)
	u, err := url.Parse(t.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ValidationError("URL: expected http://… or https://…")
	}
	return nil
}

// Local reports whether the target runs on this machine.
func (t DeployTarget) Local() bool { return t.Kind == TargetLocal }

// Where names the target's machine: its SSH host, the QA Runner's, or
// "this machine".
func (t DeployTarget) Where() string {
	if t.Local() {
		return "this machine"
	}
	if u, err := url.Parse(t.RunnerAPI); t.Runner() && err == nil {
		return u.Host
	}
	return t.Host
}

// Label names the target for people: "QA (user@host)".
func (t DeployTarget) Label() string { return EnvLabel(t.Env) + " (" + t.Where() + ")" }

const targetColumns = `t.project_id, t.env, t.kind, t.repository_id, t.ssh_host, t.ssh_port, t.remote_dir, t.container,
	t.run_args, t.url, t.build_cmd, t.start_cmd, t.runner_api, t.runner_token, t.image, t.pre_script, t.post_script,
	a.name, t.updated_at, r.name, r.url, r.default_branch, r.local_path
	FROM deploy_targets t
	JOIN actors a ON a.id = t.updated_by
	JOIN repositories r ON r.id = t.repository_id`

func scanTarget(sc interface{ Scan(...any) error }) (DeployTarget, error) {
	var t DeployTarget
	err := sc.Scan(&t.ProjectID, &t.Env, &t.Kind, &t.RepositoryID, &t.Host, &t.Port, &t.Dir, &t.Container,
		&t.RunArgs, &t.URL, &t.BuildCmd, &t.StartCmd, &t.RunnerAPI, &t.RunnerToken, &t.Image, &t.PreScript, &t.PostScript, &t.UpdatedBy, &t.UpdatedAt, &t.RepoName, &t.RepoURL, &t.Branch, &t.LocalPath)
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
	if err := s.KeepRunnerToken(ctx, &t); err != nil {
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
		INSERT INTO deploy_targets (project_id, env, kind, repository_id, ssh_host, ssh_port, remote_dir, container, run_args, url,
			build_cmd, start_cmd, runner_api, runner_token, image, pre_script, post_script, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id, env) DO UPDATE SET kind = excluded.kind, repository_id = excluded.repository_id,
			ssh_host = excluded.ssh_host, ssh_port = excluded.ssh_port, remote_dir = excluded.remote_dir,
			container = excluded.container, run_args = excluded.run_args, url = excluded.url, build_cmd = excluded.build_cmd,
			start_cmd = excluded.start_cmd, runner_api = excluded.runner_api, runner_token = excluded.runner_token,
			image = excluded.image, pre_script = excluded.pre_script, post_script = excluded.post_script, updated_by = excluded.updated_by, updated_at = `+isoNow,
		t.ProjectID, t.Env, t.Kind, t.RepositoryID, t.Host, t.Port, t.Dir, t.Container, t.RunArgs, t.URL, t.BuildCmd, t.StartCmd, t.RunnerAPI, string(t.RunnerToken),
		t.Image, t.PreScript, t.PostScript, actorID)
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
	JobID      int64 // the job whose head it deploys for testing, if any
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
	RunnerAPI  string // the QA Runner it runs on, if any
	RunnerID   string // its id there
	Ended      string // why it runs no more on QA Runner; empty: it does
	ForPerson  int    // ForTest, or for a person on a QA Runner
}

// Up reports whether the deployment succeeded and hasn't ended since. A
// later one to the same environment may have replaced it.
func (d Deployment) Up() bool { return d.Status == DeployDone && d.Ended == "" }

// ErrDeployRunning refuses a deployment while another one to the same
// environment runs.
var ErrDeployRunning = errors.New("another deployment to this environment is running")

// StartDeployment records a running deployment and returns its id.
func (s *Store) StartDeployment(ctx context.Context, d Deployment, actorID int64) (int64, error) {
	if d.RunnerAPI == "" {
		d.ForPerson = ForTest // such a server runs one version at a time
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO deployments (project_id, env, work_run_id, job_id, repository, commit_sha, version, host, url, runner_api, for_person, started_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ProjectID, d.Env, nullID(d.WorkRunID), nullID(d.JobID), d.Repository, d.Commit, d.Version, d.Host, d.URL, d.RunnerAPI, d.ForPerson, actorID)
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

// AppendRunnerLog adds a part of a QA Runner's log to the deployment's and
// keeps the offset the next part starts from.
func (s *Store) AppendRunnerLog(ctx context.Context, id int64, text string, next int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET log = log || ?, runner_log_offset = ? WHERE id = ?`, text, next, id)
	return err
}

// RunnerLogOffset returns where the QA Runner's log goes on from.
func (s *Store) RunnerLogOffset(ctx context.Context, id int64) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT runner_log_offset FROM deployments WHERE id = ?`, id).Scan(&n)
	return n, notFound(err)
}

// FinishDeployment ends a running deployment as done, or failed with errMsg.
func (s *Store) FinishDeployment(ctx context.Context, id int64, errMsg string) error {
	status := DeployDone
	if errMsg != "" {
		status = DeployFailed
	}
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET status = ?, error = ?, finished_at = `+isoNow+`
		WHERE id = ? AND status = 'running'`, status, errMsg, id)
	if err == nil && instrument.Enabled() {
		var projectID int64
		var env, version string
		if s.db.QueryRowContext(ctx, `SELECT project_id, env, version FROM deployments WHERE id = ?`, id).Scan(&projectID, &env, &version) == nil {
			event(ctx, errMsg != "", "deployment.finished", projectID, instrument.KV{Key: "deployment.id", Value: id},
				instrument.KV{Key: "env", Value: env}, instrument.KV{Key: "version", Value: version}, instrument.KV{Key: "status", Value: status})
		}
	}
	return err
}

// FailStaleDeployments fails deployments a restart interrupted, but those
// on a QA Runner: the runner goes on with them, and the deployer resumes
// following them (ResumableDeployments).
func (s *Store) FailStaleDeployments(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET status = 'failed',
		error = 'interrupted: Shipwerk restarted during the deployment', finished_at = `+isoNow+`
		WHERE status = 'running' AND runner_api = ''`)
	return err
}

// ResumableDeployments returns the running deployments on QA Runners, of
// all projects: after a restart nothing follows them yet.
func (s *Store) ResumableDeployments(ctx context.Context) ([]Deployment, error) {
	return s.queryDeployments(ctx, `WHERE d.status = 'running' AND d.runner_api != '' ORDER BY d.id`)
}

const deploymentColumns = `d.id, d.project_id, d.env, COALESCE(d.work_run_id, 0), COALESCE(d.job_id, 0), d.repository, d.commit_sha, d.version, d.host, d.url,
	d.status, d.log, d.error, a.name, d.started_at, COALESCE(d.finished_at, ''), d.runner_api, d.runner_id, d.ended, d.for_person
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
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.Env, &d.WorkRunID, &d.JobID, &d.Repository, &d.Commit, &d.Version, &d.Host, &d.URL,
			&d.Status, &d.Log, &d.Error, &d.StartedBy, &d.StartedAt, &d.FinishedAt,
			&d.RunnerAPI, &d.RunnerID, &d.Ended, &d.ForPerson); err != nil {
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

// LatestDeployment returns the newest deployment to env, or ErrNotFound,
// leaving out those kept for a person beside it (ForPerson).
func (s *Store) LatestDeployment(ctx context.Context, projectID int64, env string) (Deployment, error) {
	ds, err := s.queryDeployments(ctx, `WHERE d.project_id = ? AND d.env = ? AND d.for_person = 0 ORDER BY d.id DESC LIMIT 1`, projectID, env)
	if err != nil {
		return Deployment{}, err
	}
	if len(ds) == 0 {
		return Deployment{}, ErrNotFound
	}
	return ds[0], nil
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
