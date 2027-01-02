package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/instrument"
)

// Job statuses.
const (
	JobQueued    = "queued"    // waits for its turn or for next_check_at
	JobRunning   = "running"   // a stage step is in progress
	JobWaiting   = "waiting"   // needs a person: see Reason
	JobDone      = "done"      // merged (or, for old jobs, committed)
	JobFailed    = "failed"    // a stage failed; Retry resumes it
	JobCancelled = "cancelled" // a person stopped it; Retry resumes it
)

// Job stages, in pipeline order.
const (
	StageImplement = "implement" // the coding agent commits on the job's branch
	StageTest      = "test"      // run the repository's test command on the head
	StageReview    = "review"    // the review agent checks the change against the spec
	StagePublish   = "publish"   // push the branch and open a pull request
	StageCI        = "ci"        // wait for the pull request's checks
	StageQA        = "qa"        // deploy the head to the test server and test it
	StageMerge     = "merge"     // merge the pull request
	StageDone      = "done"
)

// JobStages lists the stages in order.
var JobStages = []string{StageImplement, StageTest, StageReview, StagePublish, StageCI, StageQA, StageMerge, StageDone}

// NextStage is the stage after s.
func NextStage(s string) string {
	for i, x := range JobStages {
		if x == s && i+1 < len(JobStages) {
			return JobStages[i+1]
		}
	}
	return StageDone
}

// ErrModuleBusy means the spec's module already has an active job. The
// error returned is a *ModuleBusyError naming that job; errors.Is matches it.
var ErrModuleBusy = ValidationError("this module already has an active job (queued, running or waiting); one job per module at a time")

// ModuleBusyError is ErrModuleBusy with the job that holds the module.
type ModuleBusyError struct {
	JobID     int64
	SpecTitle string
	Status    string // queued, running or waiting
	Reason    string // why it waits, for a waiting job
}

func (e *ModuleBusyError) Error() string {
	return fmt.Sprintf("job %d (%q) is %s in this module; one job per module at a time", e.JobID, e.SpecTitle, e.Status)
}

// Is makes errors.Is(err, ErrModuleBusy) hold.
func (e *ModuleBusyError) Is(target error) bool { return target == ErrModuleBusy }

// As lets it be shown as a ValidationError.
func (e *ModuleBusyError) As(target any) bool {
	if v, ok := target.(*ValidationError); ok {
		*v = ValidationError(e.Error())
		return true
	}
	return false
}

// Job is a coding agent implementing one spec, carried through review, a
// pull request, CI and merge.
type Job struct {
	ID           int64
	ProjectID    int64
	SpecID       int64
	SpecTitle    string // snapshot taken when the job was created
	SpecBody     string
	SpecTest     string // the spec's manual testing section, also a snapshot
	ModuleKey    string
	RepositoryID int64
	RepoName     string
	RunID        int64
	Status       string
	Stage        string
	Reason       string
	// Asks: the job waits for a person's planned step (confirm, review,
	// deploy, test), not for one to fix a problem.
	Asks               bool
	NextCheckAt        string
	Attempts           int
	Branch             string
	Worktree           string
	BaseCommit         string
	HeadCommit         string
	Commits            int
	Diffstat           string
	Summary            string
	Log                string
	Error              string
	CostUSD            float64
	ReviewRounds       int
	ReviewedHead       string
	PublishConfirmed   bool
	PRNumber           int
	PRURL              string
	PRState            string
	CIHead             string
	CIStatus           string
	CIDetails          string
	CISince            string
	FixAttempts        int
	FixLimit           int
	ConflictRounds     int    // merge conflicts given to the coding agent
	DisputedBy         string // whose finding the coding agent answered by changing nothing: review, tests, ci, ci_rerun or qa
	QADeployment       int64  // the deployment of the head being tested
	QADeployHead       string // head a person asked to deploy for testing
	QARun              int64  // the QA agent's run on the head
	QAPersonHead       string // the head the QA agent couldn't settle: a person tests it
	QAPersonSince      string // since when
	QARounds           int    // QA agent failures that sent the work back
	TestedHead         string // head the testing accepted
	TestStatus         string // TestPassed or TestSkipped
	AutotestHead       string // head the test step ran the test command on
	AutotestStatus     string // AutotestPassed, AutotestFailed or AutotestSkipped
	MergeConfirmedHead string
	MergeCommit        string
	CreatedByID        int64
	CreatedBy          string
	CreatedAt          string
	StartedAt          string
	FinishedAt         string
}

