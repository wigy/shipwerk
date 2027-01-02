// Package orchestrator carries jobs through the coding pipeline, in
// deterministic Go rather than as an agent. A job implements one approved
// spec and moves through stages:
//
//	implement → test → review → publish → ci → qa → merge → done
//
// Each stage is a handler that does one step and returns an outcome:
// advance to the next stage, go back to an earlier one (with feedback for
// the coding agent), check again later, wait for a person, fail, or finish.
// Handlers must be safe to run again: after a restart, steps that were
// running run again. Waiting for something outside (an agent slot, CI) never
// holds a goroutine: the job is queued with a time for its next check.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/browser"
	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// Agent keys in the agents table.
const (
	AgentKey    = "coder"    // implements specs
	ReviewerKey = "reviewer" // reviews the coder's changes
)

// AllowedTools are the Claude Code tools a coding agent may use; any other
// tool is refused (permission mode dontAsk).
const AllowedTools = "Read,Edit,Write,Glob,Grep,Bash,TodoWrite"

// ReviewTools let the review agent read the worktree and its history, but
// not change anything.
const ReviewTools = "Read,Glob,Grep,Bash(git diff:*),Bash(git log:*),Bash(git show:*),Bash(git status:*)"

// Pipeline limits.
const (
	MaxTransient      = 10               // transient failures (e.g. GitHub 5xx) before waiting for a person
	MaxReviewDiff     = 400 << 10        // bytes of diff the review agent may get
	CIPollInterval    = 30 * time.Second // between CI checks
	NoCIAfter         = 5 * time.Minute  // no workflow run for the head by then: ask a person
	CITimeout         = time.Hour        // CI still pending by then: ask a person
	AgentRetryDelay   = 20 * time.Second // when the agent is busy or stopped
	MaxLogTail        = 6 << 10          // bytes of each failed CI job log given to the coder
	MaxCIFeedback     = 24 << 10         // bytes of CI feedback in total
	MaxPRBodySpecPart = 50000            // characters of the spec in a pull request body
)

// Orchestrator starts and tracks jobs.
type Orchestrator struct {
	store *store.Store
	runs  *runctl.Controller
	// GitHub opens pull requests, reads CI and merges.
	GitHub github.Client
	// QA deploys heads for testing and runs the QA agent (nil: the qa
	// stage waits for a person).
	QA QA
	// Checkouts makes the repositories' checkouts (nil: they must have one).
	Checkouts *checkout.Checkouts
	// Browser, if set, lets the coding agent look at the pages it changes.
	Browser *browser.Browser
	// WorktreeRoot holds the job worktrees: <root>/p<project>-<repo>/job-<id>.
	WorktreeRoot string
	// Claude is the Claude Code CLI binary.
	Claude string
	// Timeout bounds one step (e.g. one coding agent run).
	Timeout time.Duration
	// MaxSteps bounds the steps running at once, all jobs. Agents have their
	// own limit (max_parallel).
	MaxSteps int
	// Now is the clock (tests replace it).
	Now func() time.Time

	mu       sync.Mutex // serializes Dispatch and guards cancels, stopping
	cancels  map[int64]context.CancelFunc
	stopping bool
	wg       sync.WaitGroup
}

func New(st *store.Store, runs *runctl.Controller, worktreeRoot string) *Orchestrator {
	o := &Orchestrator{store: st, runs: runs, GitHub: github.CLI{}, WorktreeRoot: worktreeRoot,
		Claude: "claude", Timeout: time.Hour, MaxSteps: 4, Now: time.Now,
		cancels: map[int64]context.CancelFunc{}}
	runs.OnAgentStarted(func() { o.Dispatch(context.Background()) })
	return o
}

// Start dispatches due jobs now and then every interval (for jobs that
// check again later), looks for comments on pull requests and keeps changes
// up for people to test (PlaceForPeople), until ctx ends.
func (o *Orchestrator) Start(ctx context.Context, interval time.Duration) {
	o.Dispatch(ctx)
	go o.watchComments(ctx, CommentInterval)
	go o.watchPlaces(ctx, PlaceInterval)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				o.Dispatch(ctx)
			}
		}
	}()
}

