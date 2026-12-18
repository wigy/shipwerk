package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
)

// model is a fake spec writer agent: it replies with the next queued reply
// and records the prompts.
type model struct {
	mu      sync.Mutex
	replies []string
	prompts []string
}

func (m *model) RunAgent(ctx context.Context, agent store.Agent, dir, system, tools, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var res orchestrator.AgentResult
	res.Result = `{"specs":[],"questions":[]}`
	if len(m.replies) > 0 {
		res.Result, m.replies = m.replies[0], m.replies[1:]
	}
	m.prompts = append(m.prompts, prompt)
	return res, nil
}

func (m *model) lastPrompt() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.prompts) == 0 {
		return ""
	}
	return m.prompts[len(m.prompts)-1]
}

const twoSpecs = `{"specs":[{"title":"Schema","summary":"s","plan":"Add the table.\n\n## Automated tests\n\nA store test."},{"title":"Page","summary":"p","plan":"Add the page.\n\n## Automated tests\n\nA page test."}]}`

func specsEnv(t *testing.T, replies ...string) (env, *model) {
	e := setup(t)
	m := &model{replies: replies}
	runs := runctl.New(e.st)
	l := &specwriter.Launcher{Store: e.st, Runs: runs, Runner: m}
	e.svc.Register(StageSpecs, SpecsStage{Store: e.st, Writer: l})
	return e, m
}