// Test statuses of a job's tested head.
const (
	TestPassed  = "passed"  // a person or the QA agent tested it
	TestSkipped = "skipped" // no testing: turned off, nothing to test, or a person skipped it
)

// Outcomes of the test step on a head.
const (
	AutotestPassed  = "passed"
	AutotestFailed  = "failed"
	AutotestSkipped = "skipped" // no automated tests, or a person continued without them
)

// AutotestOK reports whether the job's current head passed the test step or
// skipped it.
func (j Job) AutotestOK() bool {
	return j.AutotestHead == j.HeadCommit && (j.AutotestStatus == AutotestPassed || j.AutotestStatus == AutotestSkipped)
}

// Tested reports whether the job's current head passed or skipped testing.
func (j Job) Tested() bool { return j.HeadCommit != "" && j.TestedHead == j.HeadCommit }

// Active reports whether the job is queued, running or waiting.
func (j Job) Active() bool {
	return j.Status == JobQueued || j.Status == JobRunning || j.Status == JobWaiting
}

// Working reports whether something is being done for the job now: a step
// runs, or it checks on CI, a test deployment or the QA agent. Other queued
// jobs wait for their turn.
func (j Job) Working() bool {
	return j.Status == JobRunning ||
		j.Status == JobQueued && (j.Stage == StageCI || j.Stage == StageQA && j.QADeployment != 0)
}

// JobActivity is a project's active jobs by what they do, oldest first. The
// jobs have only the fields JobActivities reads.
type JobActivity struct {
	Working []Job // being worked on (Job.Working)
	Needy   []Job // waiting for a person
	InLine  []Job // waiting for their turn
}

// JobActivities returns the activity of every project with active jobs.
func (s *Store) JobActivities(ctx context.Context) (map[int64]JobActivity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, spec_title, status, stage, reason, COALESCE(qa_deployment, 0) FROM jobs
		WHERE status IN ('queued', 'running', 'waiting') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]JobActivity{}
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.ProjectID, &j.SpecTitle, &j.Status, &j.Stage, &j.Reason, &j.QADeployment); err != nil {
			return nil, err
		}
		a := out[j.ProjectID]
		switch {
		case j.Working():
			a.Working = append(a.Working, j)
		case j.Status == JobWaiting:
			a.Needy = append(a.Needy, j)
		default:
			a.InLine = append(a.InLine, j)
		}
		out[j.ProjectID] = a
	}
	return out, rows.Err()
}

// CanRetry reports whether Retry may resume the job at its stage.
func (j Job) CanRetry() bool {
	return (j.Status == JobWaiting || j.Status == JobFailed || j.Status == JobCancelled) && j.Stage != StageDone
}

const jobColumns = `j.id, j.project_id, j.spec_id, j.spec_title, j.spec_body, j.spec_test, j.module_key, COALESCE(j.repository_id, 0),
	COALESCE(r.name, ''), COALESCE(j.run_id, 0), j.status, j.stage, j.reason, j.asks, COALESCE(j.next_check_at, ''), j.attempts,
	j.branch, j.worktree, j.base_commit, j.head_commit, j.commits, j.diffstat, j.summary, j.log, j.error, j.cost_usd,
	j.review_rounds, j.reviewed_head, j.publish_confirmed, j.pr_number, j.pr_url, j.pr_state,
	j.ci_head, j.ci_status, j.ci_details, COALESCE(j.ci_since, ''), j.fix_attempts, j.fix_limit, j.conflict_rounds, j.disputed_by,
	COALESCE(j.qa_deployment, 0), j.qa_deploy_head, COALESCE(j.qa_run, 0), j.qa_person_head, j.qa_person_since, j.qa_rounds, j.tested_head, j.test_status,
	j.autotest_head, j.autotest_status,
	j.merge_confirmed_head, j.merge_commit,
	j.created_by, a.name, j.created_at, COALESCE(j.started_at, ''), COALESCE(j.finished_at, '')
	FROM jobs j JOIN actors a ON a.id = j.created_by
	LEFT JOIN repositories r ON r.id = j.repository_id`