// Wait blocks until all started steps have finished (used by tests).
func (o *Orchestrator) Wait() { o.wg.Wait() }

// Dispatch starts a step for each due queued job, oldest first, while fewer
// than MaxSteps run. Before that it queues the specs whose turn it is
// (startNext). Call it after queueing or resuming a job; steps call it
// when they end.
func (o *Orchestrator) Dispatch(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopping {
		return
	}
	o.startNext(ctx)
	jobs, err := o.store.DueJobs(ctx, o.Now())
	if err != nil {
		log.Printf("orchestrator: %v", err)
		return
	}
	for _, j := range jobs {
		if len(o.cancels) >= o.MaxSteps {
			return
		}
		if _, busy := o.cancels[j.ID]; busy {
			continue
		}
		if err := o.store.BeginStep(ctx, j.ID); err != nil {
			continue
		}
		stepCtx, cancel := context.WithTimeout(context.Background(), o.Timeout)
		o.cancels[j.ID] = cancel
		o.wg.Add(1)
		go func() {
			defer o.wg.Done()
			o.step(stepCtx, j.ID)
			cancel()
			o.mu.Lock()
			delete(o.cancels, j.ID)
			o.mu.Unlock()
			o.Dispatch(context.Background())
		}()
	}
}

// startNext queues each module's next approved spec in the projects whose
// start_coding checkpoint is automatic, in the project's first repository:
// when the module's previous job was merged, and whatever was left waiting,
// for example by a restart.
func (o *Orchestrator) startNext(ctx context.Context) {
	specs, err := o.store.NextSpecs(ctx)
	if err != nil {
		log.Printf("orchestrator: next specs: %v", err)
		return
	}
	repo := map[int64]int64{} // by project; 0: nothing starts there
	for _, sp := range specs {
		repoID, seen := repo[sp.ProjectID]
		if !seen {
			cp, err := o.store.ProjectCheckpoint(ctx, sp.ProjectID, "start_coding")
			if err == nil && cp.IsAuto() {
				if repos, err := o.store.Repositories(ctx, sp.ProjectID); err == nil && len(repos) > 0 {
					repoID = repos[0].ID
				}
			}
			repo[sp.ProjectID] = repoID
		}
		if repoID == 0 {
			continue
		}
		// Jobs started earlier in this loop count towards the project's limit.
		if why, err := o.store.WaitsFor(ctx, sp); err != nil || why != "" {
			continue
		}
		_, err := o.store.CreateJob(ctx, sp.ProjectID, sp.ID, repoID, o.systemActor(ctx))
		if err != nil && !errors.Is(err, store.ErrModuleBusy) {
			log.Printf("orchestrator: starting spec %d (project %d): %v", sp.ID, sp.ProjectID, err)
		}
	}
}

