package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// fakeHandler answers Poll from a queue of outcomes (pending when empty).
type fakeHandler struct {
	mu        sync.Mutex
	starts    []Run
	startErr  error
	panicPoll bool
	outcomes  []Outcome
	cancels   []string
}

func (f *fakeHandler) Start(ctx context.Context, run Run) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, run)
	if f.startErr != nil {
		return "", f.startErr
	}
	return fmt.Sprintf("ref-%d", run.ID), nil
}

func (f *fakeHandler) Poll(ctx context.Context, run Run, ref string) (Outcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panicPoll {
		panic("boom")
	}
	if len(f.outcomes) == 0 {
		return Outcome{Status: Pending, Message: "working"}, nil
	}
	o := f.outcomes[0]
	f.outcomes = f.outcomes[1:]
	return o, nil
}

func (f *fakeHandler) Cancel(ctx context.Context, run Run, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, ref)
	return nil
}

func (f *fakeHandler) then(o ...Outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes = append(f.outcomes, o...)
}

type env struct {
	st   *store.Store
	svc  *Service
	wigy store.Actor
	h    map[string]*fakeHandler
}

func setup(t *testing.T, stages ...string) env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	wigy, _ := st.ActorByName(ctx, "wigy")
	// Most tests don't test by hand; QA tests turn it back on.
	if err := st.SetCheckpoint(ctx, "manual_testing", "none", wigy.ID); err != nil {
		t.Fatal(err)
	}
	svc := New(st)
	e := env{st: st, svc: svc, wigy: wigy, h: map[string]*fakeHandler{}}
	for _, s := range stages {
		e.h[s] = &fakeHandler{}
		svc.Register(s, e.h[s])
	}
	return e
}