func (s *Store) queryJobs(ctx context.Context, where string, args ...any) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.ProjectID, &j.SpecID, &j.SpecTitle, &j.SpecBody, &j.SpecTest, &j.ModuleKey, &j.RepositoryID,
			&j.RepoName, &j.RunID, &j.Status, &j.Stage, &j.Reason, &j.Asks, &j.NextCheckAt, &j.Attempts,
			&j.Branch, &j.Worktree, &j.BaseCommit, &j.HeadCommit, &j.Commits, &j.Diffstat, &j.Summary, &j.Log, &j.Error, &j.CostUSD,
			&j.ReviewRounds, &j.ReviewedHead, &j.PublishConfirmed, &j.PRNumber, &j.PRURL, &j.PRState,
			&j.CIHead, &j.CIStatus, &j.CIDetails, &j.CISince, &j.FixAttempts, &j.FixLimit, &j.ConflictRounds, &j.DisputedBy,
			&j.QADeployment, &j.QADeployHead, &j.QARun, &j.QAPersonHead, &j.QAPersonSince, &j.QARounds, &j.TestedHead, &j.TestStatus,
			&j.AutotestHead, &j.AutotestStatus,
			&j.MergeConfirmedHead, &j.MergeCommit,
			&j.CreatedByID, &j.CreatedBy, &j.CreatedAt, &j.StartedAt, &j.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CreateJob queues a job for an approved spec in one of the project's
// repositories, with a snapshot of the spec's text. It fails with
// ErrModuleBusy if the module has an active job, and with
// ErrProjectStopped in a stopped project.
func (s *Store) CreateJob(ctx context.Context, projectID, specID, repoID, actorID int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var status, moduleKey, title, body, test, implemented string
	if err := tx.QueryRowContext(ctx, `SELECT status, module_key, title, body_md, test_md, COALESCE(implemented_at, '') FROM specs WHERE id = ? AND project_id = ?`,
		specID, projectID).Scan(&status, &moduleKey, &title, &body, &test, &implemented); err != nil {
		return 0, notFound(err)
	}
	if status != SpecApproved {
		return 0, ValidationError("only approved specs can be implemented")
	}
	if implemented != "" {
		return 0, ValidationError("this spec is already implemented")
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM repositories WHERE id = ? AND project_id = ?`,
		repoID, projectID).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, ValidationError("choose one of the project's repositories")
	}
	if err := projectRuns(ctx, tx, projectID); err != nil {
		return 0, err
	}
	if err := moduleFree(ctx, tx, projectID, moduleKey, 0); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO jobs (project_id, spec_id, module_key, repository_id, created_by, spec_title, spec_body, spec_test)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, projectID, specID, moduleKey, repoID, actorID, title, body, test)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := addJobEvent(ctx, tx, id, actorID, StageImplement, "queued", "Queued for the coding agent."); err != nil {
		return 0, err
	}
	return id, committed(ctx, tx, "job.created", projectID, instrument.KV{Key: "job.id", Value: id})
}

// moduleFree fails with ErrModuleBusy if another job (not except) of the
// module is active.
func moduleFree(ctx context.Context, tx *sql.Tx, projectID int64, moduleKey string, except int64) error {
	busy := &ModuleBusyError{}
	err := tx.QueryRowContext(ctx, `SELECT id, spec_title, status, reason FROM jobs WHERE project_id = ? AND module_key = ? AND id != ?
		AND status IN ('queued', 'running', 'waiting') ORDER BY id LIMIT 1`, projectID, moduleKey, except).
		Scan(&busy.JobID, &busy.SpecTitle, &busy.Status, &busy.Reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return busy
}

// Job returns one job of a project.
func (s *Store) Job(ctx context.Context, projectID, id int64) (Job, error) {
	js, err := s.queryJobs(ctx, `WHERE j.project_id = ? AND j.id = ?`, projectID, id)
	if err != nil {
		return Job{}, err
	}
	if len(js) == 0 {
		return Job{}, ErrNotFound
	}
	return js[0], nil
}

// JobByID returns a job of any project.
func (s *Store) JobByID(ctx context.Context, id int64) (Job, error) {
	js, err := s.queryJobs(ctx, `WHERE j.id = ?`, id)
	if err != nil {
		return Job{}, err
	}
	if len(js) == 0 {
		return Job{}, ErrNotFound
	}
	return js[0], nil
}

// Jobs returns a project's jobs, newest first.
func (s *Store) Jobs(ctx context.Context, projectID int64) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.project_id = ? ORDER BY j.id DESC`, projectID)
}

// SpecJobs returns the jobs of one spec, newest first.
func (s *Store) SpecJobs(ctx context.Context, projectID, specID int64) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.project_id = ? AND j.spec_id = ? ORDER BY j.id DESC`, projectID, specID)
}

// DueJobs returns queued jobs of all projects whose next check is due,
// oldest first.
func (s *Store) DueJobs(ctx context.Context, now time.Time) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.status = 'queued' AND (j.next_check_at IS NULL OR j.next_check_at <= ?)
		ORDER BY j.id`, isoTime(now))
}