// Shutdown interrupts running steps, which are queued again to run after
// the next start, and waits for them to record that, at most until ctx
// ends.
func (o *Orchestrator) Shutdown(ctx context.Context) {
	o.mu.Lock()
	o.stopping = true
	for _, cancel := range o.cancels {
		cancel()
	}
	o.mu.Unlock()
	done := make(chan struct{})
	go func() { o.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (o *Orchestrator) isStopping() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stopping
}

// Cancel stops an active job, including the step running for it.
func (o *Orchestrator) Cancel(ctx context.Context, projectID, jobID, actorID int64) (bool, error) {
	ok, err := o.store.CancelJob(ctx, projectID, jobID, actorID)
	if err != nil || !ok {
		return ok, err
	}
	o.mu.Lock()
	if cancel := o.cancels[jobID]; cancel != nil {
		cancel()
	}
	o.mu.Unlock()
	return true, nil
}

// outcome is how a step ended.
type outcome struct {
	status   string // store.JobQueued, JobWaiting, JobFailed or JobDone
	stage    string
	delay    time.Duration
	reason   string
	kind     string
	message  string
	attempts int
	actorID  int64 // who caused it; 0 means the engine
}

func advance(j store.Job, msg string) outcome {
	return outcome{status: store.JobQueued, stage: store.NextStage(j.Stage), kind: "advance", message: msg}
}

func back(stage, msg string) outcome {
	return outcome{status: store.JobQueued, stage: stage, kind: "back", message: msg}
}

// later checks the same stage again after d; reason says what it waits for.
func later(j store.Job, d time.Duration, reason string) outcome {
	return outcome{status: store.JobQueued, stage: j.Stage, delay: d, reason: reason, kind: "later", attempts: j.Attempts}
}

func wait(j store.Job, reason string) outcome {
	return outcome{status: store.JobWaiting, stage: j.Stage, reason: reason, kind: "wait", message: reason}
}

// ask waits for a person's planned step (confirm, review, deploy, test),
// not for one to fix a problem: pages show it as a request, not a warning.
func ask(j store.Job, reason string) outcome {
	o := wait(j, reason)
	o.kind = "ask"
	return o
}

func fail(j store.Job, reason string) outcome {
	return outcome{status: store.JobFailed, stage: j.Stage, reason: reason, kind: "fail", message: reason}
}

// nothing ends a job whose spec asks for what is there already.
func nothing(j store.Job, why string) outcome {
	reason := store.NothingPrefix + why
	return outcome{status: store.JobCancelled, stage: j.Stage, reason: reason, kind: store.KindNothing, message: reason}
}

func done(msg string) outcome {
	return outcome{status: store.JobDone, stage: store.StageDone, kind: "done", message: msg}
}

// transient retries a step that failed for a reason that may pass (GitHub
// rate limits, network), with growing delays, and waits for a person after
// MaxTransient failures in a row.
func transient(j store.Job, what string, err error) outcome {
	if j.Attempts+1 >= MaxTransient {
		return wait(j, fmt.Sprintf("%s failed %d times in a row: %v", what, j.Attempts+1, err))
	}
	o := later(j, time.Duration(j.Attempts+1)*30*time.Second, fmt.Sprintf("%s failed, retrying: %v", what, err))
	o.attempts = j.Attempts + 1
	return o
}

// handler returns the step of a stage.
func (o *Orchestrator) handler(stage string) func(context.Context, *step) outcome {
	switch stage {
	case store.StageImplement:
		return o.implement
	case store.StageTest:
		return o.test
	case store.StageReview:
		return o.review
	case store.StagePublish:
		return o.publish
	case store.StageCI:
		return o.ci
	case store.StageQA:
		return o.qa
	case store.StageMerge:
		return o.merge
	}
	return nil
}

// step runs one stage step of a job that BeginStep marked running.
func (o *Orchestrator) step(ctx context.Context, jobID int64) {
	bg := context.Background()
	j, err := o.store.JobByID(bg, jobID)
	if err != nil {
		log.Printf("orchestrator: job %d: %v", jobID, err)
		return
	}
	s := &step{o: o, j: j}
	var out outcome
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("orchestrator: job %d panicked: %v\n%s", jobID, r, debug.Stack())
				out = fail(j, fmt.Sprintf("internal error in stage %s: %v", j.Stage, r))
			}
		}()
		h := o.handler(j.Stage)
		if h == nil {
			out = fail(j, "no handler for stage "+j.Stage)
			return
		}
		if out = s.load(ctx); out.status != "" {
			return
		}
		out = h(ctx, s)
	}()
	if ctx.Err() != nil {
		switch {
		case o.isStopping():
			out = later(j, 0, "")
			out.kind, out.message = "restart", "The server stopped during this step; it runs again after the next start."
		case ctx.Err() == context.DeadlineExceeded:
			out = fail(j, fmt.Sprintf("stage %s timed out after %s", j.Stage, o.Timeout))
		default:
			// Cancelled by a person: the job is cancelled already, or its
			// agent run was stopped, which cancels the job here.
			o.store.CancelJob(bg, j.ProjectID, j.ID, o.systemActor(bg))
			return
		}
	}
	if out.actorID == 0 {
		out.actorID = o.systemActor(bg)
	}
	end := store.StepEnd{Status: out.status, Stage: out.stage, Reason: out.reason,
		Kind: out.kind, Message: out.message, Attempts: out.attempts}
	if out.delay > 0 {
		end.Next = o.Now().Add(out.delay)
	}
	if out.stage != j.Stage {
		end.Attempts = 0
	}
	if _, err := o.store.EndStep(bg, j.ID, out.actorID, end); err != nil {
		log.Printf("orchestrator: job %d: %v", j.ID, err)
	}
	if out.message != "" {
		s.logf("%s: %s", out.kind, out.message)
	}
}