func (e env) create(t *testing.T, typ string, start bool) int64 {
	t.Helper()
	id, err := e.svc.Create(context.Background(), store.WorkItem{ProjectID: 1, Type: typ, Title: "Item"}, start, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e env) item(t *testing.T, id int64) store.WorkItem {
	t.Helper()
	w, err := e.st.WorkItem(context.Background(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (e env) apply(t *testing.T, id int64, event, comment string) {
	t.Helper()
	w := e.item(t, id)
	if err := e.svc.Apply(context.Background(), 1, id, event, e.wigy.ID, comment, w.Version); err != nil {
		t.Fatalf("%s: %v", event, err)
	}
}

func (e env) tick(n int) {
	for range n {
		e.svc.Tick(context.Background())
	}
}

func is(t *testing.T, w store.WorkItem, stage, state string) {
	t.Helper()
	if w.Stage != stage || w.State != state {
		t.Fatalf("item at %s/%s (%s), want %s/%s", w.Stage, w.State, w.Message, stage, state)
	}
}

func TestRunsToFirstGate(t *testing.T) {
	e := setup(t, StageSpecs, StageCoding)
	id := e.create(t, store.WorkFeature, true)
	e.h[StageSpecs].then(Outcome{Status: Succeeded, Message: "Wrote 2 spec(s)."})
	e.tick(2)
	is(t, e.item(t, id), StageSpecs, store.WorkApproval)
	e.apply(t, id, EvApprove, "")
	e.h[StageCoding].then(Outcome{Status: Succeeded})
	e.tick(2)
	// QA has no handler: it waits for a person.
	w := e.item(t, id)
	is(t, w, StageQA, store.WorkRunning)
	if !strings.Contains(w.Message, "Manual stage") {
		t.Errorf("message %q", w.Message)
	}
	allowed, _ := e.svc.Allowed(context.Background(), w)
	if !contains(allowed, EvSucceed) || !contains(allowed, EvReturn) {
		t.Fatalf("manual stage actions: %v", allowed)
	}
	e.apply(t, id, EvSucceed, "")
	is(t, e.item(t, id), StageQA, store.WorkApproval)
	e.apply(t, id, EvApprove, "")
	e.tick(1)
	e.apply(t, id, EvSucceed, "Released in 1.2")
	is(t, e.item(t, id), StageRelease, store.WorkDone)

	hist, _ := e.st.WorkTransitions(context.Background(), id)
	var events []string
	for _, h := range hist {
		events = append(events, h.Event)
		if h.Actor == "" {
			t.Error("transition without actor")
		}
	}
	if got := strings.Join(events, ","); got != "start,dispatch,succeed,approve,dispatch,succeed,dispatch,succeed,approve,dispatch,succeed" {
		t.Errorf("history %s", got)
	}
	// Engine transitions are attributed to the last person.
	if hist[1].Actor != "wigy" {
		t.Errorf("dispatch by %s", hist[1].Actor)
	}
	runs, _ := e.st.WorkRuns(context.Background(), id)
	if len(runs) != 4 || runs[0].Status != store.RunSucceeded || runs[0].Ref != fmt.Sprintf("ref-%d", runs[0].ID) {
		t.Fatalf("runs %+v", runs)
	}
}

func TestBugHasNoSpecsGate(t *testing.T) {
	e := setup(t, StageSpecs, StageCoding)
	id := e.create(t, store.WorkBug, true)
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.tick(2)
	is(t, e.item(t, id), StageCoding, store.WorkRunning)
}

func TestSpecApprovalCheckpointRemovesGate(t *testing.T) {
	e := setup(t, StageSpecs, StageCoding)
	e.st.SetCheckpoint(context.Background(), "spec_approval", "auto", e.wigy.ID)
	id := e.create(t, store.WorkFeature, true)
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.tick(2)
	is(t, e.item(t, id), StageCoding, store.WorkRunning)
}

func TestProjectOverrideShapesSpecApproval(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		global, override, state string
		approved                bool
	}{
		{"human", "auto", store.WorkRunning, true},
		{"auto", "human", store.WorkApproval, false},
	} {
		e := setup(t, StageSpecs, StageCoding)
		e.st.SetCheckpoint(ctx, "spec_approval", tc.global, e.wigy.ID)
		if err := e.st.SetProjectCheckpoint(ctx, 1, "spec_approval", tc.override, e.wigy.ID); err != nil {
			t.Fatal(err)
		}
		id := e.create(t, store.WorkFeature, true)
		note, err := SpecsStage{Store: e.st}.approveNote(ctx, e.item(t, id))
		if err != nil || (note != "") != tc.approved {
			t.Fatalf("override %s: note %q, %v", tc.override, note, err)
		}
		e.h[StageSpecs].then(Outcome{Status: Succeeded})
		e.tick(2)
		if w := e.item(t, id); w.State != tc.state {
			t.Fatalf("override %s: item at %s/%s", tc.override, w.Stage, w.State)
		}
	}
}

func TestFailRetryRejectReturn(t *testing.T) {
	e := setup(t, StageSpecs, StageCoding)
	id := e.create(t, store.WorkFeature, true)
	e.h[StageSpecs].then(Outcome{Status: Failed, Message: "provider down"})
	e.tick(2)
	w := e.item(t, id)
	is(t, w, StageSpecs, store.WorkFailed)
	if w.Message != "provider down" {
		t.Errorf("message %q", w.Message)
	}
	e.apply(t, id, EvRetry, "")
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.tick(2)
	if err := e.svc.Apply(context.Background(), 1, id, EvReject, e.wigy.ID, "", e.item(t, id).Version); !errors.Is(err, ErrCommentRequired) {
		t.Fatalf("reject without comment: %v", err)
	}
	e.apply(t, id, EvReject, "Too big")
	e.tick(1)
	starts := e.h[StageSpecs].starts
	last := starts[len(starts)-1]
	if len(starts) != 3 || last.Attempt != 3 || len(last.Comments) != 1 || last.Comments[0] != "Too big" {
		t.Fatalf("starts %d, last %+v", len(starts), last)
	}
	// Return from QA reaches the coding handler.
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.tick(1)
	e.apply(t, id, EvApprove, "")
	e.h[StageCoding].then(Outcome{Status: Succeeded})
	e.tick(3)
	is(t, e.item(t, id), StageQA, store.WorkRunning)
	e.apply(t, id, EvReturn, "Button does nothing")
	e.tick(1)
	cs := e.h[StageCoding].starts
	if len(cs) != 2 || cs[1].Returned == nil || cs[1].Returned.Comment != "Button does nothing" || cs[0].Returned != nil {
		t.Fatalf("coding starts %+v", cs)
	}
}

// Rejecting after QA sends the item back to coding with the comment, rather
// than testing the same work again.
func TestRejectAfterQAReturnsToCoding(t *testing.T) {
	e := setup(t, StageSpecs, StageCoding, StageQA)
	id := e.create(t, store.WorkBug, true)
	for _, st := range []string{StageSpecs, StageCoding, StageQA} {
		e.h[st].then(Outcome{Status: Succeeded})
	}
	e.tick(6)
	w := e.item(t, id)
	is(t, w, StageQA, store.WorkApproval)
	if err := e.svc.Apply(context.Background(), 1, id, EvReject, e.wigy.ID, "", w.Version); !errors.Is(err, ErrCommentRequired) {
		t.Fatalf("reject without comment: %v", err)
	}
	e.apply(t, id, EvReject, "Still broken")
	is(t, e.item(t, id), StageCoding, store.WorkReady)
	e.tick(1)
	cs := e.h[StageCoding].starts
	if len(cs) != 2 || cs[1].Returned == nil || cs[1].Returned.Comment != "Still broken" {
		t.Fatalf("coding starts %+v", cs)
	}
	if n := len(e.h[StageQA].starts); n != 1 {
		t.Errorf("QA ran %d times", n)
	}
}

func TestPauseDuringRun(t *testing.T) {
	e := setup(t, StageSpecs, StageCoding)
	id := e.create(t, store.WorkBug, true)
	e.tick(1)
	e.apply(t, id, EvPause, "")
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.tick(3)
	// The running stage's result is applied, but nothing new starts.
	w := e.item(t, id)
	is(t, w, StageCoding, store.WorkReady)
	if !w.Paused || len(e.h[StageCoding].starts) != 0 {
		t.Fatal("paused item dispatched")
	}
	e.apply(t, id, EvResume, "")
	e.tick(1)
	is(t, e.item(t, id), StageCoding, store.WorkRunning)
}

func TestCancelDuringRun(t *testing.T) {
	e := setup(t, StageSpecs)
	id := e.create(t, store.WorkFeature, true)
	e.tick(1)
	e.apply(t, id, EvCancel, "")
	if len(e.h[StageSpecs].cancels) != 1 {
		t.Fatal("handler not cancelled")
	}
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.tick(2)
	is(t, e.item(t, id), StageSpecs, store.WorkCancelled)
	runs, _ := e.st.WorkRuns(context.Background(), id)
	if runs[0].Status != store.RunCancelled {
		t.Fatalf("run %s", runs[0].Status)
	}
}

func TestStartErrorsAndPanics(t *testing.T) {
	e := setup(t, StageSpecs)
	e.h[StageSpecs].startErr = LaterError{"Agent busy"}
	id := e.create(t, store.WorkFeature, true)
	other := e.create(t, store.WorkBug, true)
	e.tick(1)
	w := e.item(t, id)
	is(t, w, StageSpecs, store.WorkRunning)
	if w.Message != "Agent busy" {
		t.Errorf("message %q", w.Message)
	}
	e.h[StageSpecs].startErr = nil
	e.h[StageSpecs].panicPoll = true
	e.tick(2) // starts again, then panics in Poll, for both items
	is(t, e.item(t, other), StageSpecs, store.WorkRunning)
	if m := e.item(t, id).Message; !strings.Contains(m, "crashed") {
		t.Errorf("message after panic %q", m)
	}
	e.h[StageSpecs].panicPoll = false
	e.h[StageSpecs].startErr = errors.New("no provider")
	e.st.SetWorkRunProgress(context.Background(), 1, "", "", "") // forget the ref: Start again
	e.tick(1)
	if w := e.item(t, id); w.State != store.WorkFailed || w.Message != "no provider" {
		t.Fatalf("start error: %s %q", w.State, w.Message)
	}
}

func TestRestartWithoutRef(t *testing.T) {
	e := setup(t, StageSpecs)
	id := e.create(t, store.WorkFeature, true)
	e.tick(1)
	runs, _ := e.st.WorkRuns(context.Background(), id)
	// A crash before the ref was saved: Start is called again for the same run.
	e.st.SetWorkRunProgress(context.Background(), runs[0].ID, "", "", "")
	svc := New(e.st)
	svc.Register(StageSpecs, e.h[StageSpecs])
	svc.Tick(context.Background())
	starts := e.h[StageSpecs].starts
	if len(starts) != 2 || starts[0].ID != starts[1].ID {
		t.Fatalf("starts %+v", starts)
	}
	if runs, _ = e.st.WorkRuns(context.Background(), id); len(runs) != 1 || runs[0].Ref == "" {
		t.Fatalf("runs %+v", runs)
	}
}

func TestStaleAndInvalid(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.create(t, store.WorkFeature, false)
	w := e.item(t, id)
	if err := e.svc.Apply(ctx, 1, id, EvApprove, e.wigy.ID, "", w.Version); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("approve a new item: %v", err)
	}
	if err := e.svc.Apply(ctx, 1, id, EvDispatch, e.wigy.ID, "", w.Version); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("dispatch by a person: %v", err)
	}
	if err := e.svc.Apply(ctx, 1, id, EvStart, e.wigy.ID, "", w.Version); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Apply(ctx, 1, id, EvPause, e.wigy.ID, "", w.Version); !errors.Is(err, store.ErrWorkItemStale) {
		t.Fatalf("stale version: %v", err)
	}
	if err := e.svc.Apply(ctx, 2, id, EvPause, e.wigy.ID, "", w.Version+1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other project: %v", err)
	}
	hist, _ := e.st.WorkTransitions(ctx, id)
	if len(hist) != 1 {
		t.Fatalf("%d transitions", len(hist))
	}
}

// Of two writes based on the same version, one wins.
func TestConcurrentControls(t *testing.T) {
	e := setup(t, StageSpecs)
	ctx := context.Background()
	id := e.create(t, store.WorkFeature, true)
	w := e.item(t, id)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev := EvPause
			if i%2 == 1 {
				ev = EvCancel
			}
			errs[i] = e.svc.Apply(ctx, 1, id, ev, e.wigy.ID, "", w.Version)
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); e.svc.Tick(ctx) }()
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, store.ErrWorkItemStale) {
			t.Fatal(err)
		}
	}
	if ok > 1 {
		t.Fatalf("%d writes won", ok)
	}
}

func TestStartAndShutdown(t *testing.T) {
	e := setup(t, StageSpecs)
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.svc.Start(context.Background(), 10*time.Millisecond)
	id := e.create(t, store.WorkFeature, true)
	deadline := time.Now().Add(5 * time.Second)
	for e.item(t, id).State != store.WorkApproval && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e.svc.Shutdown(ctx)
	is(t, e.item(t, id), StageSpecs, store.WorkApproval)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