func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// BeginStep marks a queued job running for one stage step.
func (s *Store) BeginStep(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'running',
		started_at = COALESCE(started_at, `+isoNow+`) WHERE id = ? AND status = 'queued'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("job is no longer queued")
	}
	return nil
}

// StepEnd is how a stage step ended.
type StepEnd struct {
	Status  string    // JobQueued (continue or check later), JobWaiting, JobFailed or JobDone
	Stage   string    // the stage to continue in
	Next    time.Time // for JobQueued: when to check again (zero: now)
	Reason  string    // shown on the job: why it waits or fails, or what it waits for
	Kind    string    // event kind, e.g. advance, back, later, wait, ask (a person's planned step), fail, done
	Message string    // event message; empty records no event
	// Attempts is the stage's new count of transient failures.
	Attempts int
}

// EndStep records the end of a running step, attributed to actorID; the
// event is recorded in the stage the step ran in. If the
// job is no longer running (a person cancelled it meanwhile) nothing changes
// and it returns false.
func (s *Store) EndStep(ctx context.Context, id, actorID int64, e StepEnd) (bool, error) {
	var projectID, specID int64
	if err := s.db.QueryRowContext(ctx, `SELECT project_id, COALESCE(spec_id, 0) FROM jobs WHERE id = ?`, id).Scan(&projectID, &specID); err != nil {
		return false, notFound(err)
	}
	// Read before the transaction: the pool has one connection.
	complete, err := s.ProjectCheckpoint(ctx, projectID, "module_complete")
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var next any
	if e.Status == JobQueued && !e.Next.IsZero() {
		next = isoTime(e.Next)
	}
	var from string
	if err := tx.QueryRowContext(ctx, `SELECT stage FROM jobs WHERE id = ?`, id).Scan(&from); err != nil {
		return false, notFound(err)
	}
	errText := ""
	if e.Status == JobFailed {
		errText = e.Reason
	}
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET status = ?, stage = ?, reason = ?, asks = ?, next_check_at = ?, attempts = ?,
		error = ?, finished_at = CASE WHEN ? IN ('done', 'failed', 'cancelled') THEN `+isoNow+` ELSE NULL END
		WHERE id = ? AND status = 'running'`, e.Status, e.Stage, e.Reason, e.Kind == "ask", next, e.Attempts, errText, e.Status, id)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if e.Status == JobDone {
		// A merged job implements its spec.
		res, err := tx.ExecContext(ctx, `UPDATE specs SET implemented_job = ?, implemented_by = ?, implemented_at = `+isoNow+`
			WHERE id = (SELECT spec_id FROM jobs WHERE id = ? AND merge_commit != '') AND implemented_at IS NULL`,
			id, actorID, id)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n > 0 && complete.IsAuto() {
			if err := completeModule(ctx, tx, projectID, specID, actorID); err != nil {
				return false, err
			}
		}
	}
	if e.Kind == KindNothing {
		// Its spec is settled too, or the next job would take it up again.
		if _, err := tx.ExecContext(ctx, `UPDATE specs SET status = 'rejected', decision_note = ?, decided_by = ?, decided_at = `+isoNow+`,
			version = version + 1, updated_by = ?, updated_at = `+isoNow+`
			WHERE id = ? AND status = 'approved' AND implemented_at IS NULL`, e.Reason, actorID, actorID, specID); err != nil {
			return false, err
		}
		if complete.IsAuto() {
			if err := completeModule(ctx, tx, projectID, specID, actorID); err != nil {
				return false, err
			}
		}
	}
	if e.Message != "" {
		if err := addJobEvent(ctx, tx, id, actorID, from, e.Kind, e.Message); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if e.Kind != "" && e.Kind != "later" { // checking again later is no news
		event(ctx, e.Status == JobFailed, "job."+e.Kind, projectID, instrument.KV{Key: "job.id", Value: id},
			instrument.KV{Key: "stage", Value: from}, instrument.KV{Key: "next_stage", Value: e.Stage}, instrument.KV{Key: "status", Value: e.Status})
	}
	return true, nil
}

// KindNothing is the kind of a step that ended the job because the coding
// agent found nothing to change; the reason starts with NothingPrefix.
const KindNothing = "nothing"

// jobFields are the columns stage steps may set with UpdateJob.
var jobFields = map[string]bool{"run_id": true, "branch": true, "worktree": true, "base_commit": true,
	"head_commit": true, "commits": true, "diffstat": true, "summary": true, "review_rounds": true,
	"reviewed_head": true, "publish_confirmed": true, "pr_number": true, "pr_url": true, "pr_state": true,
	"ci_head": true, "ci_status": true, "ci_details": true, "ci_since": true, "fix_attempts": true,
	"fix_limit": true, "conflict_rounds": true, "disputed_by": true, "merge_confirmed_head": true, "merge_commit": true, "reason": true,
	"qa_deployment": true, "qa_deploy_head": true, "qa_run": true, "qa_person_head": true, "qa_person_since": true, "qa_rounds": true, "tested_head": true, "test_status": true,
	"autotest_head": true, "autotest_status": true}

// JobFields are column values for UpdateJob.
type JobFields map[string]any

// UpdateJob sets fields of a job. Only the columns stage steps own may be
// set.
func (s *Store) UpdateJob(ctx context.Context, id int64, f JobFields) error {
	if len(f) == 0 {
		return nil
	}
	var sets []string
	var args []any
	for k, v := range f {
		if !jobFields[k] {
			return fmt.Errorf("job field %q can't be set", k)
		}
		sets = append(sets, k+" = ?")
		args = append(args, v)
	}
	args = append(args, id)
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	return err
}

// AddJobCost adds an agent run's cost to the job.
func (s *Store) AddJobCost(ctx context.Context, id int64, usd float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET cost_usd = cost_usd + ? WHERE id = ?`, usd, id)
	return err
}