// systemActor is the actor of automatic steps no agent did.
func (o *Orchestrator) systemActor(ctx context.Context) int64 {
	a, err := o.store.ActorByName(ctx, "shipwerk")
	if err != nil {
		log.Printf("orchestrator: system actor: %v", err)
		return 1
	}
	return a.ID
}

// Actions people take on a job.
const (
	ActRetry          = "retry"           // run the current stage again
	ActAcceptReview   = "accept_review"   // continue after the review, whatever its verdict
	ActSendBack       = "send_back"       // back to the coding agent with a note
	ActKeepWork       = "keep_work"       // the coding agent had nothing to change: test what is committed
	ActConfirmPublish = "confirm_publish" // push and open the pull request
	ActSkipTests      = "skip_tests"      // continue without automated tests
	ActSkipCI         = "skip_ci"         // continue without CI
	ActConfirmMerge   = "confirm_merge"   // merge the pull request
	ActDeployTest     = "deploy_test"     // deploy the head to the test server
	ActAcceptTest     = "accept_test"     // a person tested the deployed head: it works
	ActDeclineTest    = "decline_test"    // it doesn't: back to the coding agent with a comment
	ActSkipTest       = "skip_test"       // continue without testing
)

// Actions lists what a person may do with the job now, besides Cancel.
func Actions(j store.Job, hasReview bool) []string {
	var out []string
	if j.Status == store.JobWaiting {
		switch j.Stage {
		case store.StageImplement:
			if j.Commits > 0 && j.HeadCommit != "" {
				out = append(out, ActKeepWork)
			}
			out = append(out, ActSendBack)
		case store.StageTest:
			out = append(out, ActSkipTests, ActSendBack)
		case store.StageReview:
			// A person may accept the change whatever the review said, also
			// when they review it themselves or the agent couldn't.
			out = append(out, ActAcceptReview, ActSendBack)
		case store.StagePublish:
			if !j.PublishConfirmed && j.PRNumber == 0 {
				out = append(out, ActConfirmPublish)
			}
		case store.StageCI:
			if j.DisputedBy == disputeRerun {
				out = append(out, ActSendBack)
			}
			out = append(out, ActSkipCI)
		case store.StageQA:
			out = append(out, ActDeployTest)
			if j.QADeployment != 0 {
				out = append(out, ActAcceptTest, ActDeclineTest)
			}
			out = append(out, ActSkipTest)
		case store.StageMerge:
			if j.MergeConfirmedHead != j.HeadCommit {
				out = append(out, ActConfirmMerge)
			}
		}
	}
	if j.Status == store.JobQueued && j.Stage == store.StageQA && j.QADeployHead != j.HeadCommit {
		// Waiting for its turn on the test server: a person may take it.
		out = append(out, ActDeployTest)
	}
	if j.CanRetry() {
		out = append(out, ActRetry)
	}
	return out
}