// settle ticks until the item leaves running or the deadline passes.
func (e env) settle(t *testing.T, id int64) store.WorkItem {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		e.svc.Tick(context.Background())
		w := e.item(t, id)
		if w.State != store.WorkRunning && w.State != store.WorkReady || time.Now().After(deadline) {
			return w
		}
		if w.State == store.WorkRunning && e.svc.Manual(w.Stage) {
			return w
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// runningIn ticks until the item runs in stage (or ends up elsewhere).
func (e env) runningIn(t *testing.T, id int64, stage string) store.WorkItem {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		e.svc.Tick(context.Background())
		w := e.item(t, id)
		if w.Stage == stage && w.State == store.WorkRunning {
			return w
		}
		if w.State != store.WorkRunning && w.State != store.WorkReady || time.Now().After(deadline) {
			t.Fatalf("item at %s/%s (%s), want running in %s", w.Stage, w.State, w.Message, stage)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSpecsStageFeature(t *testing.T) {
	e, m := specsEnv(t, twoSpecs, `{"specs":[{"title":"Smaller","plan":"Do less.\n\n## Automated tests\n\nOne test."}]}`)
	ctx := context.Background()
	id, err := e.svc.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkFeature, Title: "Export",
		DescriptionMD: "Export the plan as CSV."}, true, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := e.settle(t, id)
	is(t, w, StageSpecs, store.WorkApproval)
	if w.Message != "Wrote 2 spec(s)." {
		t.Errorf("message %q", w.Message)
	}
	if p := m.lastPrompt(); !strings.Contains(p, "# Feature to implement: Export") || !strings.Contains(p, "Export the plan as CSV.") {
		t.Errorf("prompt:\n%s", p)
	}
	specs, _ := e.st.WorkItemSpecs(ctx, 1, id)
	if len(specs) != 2 || specs[0].Title != "Schema" || specs[0].Status != store.SpecWaiting || specs[0].ModuleKey != "item-1" {
		t.Fatalf("specs %+v", specs)
	}
	// The spec writer's actor is credited with the outcome.
	hist, _ := e.st.WorkTransitions(ctx, id)
	if last := hist[len(hist)-1]; last.Actor != "spec-writer" {
		t.Errorf("succeed by %s", last.Actor)
	}

	// Rejecting the stage rejects the specs and passes the comment on.
	e.apply(t, id, EvReject, "Too big for one item")
	w = e.settle(t, id)
	is(t, w, StageSpecs, store.WorkApproval)
	if p := m.lastPrompt(); !strings.Contains(p, "Too big for one item") || !strings.Contains(p, "Schema (rejected)") {
		t.Errorf("second prompt lacks the rejection:\n%s", p)
	}
	specs, _ = e.st.WorkItemSpecs(ctx, 1, id)
	if len(specs) != 3 || specs[0].Status != store.SpecRejected || specs[2].Status != store.SpecWaiting {
		t.Fatalf("after reject %+v", specs)
	}
	e.apply(t, id, EvApprove, "")
	specs, _ = e.st.WorkItemSpecs(ctx, 1, id)
	if specs[2].Status != store.SpecApproved || specs[2].DecidedBy != "wigy" {
		t.Fatalf("approval didn't approve the specs: %+v", specs[2])
	}
}

func TestSpecsStageBugAutoApproves(t *testing.T) {
	e, m := specsEnv(t, twoSpecs)
	id := e.create(t, store.WorkBug, true)
	w := e.settle(t, id)
	is(t, w, StageCoding, store.WorkRunning) // coding is manual in this test
	specs, _ := e.st.WorkItemSpecs(context.Background(), 1, id)
	if specs[0].Status != store.SpecApproved || !strings.Contains(specs[0].DecisionNote, "bug") {
		t.Fatalf("bug spec %+v", specs[0])
	}
	if !strings.Contains(m.lastPrompt(), "# Bug to fix: Item") {
		t.Error("bug prompt")
	}
}

func TestSpecsStageQuestionsOnly(t *testing.T) {
	e, _ := specsEnv(t, `{"specs":[],"questions":[{"question":"Which format?","reason":"r"}]}`)
	id := e.create(t, store.WorkFeature, true)
	w := e.settle(t, id)
	if w.State != store.WorkFailed || !strings.Contains(w.Message, "asked questions") {
		t.Fatalf("%s %q", w.State, w.Message)
	}
	qs, _ := e.st.SourceQuestions(context.Background(), 1, store.TopicSpecs, store.SourceWorkItem, "1")
	if len(qs) != 1 {
		t.Fatalf("%d questions", len(qs))
	}
}

func TestSpecsStageProviderError(t *testing.T) {
	e := setup(t)
	l := &specwriter.Launcher{Store: e.st, Runs: runctl.New(e.st)} // no runner
	e.svc.Register(StageSpecs, SpecsStage{Store: e.st, Writer: l})
	id := e.create(t, store.WorkFeature, true)
	w := e.settle(t, id)
	if w.State != store.WorkFailed || !strings.Contains(w.Message, "can't run workspace agents") {
		t.Fatalf("%s %q", w.State, w.Message)
	}
}

// After a restart the interrupted run is written again, once.
func TestSpecsStageInterrupted(t *testing.T) {
	e, m := specsEnv(t)
	ctx := context.Background()
	id := e.create(t, store.WorkFeature, true)
	agent, _ := e.st.Agent(ctx, specwriter.AgentKey)
	run, err := e.st.StartRun(ctx, 1, agent, 0, e.wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Tick(ctx) // dispatch: the writer is busy for module 0, so later
	if w := e.item(t, id); !strings.Contains(w.Message, "already writing") {
		t.Fatalf("busy: %q", w.Message)
	}
	runs, _ := e.st.WorkRuns(ctx, id)
	e.st.SetWorkRunProgress(ctx, runs[0].ID, "1", "", "")
	if run != 1 {
		t.Fatalf("run %d", run)
	}
	e.st.FailStaleRuns(ctx) // the restart
	m.replies = []string{twoSpecs}
	w := e.settle(t, id)
	is(t, w, StageSpecs, store.WorkApproval)
	if specs, _ := e.st.WorkItemSpecs(ctx, 1, id); len(specs) != 2 {
		t.Fatalf("%d specs", len(specs))
	}
}

// fakeCoding records submissions; jobs change status when told.
type fakeCoding struct {
	st        *store.Store
	mu        sync.Mutex
	jobs      map[int64]*store.Job
	submitted []int64 // spec ids
	busy      error   // returned by Submit
	cancelled []int64
}

func (f *fakeCoding) Submit(ctx context.Context, projectID, specID, actorID int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busy != nil {
		return 0, f.busy
	}
	id, err := f.add(ctx, specID, actorID)
	if err != nil {
		return 0, err
	}
	f.submitted = append(f.submitted, specID)
	return id, nil
}

// add stores a real job row (links refer to it); its status lives here.
func (f *fakeCoding) add(ctx context.Context, specID, actorID int64) (int64, error) {
	id, err := f.st.CreateJob(ctx, 1, specID, 1, actorID)
	if err != nil {
		return 0, err
	}
	// The row only gives the id: free the module for the next fake job.
	f.st.CancelJob(ctx, 1, id, actorID)
	f.jobs[id] = &store.Job{ID: id, SpecID: specID, Status: store.JobQueued, Stage: store.StageImplement}
	return id, nil
}

func (f *fakeCoding) Job(ctx context.Context, projectID, jobID int64) (store.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.jobs[jobID], nil
}

func (f *fakeCoding) SpecJobs(ctx context.Context, projectID, specID int64) ([]store.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.Job
	for _, j := range f.jobs {
		if j.SpecID == specID {
			out = append(out, *j)
		}
	}
	return out, nil
}

func (f *fakeCoding) Cancel(ctx context.Context, projectID, jobID, actorID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, jobID)
	f.jobs[jobID].Status = store.JobCancelled
	return nil
}

func (f *fakeCoding) set(jobID int64, change func(j *store.Job)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.jobs[jobID])
}

func merge(j *store.Job) { j.Status, j.Stage = store.JobDone, store.StageDone }

func codingEnv(t *testing.T) (env, *fakeCoding, int64) {
	e, _ := specsEnv(t, twoSpecs)
	c := &fakeCoding{st: e.st, jobs: map[int64]*store.Job{}}
	e.svc.Register(StageCoding, CodingStage{Store: e.st, Coding: c})
	id := e.create(t, store.WorkBug, true)
	return e, c, id
}

func TestCodingStageSequential(t *testing.T) {
	e, c, id := codingEnv(t)
	e.runningIn(t, id, StageCoding)
	e.tick(3)
	if len(c.submitted) != 1 || !strings.Contains(e.item(t, id).Message, `Job 1 is coding "Schema"`) {
		t.Fatalf("submitted %v, %q", c.submitted, e.item(t, id).Message)
	}
	if st := e.item(t, id).Status(); st != "running" {
		t.Errorf("coding shows %q", st)
	}
	c.set(1, func(j *store.Job) { j.Status, j.Reason = store.JobWaiting, "Confirm to merge." })
	e.tick(1)
	if m := e.item(t, id).Message; !strings.Contains(m, "waits for a person: Confirm to merge.") {
		t.Errorf("waiting job message %q", m)
	}
	if w := e.item(t, id); w.State != store.WorkRunning || w.Status() != "waiting_for_a_person" {
		t.Errorf("waiting job shows %q (state %s)", w.Status(), w.State)
	}
	c.set(1, merge)
	e.tick(2)
	if len(c.submitted) != 2 {
		t.Fatalf("second spec not submitted: %v", c.submitted)
	}
	c.set(2, merge)
	w := e.settle(t, id)
	is(t, w, StageQA, store.WorkRunning)
	if w.Message != "Manual stage: report its outcome when it is done." {
		t.Errorf("%q", w.Message)
	}
	hist, _ := e.st.WorkTransitions(context.Background(), id)
	var coding string
	for _, h := range hist {
		if h.FromStage == StageCoding && h.Event == EvSucceed {
			coding = h.Comment
		}
	}
	if coding != "All 2 spec(s) merged." {
		t.Errorf("coding outcome %q", coding)
	}
}

func TestCodingStageFailureAndRetry(t *testing.T) {
	e, c, id := codingEnv(t)
	e.runningIn(t, id, StageCoding)
	e.tick(1)
	c.set(1, merge)
	e.tick(1)
	c.set(2, func(j *store.Job) { j.Status, j.Reason = store.JobFailed, "tests fail" })
	w := e.settle(t, id)
	if w.State != store.WorkFailed || !strings.Contains(w.Message, "tests fail") {
		t.Fatalf("%s %q", w.State, w.Message)
	}
	e.apply(t, id, EvRetry, "")
	e.tick(2)
	if len(c.submitted) != 3 || c.submitted[2] != c.submitted[1] {
		t.Fatalf("retry should redo only the failed spec: %v", c.submitted)
	}
}

func TestCodingStageClosedPR(t *testing.T) {
	e, c, id := codingEnv(t)
	e.runningIn(t, id, StageCoding)
	e.tick(1)
	c.set(1, func(j *store.Job) { j.Status, j.PRState = store.JobWaiting, "closed" })
	if w := e.settle(t, id); w.State != store.WorkFailed || !strings.Contains(w.Message, "closed without merging") {
		t.Fatalf("%s %q", w.State, w.Message)
	}
}

func TestCodingStageBusyAndCancel(t *testing.T) {
	e, c, id := codingEnv(t)
	c.busy = store.ErrModuleBusy
	e.runningIn(t, id, StageCoding)
	e.tick(1)
	if m := e.item(t, id).Message; !strings.Contains(m, "Waiting for another job") {
		t.Fatalf("busy: %q", m)
	}
	if st := e.item(t, id).Status(); st != "waiting" {
		t.Errorf("waiting for its turn shows %q", st)
	}
	// The job holding the module is named, with what it waits for.
	c.busy = &store.ModuleBusyError{JobID: 6, SpecTitle: "Button", Status: store.JobWaiting, Reason: "The coding agent made no changes.\nMore."}
	e.tick(1)
	if m := e.item(t, id).Message; !strings.Contains(m, `job 6 ("Button") finishes; job 6 waits for a person: The coding agent made no changes.`) || strings.Contains(m, "More") {
		t.Fatalf("busy with a waiting job: %q", m)
	}
	c.busy = nil
	e.tick(1)
	if st := e.item(t, id).Status(); st != "running" {
		t.Errorf("once it has its turn it shows %q", st)
	}
	e.apply(t, id, EvCancel, "")
	if len(c.cancelled) != 1 {
		t.Fatal("job not cancelled")
	}
}

// A restart (a new runner) doesn't submit a spec twice.
func TestCodingStageRestart(t *testing.T) {
	// Specs are a manual stage here, so the test controls when coding starts.
	e := setup(t)
	ctx := context.Background()
	c := &fakeCoding{st: e.st, jobs: map[int64]*store.Job{}}
	e.svc.Register(StageCoding, CodingStage{Store: e.st, Coding: c})
	id := e.create(t, store.WorkBug, true)
	e.tick(1)
	specID, err := e.st.AddFollowUpSpec(ctx, e.item(t, id), store.Spec{Title: "Fix", BodyMD: "Fix it."}, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	// A crash between submitting and linking left a job without a link: it
	// is found and linked instead of submitted again.
	jobID, err := c.add(ctx, specID, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	c.set(jobID, func(j *store.Job) { j.Status, j.Stage = store.JobRunning, store.StageReview })
	e.apply(t, id, EvSucceed, "")
	svc := New(e.st)
	svc.Register(StageCoding, CodingStage{Store: e.st, Coding: c})
	svc.Tick(ctx)
	svc.Tick(ctx)
	if len(c.submitted) != 0 || !strings.Contains(e.item(t, id).Message, fmt.Sprintf("Job %d", jobID)) {
		t.Fatalf("submitted %v, %q", c.submitted, e.item(t, id).Message)
	}
}

func TestCodingStageReturnFromQA(t *testing.T) {
	e, c, id := codingEnv(t)
	e.runningIn(t, id, StageCoding)
	e.tick(1)
	c.set(1, merge)
	e.tick(1)
	c.set(2, merge)
	e.runningIn(t, id, StageQA)
	e.apply(t, id, EvReturn, "Export drops the last row")
	e.tick(2)
	specs, _ := e.st.WorkItemSpecs(context.Background(), 1, id)
	if len(specs) != 3 {
		t.Fatalf("%d specs", len(specs))
	}
	f := specs[2]
	if f.Status != store.SpecApproved || !strings.Contains(f.BodyMD, "> Export drops the last row") || !strings.Contains(f.BodyMD, "- Schema") || f.DecidedBy != "wigy" {
		t.Fatalf("follow-up %+v", f)
	}
	if len(c.submitted) != 3 || c.submitted[2] != f.ID {
		t.Fatalf("submitted %v", c.submitted)
	}
	e.tick(2) // no second follow-up
	if specs, _ = e.st.WorkItemSpecs(context.Background(), 1, id); len(specs) != 3 {
		t.Fatal("follow-up written twice")
	}
	c.set(3, merge)
	is(t, e.settle(t, id), StageQA, store.WorkRunning)
}

func TestEndToEnd(t *testing.T) {
	for _, typ := range store.WorkTypes {
		t.Run(typ, func(t *testing.T) {
			e, _ := specsEnv(t, twoSpecs)
			c := &fakeCoding{st: e.st, jobs: map[int64]*store.Job{}}
			e.svc.Register(StageCoding, CodingStage{Store: e.st, Coding: c})
			id := e.create(t, typ, true)
			if typ == store.WorkFeature {
				is(t, e.settle(t, id), StageSpecs, store.WorkApproval)
				e.apply(t, id, EvApprove, "")
			}
			e.runningIn(t, id, StageCoding)
			for len(c.submitted) < 2 {
				e.tick(1)
				c.mu.Lock()
				for _, j := range c.jobs {
					merge(j)
				}
				c.mu.Unlock()
			}
			is(t, e.settle(t, id), StageQA, store.WorkRunning)
			e.apply(t, id, EvSucceed, "Checked on staging")
			e.apply(t, id, EvApprove, "")
			e.runningIn(t, id, StageRelease)
			e.apply(t, id, EvSucceed, "In 1.4")
			is(t, e.item(t, id), StageRelease, store.WorkDone)
		})
	}
}