// SetJobWorkspace records where a job works.
func (s *Store) SetJobWorkspace(ctx context.Context, id int64, branch, worktree, base string) error {
	return s.UpdateJob(ctx, id, JobFields{"branch": branch, "worktree": worktree, "base_commit": base})
}

// AppendJobLog adds lines to a job's progress log.
func (s *Store) AppendJobLog(ctx context.Context, id int64, text string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET log = log || ? WHERE id = ?`, text, id)
	return err
}

// CancelJob marks a queued, running or waiting job cancelled. It reports
// whether the job was active.
func (s *Store) CancelJob(ctx context.Context, projectID, id, actorID int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var stage string
	if err := tx.QueryRowContext(ctx, `SELECT stage FROM jobs WHERE project_id = ? AND id = ?`, projectID, id).Scan(&stage); err != nil {
		return false, notFound(err)
	}
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'cancelled', reason = '', finished_at = `+isoNow+`
		WHERE project_id = ? AND id = ? AND status IN ('queued', 'running', 'waiting')`, projectID, id)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if err := addJobEvent(ctx, tx, id, actorID, stage, "cancel", "Cancelled."); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ResumeJob queues a waiting, failed or cancelled job again, in stage (empty:
// its current stage), after setting fields. A queued job becomes due now. It refuses if another job of the
// module became active meanwhile. message is recorded as an action of
// actorID.
func (s *Store) ResumeJob(ctx context.Context, projectID, id, actorID int64, stage string, f JobFields, message string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status, cur, moduleKey string
	if err := tx.QueryRowContext(ctx, `SELECT status, stage, module_key FROM jobs WHERE project_id = ? AND id = ?`,
		projectID, id).Scan(&status, &cur, &moduleKey); err != nil {
		return notFound(err)
	}
	if status != JobQueued && status != JobWaiting && status != JobFailed && status != JobCancelled {
		return ValidationError("a running or finished job can't be resumed")
	}
	if stage == "" {
		stage = cur
	}
	if status == JobFailed || status == JobCancelled { // it had ended: this starts it anew
		if err := projectRuns(ctx, tx, projectID); err != nil {
			return err
		}
	}
	if err := moduleFree(ctx, tx, projectID, moduleKey, id); err != nil {
		return err
	}
	sets := []string{"status = 'queued'", "stage = ?", "reason = ''", "error = ''", "next_check_at = NULL",
		"attempts = 0", "finished_at = NULL"}
	args := []any{stage}
	for k, v := range f {
		if !jobFields[k] {
			return fmt.Errorf("job field %q can't be set", k)
		}
		sets = append(sets, k+" = ?")
		args = append(args, v)
	}
	args = append(args, id)
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
		return err
	}
	if err := addJobEvent(ctx, tx, id, actorID, stage, "action", message); err != nil {
		return err
	}
	return tx.Commit()
}