// Act applies a person's action to a job and queues it.
func (o *Orchestrator) Act(ctx context.Context, projectID, jobID, actorID int64, action, note string) error {
	j, err := o.store.Job(ctx, projectID, jobID)
	if err != nil {
		return err
	}
	reviews, err := o.store.JobReviews(ctx, j.ID)
	if err != nil {
		return err
	}
	review, hasReview := latestReview(reviews, j.HeadCommit)
	allowed := false
	for _, a := range Actions(j, hasReview) {
		allowed = allowed || a == action
	}
	if !allowed {
		return store.ValidationError("that action isn't possible for this job now")
	}
	var stage, msg string
	f := store.JobFields{}
	switch action {
	case ActRetry:
		msg = "Retry."
		if j.Stage == store.StageQA {
			f["qa_run"], f["qa_person_head"] = nil, "" // the QA agent tests again
			if dep, err := o.store.Deployment(ctx, projectID, j.QADeployment); err == nil {
				runs, err := o.serverRuns(ctx, dep)
				if err != nil {
					return err
				}
				job, err := o.store.QAHolder(ctx, projectID, dep.Env)
				if err != nil {
					return err
				}
				item, err := o.store.QAItemHolder(ctx, projectID, dep.Env)
				if err != nil {
					return err
				}
				held := (job != 0 && job != j.ID) || item != 0
				if runs && !(held && dep.ForPerson != store.ForTest) {
					// It is there still: tested where it is.
					if err := o.store.SetForPerson(ctx, dep.ID, store.ForTest); err != nil {
						return err
					}
				} else {
					f["qa_deploy_head"], f["qa_deployment"] = j.HeadCommit, nil
					msg = "Retry: deploy again."
					if held { // another's test there goes on: wait for a turn
						f["qa_deploy_head"] = ""
					}
				}
			}
		}
		if j.Stage == store.StageCI {
			f["ci_since"] = isoTime(o.Now()) // wait for CI afresh
			if j.DisputedBy == disputeRerun {
				f["disputed_by"] = disputeCI
			}
		}
		if j.Stage == store.StageReview {
			f["review_rounds"] = 0 // the review agent gets its rounds again
		}
		if j.Stage == store.StageCI || j.Stage == store.StageQA || j.Stage == store.StageMerge {
			f["conflict_rounds"] = 0 // the coding agent gets MaxConflictRounds again
		}
		if (j.Stage == store.StageCI || j.Stage == store.StageTest) && j.FixAttempts >= j.FixLimit && j.DisputedBy == "" {
			f["fix_limit"] = j.FixAttempts + 1
			msg = "Retry, allowing one more automatic fix."
		}
	case ActAcceptReview:
		stage, f["reviewed_head"] = store.StagePublish, j.HeadCommit
		msg = "Accepted the review."
		if !hasReview {
			msg = "Reviewed and accepted the change."
		} else if review.Verdict == store.VerdictChanges {
			msg = "Accepted the change despite the review's findings."
		}
	case ActSendBack:
		body := note
		if hasReview && j.Stage == store.StageReview {
			body = reviewFeedback(review) + "\n\n" + note
		}
		if body == "" {
			return store.ValidationError("say what the coding agent should change")
		}
		if err := o.store.AddFeedback(ctx, j.ID, "human", body); err != nil {
			return err
		}
		f["review_rounds"] = 0
		stage, msg = store.StageImplement, "Sent back to the coding agent."
		if note != "" {
			msg += " Note: " + note
		}
	case ActKeepWork:
		// The feedback is settled: a person says the commits stand. The tests
		// run again, as what failed may not have been the code.
		pending, err := o.store.JobFeedback(ctx, j.ID, true)
		if err != nil {
			return err
		}
		if err := o.store.ConsumeFeedback(ctx, feedbackIDs(pending)); err != nil {
			return err
		}
		by, err := o.disputed(ctx, j.ID, pending)
		if err != nil {
			return err
		}
		if by == disputeQA {
			f["disputed_by"] = by // the QA agent gets the explanation
		}
		stage, msg = store.StageTest, "Continue with the work as it is, "+short(j.HeadCommit)+"."
		if hasReview && review.Verdict == store.VerdictChanges {
			f["reviewed_head"] = j.HeadCommit
			msg += " Accepted despite the review's findings."
		}
		if note != "" {
			msg += " Note: " + note
		}
	case ActConfirmPublish:
		f["publish_confirmed"] = 1
		msg = "Confirmed: push the branch and open a pull request."
	case ActSkipTests:
		stage, f["autotest_head"], f["autotest_status"] = store.StageReview, j.HeadCommit, store.AutotestSkipped
		msg = "Continue without automated tests."
		if note != "" {
			msg += " Note: " + note
		}
	case ActSkipCI:
		stage, f["ci_head"], f["ci_status"] = store.StageQA, j.HeadCommit, "skipped"
		msg = "Continue without CI."
	case ActDeployTest:
		f["qa_deploy_head"], f["qa_deployment"], f["qa_run"] = j.HeadCommit, nil, nil
		msg = "Deploy " + short(j.HeadCommit) + " for testing."
		// Up already, or on its way, for a person: it goes on, and stays.
		if dep, err := o.store.Deployment(ctx, projectID, j.QADeployment); err == nil && j.QAPersonHead == j.HeadCommit && dep.Commit == j.HeadCommit &&
			dep.ForPerson == store.ForPersonKept && (dep.Up() || dep.Status == store.DeployRunning) {
			if err := o.store.SetForPerson(ctx, dep.ID, store.ForPersonAsks); err != nil {
				return err
			}
			delete(f, "qa_deployment")
			msg = "Keep " + short(j.HeadCommit) + " up for testing."
		}
	case ActAcceptTest, ActDeclineTest:
		dep, err := o.store.Deployment(ctx, projectID, j.QADeployment)
		if err != nil {
			return err
		}
		if action == ActAcceptTest {
			runs, err := o.serverRuns(ctx, dep)
			if err != nil {
				return err
			}
			if dep.Commit != j.HeadCommit || !dep.Up() || !runs {
				return store.ValidationError("the test server doesn't run this change now: deploy it, test it, then accept it")
			}
			stage, f["tested_head"], f["test_status"] = store.StageMerge, j.HeadCommit, store.TestPassed
			msg = "Tested " + short(j.HeadCommit) + ": accepted."
		} else {
			if strings.TrimSpace(note) == "" {
				return store.ValidationError("say what failed, for the coding agent")
			}
			if err := o.store.AddFeedback(ctx, j.ID, "qa", declineFeedback(j, dep, note)); err != nil {
				return err
			}
			stage, msg = store.StageImplement, "Tested "+short(j.HeadCommit)+": declined."
			f["qa_deployment"] = nil
		}
		if note != "" {
			msg += " " + strings.TrimSpace(note)
		}
		if err := o.store.AddJobTest(ctx, store.JobTest{JobID: j.ID, Head: j.HeadCommit, Passed: action == ActAcceptTest,
			Comment: strings.TrimSpace(note), DeploymentID: dep.ID}, actorID); err != nil {
			return err
		}
	case ActSkipTest:
		stage, f["tested_head"], f["test_status"] = store.StageMerge, j.HeadCommit, store.TestSkipped
		msg = "Continue without testing."
		if note != "" {
			msg += " Note: " + note
		}
	case ActConfirmMerge:
		f["merge_confirmed_head"] = j.HeadCommit
		msg = "Confirmed the merge."
	}
	if err := o.store.ResumeJob(ctx, projectID, jobID, actorID, stage, f, msg); err != nil {
		return err
	}
	o.Dispatch(context.Background())
	return nil
}

// serverRuns tells whether dep is what a tester finds on the server: a QA
// Runner gives each deployment its own address, another server runs only the
// latest.
func (o *Orchestrator) serverRuns(ctx context.Context, dep store.Deployment) (bool, error) {
	if dep.RunnerAPI != "" {
		return dep.Up(), nil
	}
	latest, err := o.store.LatestDeployment(ctx, dep.ProjectID, dep.Env)
	return err == nil && dep.Status != store.DeployFailed && dep.Ended == "" && latest.ID == dep.ID, err
}

func latestReview(reviews []store.JobReview, head string) (store.JobReview, bool) {
	for i := len(reviews) - 1; i >= 0; i-- {
		if reviews[i].Head == head {
			return reviews[i], true
		}
	}
	return store.JobReview{}, false
}

func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02T15:04:05.000Z", s)
	return t, err == nil
}