// RequeueRunningJobs queues jobs left running by a previous server process
// again at their stage; stage steps are safe to repeat. Call once at
// startup.
func (s *Store) RequeueRunningJobs(ctx context.Context, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_events (job_id, actor_id, stage, kind, message)
		SELECT id, ?, stage, 'restart', 'The server restarted during this step; it runs again.'
		FROM jobs WHERE status = 'running'`, actorID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'queued', next_check_at = NULL WHERE status = 'running'`); err != nil {
		return err
	}
	return tx.Commit()
}

// JobEvent is one entry of a job's history.
type JobEvent struct {
	Actor     string
	Stage     string
	Kind      string
	Message   string
	CreatedAt string
}

func addJobEvent(ctx context.Context, tx *sql.Tx, jobID, actorID int64, stage, kind, msg string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO job_events (job_id, actor_id, stage, kind, message) VALUES (?, ?, ?, ?, ?)`,
		jobID, actorID, stage, kind, msg)
	return err
}

// AddJobEvent records something that happened to a job.
func (s *Store) AddJobEvent(ctx context.Context, jobID, actorID int64, stage, kind, msg string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO job_events (job_id, actor_id, stage, kind, message) VALUES (?, ?, ?, ?, ?)`,
		jobID, actorID, stage, kind, msg)
	return err
}

// JobEvents returns a job's history, oldest first.
func (s *Store) JobEvents(ctx context.Context, jobID int64) ([]JobEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.name, e.stage, e.kind, e.message, e.created_at
		FROM job_events e JOIN actors a ON a.id = e.actor_id WHERE e.job_id = ? ORDER BY e.id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobEvent
	for rows.Next() {
		var e JobEvent
		if err := rows.Scan(&e.Actor, &e.Stage, &e.Kind, &e.Message, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Feedback is input for the coding agent's next attempt.
type Feedback struct {
	ID        int64
	Source    string // review, tests, ci, qa, conflict, pr, human
	Body      string
	CreatedAt string
	Consumed  bool
}

// AddFeedback stores feedback for a job's next coding attempt.
func (s *Store) AddFeedback(ctx context.Context, jobID int64, source, body string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO job_feedback (job_id, source, body) VALUES (?, ?, ?)`, jobID, source, body)
	return err
}

// JobFeedback returns a job's feedback, oldest first; pending only returns
// what no attempt has used yet.
func (s *Store) JobFeedback(ctx context.Context, jobID int64, pending bool) ([]Feedback, error) {
	q := `SELECT id, source, body, created_at, consumed_at IS NOT NULL FROM job_feedback WHERE job_id = ?`
	if pending {
		q += ` AND consumed_at IS NULL`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feedback
	for rows.Next() {
		var f Feedback
		if err := rows.Scan(&f.ID, &f.Source, &f.Body, &f.CreatedAt, &f.Consumed); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ConsumeFeedback marks feedback as used by an attempt.
func (s *Store) ConsumeFeedback(ctx context.Context, ids []int64) error {
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `UPDATE job_feedback SET consumed_at = `+isoNow+` WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

// Review verdicts.
const (
	VerdictApprove = "approve"
	VerdictChanges = "changes_requested"
)

// Finding is one problem a review found.
type Finding struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text"`
}

// JobReview is the review agent's verdict on one head commit of a job.
type JobReview struct {
	ID        int64
	JobID     int64
	RunID     int64
	Head      string
	Verdict   string
	Summary   string
	Findings  []Finding
	CreatedAt string
}

// AddReview stores a review.
func (s *Store) AddReview(ctx context.Context, r JobReview) error {
	findings, err := jsonText(r.Findings)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO job_reviews (job_id, run_id, head, verdict, summary, findings_json)
		VALUES (?, ?, ?, ?, ?, ?)`, r.JobID, nullID(r.RunID), r.Head, r.Verdict, r.Summary, findings)
	return err
}

// JobReviews returns a job's reviews, oldest first.
func (s *Store) JobReviews(ctx context.Context, jobID int64) ([]JobReview, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, job_id, COALESCE(run_id, 0), head, verdict, summary, findings_json, created_at
		FROM job_reviews WHERE job_id = ? ORDER BY id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobReview
	for rows.Next() {
		var r JobReview
		var findings string
		if err := rows.Scan(&r.ID, &r.JobID, &r.RunID, &r.Head, &r.Verdict, &r.Summary, &findings, &r.CreatedAt); err != nil {
			return nil, err
		}
		if err := parseJSONText(findings, &r.Findings); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
