package workflow

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// Run is what a stage handler gets about one execution of a stage.
type Run struct {
	ID      int64
	Item    store.WorkItem
	Stage   string
	Attempt int
	Ref     string
	// StartedAt is when the run started (ISO time).
	StartedAt string
	// Comments are the comments of rejections and returns that sent the
	// item back to this stage, oldest first.
	Comments []string
	// Returned is the return that started this run, if one did.
	Returned *store.WorkTransition
	// ActorID is who engine actions for the item are attributed to.
	ActorID int64
}

// Outcome statuses.
const (
	Pending   = "pending"
	Succeeded = "succeeded"
	Failed    = "failed"
	Returned  = "returned"
	// Dropped: the agent found nothing to change. The item is closed, with
	// Message as the reason, which the person who asked for it is shown.
	Dropped = "dropped"
)

// Outcome is what Poll found.
type Outcome struct {
	Status  string
	Message string
	Waits   string // for Pending: store.WaitsTurn or WaitsPerson when no work is going on
	ActorID int64  // who did the work; 0 means the run's ActorID
	Ref     string // for Pending: a new ref, if the handler restarted its work
}

// StageHandler executes one stage. Start must be safe to call again for the
// same run (a crash may come between starting and saving the ref).
type StageHandler interface {
	Start(ctx context.Context, run Run) (ref string, err error)
	Poll(ctx context.Context, run Run, ref string) (Outcome, error)
	Cancel(ctx context.Context, run Run, ref string) error
}

// LaterError from Start means the work can't start yet (e.g. the agent is
// busy); the runner tries again on a later tick.
type LaterError struct{ Reason string }

func (e LaterError) Error() string { return e.Reason }

// Service stores work items and their transitions, and runs their stages.
type Service struct {
	st       *store.Store
	handlers map[string]StageHandler

	wake    chan struct{}
	stop    context.CancelFunc
	done    chan struct{}
	tickMu  sync.Mutex
	started bool
}

// New returns a service with no handlers: every stage is manual.
func New(st *store.Store) *Service {
	return &Service{st: st, handlers: map[string]StageHandler{}, wake: make(chan struct{}, 1)}
}

// Register sets the handler of a stage. Call it before Start.
func (s *Service) Register(stage string, h StageHandler) { s.handlers[stage] = h }

// Manual reports whether a stage has no handler.
func (s *Service) Manual(stage string) bool { return s.handlers[stage] == nil }

// AwaitsPerson reports whether a person reports the outcome of the item's
// stage now: the stage is manual, or its handler's run waits for a person.
func (s *Service) AwaitsPerson(ctx context.Context, w store.WorkItem) (bool, error) {
	if s.Manual(w.Stage) {
		return true, nil
	}
	h, ok := s.handlers[w.Stage].(PersonStep)
	if !ok || w.State != store.WorkRunning {
		return false, nil
	}
	run, active, err := s.st.ActiveWorkRun(ctx, w.ID)
	if err != nil || !active {
		return false, err
	}
	return h.AwaitsPerson(run.Ref), nil
}

// Definition returns the workflow of an item as its project runs it: the
// project's approval choices, else the spec approval checkpoint for the
// approval after specs, else the definition (see projectDefinition).
func (s *Service) Definition(ctx context.Context, w store.WorkItem) (Definition, error) {
	d, _, err := projectDefinition(ctx, s.st, w.ProjectID, w.Type)
	return d, err
}

// Create stores a new item and, if start is set, starts it.
func (s *Service) Create(ctx context.Context, w store.WorkItem, start bool, actorID int64) (int64, error) {
	d, ok := Definitions[w.Type]
	if !ok {
		return 0, store.ValidationError("choose feature or bug")
	}
	id, err := s.st.CreateWorkItem(ctx, w, d.Stages[0].Key, actorID)
	if err != nil || !start {
		return id, err
	}
	return id, s.Apply(ctx, w.ProjectID, id, EvStart, actorID, "", 1)
}

// CreateRequested is Create for a request a project's app sent; one it sent
// before is found instead, and created is false.
func (s *Service) CreateRequested(ctx context.Context, w store.WorkItem, r store.AppRequest, start bool, actorID int64) (id int64, created bool, err error) {
	d, ok := Definitions[w.Type]
	if !ok {
		return 0, false, store.ValidationError("type: feature or bug")
	}
	id, created, err = s.st.CreateAppRequest(ctx, w, r, d.Stages[0].Key, actorID)
	if err != nil || !created || !start {
		return id, created, err
	}
	return id, created, s.Apply(ctx, w.ProjectID, id, EvStart, actorID, "", 1)
}

// Allowed lists what a person may do with the item now.
func (s *Service) Allowed(ctx context.Context, w store.WorkItem) ([]string, error) {
	d, err := s.Definition(ctx, w)
	if err != nil {
		return nil, err
	}
	manual, err := s.AwaitsPerson(ctx, w)
	if err != nil {
		return nil, err
	}
	return Allowed(d, w, manual), nil
}

// ErrNotAllowed refuses an action the item doesn't allow now.
var ErrNotAllowed = store.ValidationError("that action isn't possible for this item now")

// Apply applies a person's event to an item, if it still has version.
func (s *Service) Apply(ctx context.Context, projectID, itemID int64, event string, actorID int64, comment string, version int) error {
	w, err := s.st.WorkItem(ctx, projectID, itemID)
	if err != nil {
		return err
	}
	if w.Version != version {
		return store.ErrWorkItemStale
	}
	d, err := s.Definition(ctx, w)
	if err != nil {
		return err
	}
	// Rejecting what an earlier stage made (after QA) sends it back there.
	if st, ok := d.Stage(w.Stage); ok && event == EvReject && w.State == store.WorkApproval && st.ReturnTo != "" {
		event = EvReturn
	}
	manual, err := s.AwaitsPerson(ctx, w)
	if err != nil {
		return err
	}
	if !slices.Contains(Allowed(d, w, manual), event) {
		if (event == EvReject || event == EvReturn) && comment == "" {
			if _, err := Transition(d, w, event, ""); errors.Is(err, ErrCommentRequired) {
				return err
			}
		}
		return ErrNotAllowed
	}
	to, err := Transition(d, w, event, comment)
	if err != nil {
		return err
	}
	c := store.WorkChange{ItemID: w.ID, Version: version, Event: event, To: to, ActorID: actorID, Comment: comment}
	if to.Stage != w.Stage || to.State != w.State {
		empty := ""
		c.Message = &empty
	}
	run, active, err := s.st.ActiveWorkRun(ctx, w.ID)
	if err != nil {
		return err
	}
	if active && w.State == store.WorkRunning {
		switch event {
		case EvSucceed:
			c.FinishRunID, c.RunStatus = run.ID, store.RunSucceeded
		case EvFail:
			c.FinishRunID, c.RunStatus = run.ID, store.RunFailed
		case EvReturn:
			c.FinishRunID, c.RunStatus = run.ID, store.RunReturned
		}
		c.RunMessage = comment
	}
	if _, _, err := s.st.ApplyWorkChange(ctx, c); err != nil {
		return err
	}
	// The specs stage's approval decides the specs too, so nobody approves
	// twice.
	if w.Stage == StageSpecs && w.State == store.WorkApproval {
		switch event {
		case EvApprove:
			err = s.st.DecideWorkItemSpecs(ctx, projectID, w.ID, store.SpecApprove, "", actorID)
		case EvReject:
			err = s.st.DecideWorkItemSpecs(ctx, projectID, w.ID, store.SpecReject, comment, actorID)
		}
		if err != nil {
			return err
		}
	}
	if event == EvCancel && active {
		if h := s.handlers[run.Stage]; h != nil && run.Ref != "" {
			r, err := s.runValue(ctx, w, run)
			if err == nil {
				err = s.callCancel(ctx, h, r)
			}
			if err != nil {
				log.Printf("work item %d: cancelling %s: %v", w.ID, run.Stage, err)
			}
		}
	}
	s.Wake()
	return nil
}

// Wake makes the runner tick soon.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// engineActor is who engine transitions of an item are attributed to: the
// latest person who acted on it, else the system actor.
func (s *Service) engineActor(ctx context.Context, history []store.WorkTransition) (int64, error) {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].ActorKind == "human" {
			return history[i].ActorID, nil
		}
	}
	a, err := s.st.ActorByName(ctx, "shipwerk")
	return a.ID, err
}

// runValue builds what a handler gets about a run.
func (s *Service) runValue(ctx context.Context, w store.WorkItem, run store.WorkRun) (Run, error) {
	history, err := s.st.WorkTransitions(ctx, w.ID)
	if err != nil {
		return Run{}, err
	}
	actor, err := s.engineActor(ctx, history)
	if err != nil {
		return Run{}, err
	}
	r := Run{ID: run.ID, Item: w, Stage: run.Stage, Attempt: run.Attempt, Ref: run.Ref, StartedAt: run.StartedAt, ActorID: actor}
	for i, t := range history {
		if (t.Event == EvReject || t.Event == EvReturn) && t.ToStage == run.Stage && t.Comment != "" {
			r.Comments = append(r.Comments, t.Comment)
		}
		// The dispatch that started this run follows the transition that
		// made the item ready.
		if t.Event == EvDispatch && i > 0 && history[i-1].Event == EvReturn && history[i-1].ToStage == run.Stage {
			ret := history[i-1]
			r.Returned = &ret
		} else if t.Event == EvDispatch {
			r.Returned = nil
		}
	}
	return r, nil
}

// Start runs Tick every interval, and soon after Wake, until Shutdown.
func (s *Service) Start(ctx context.Context, interval time.Duration) {
	ctx, s.stop = context.WithCancel(ctx)
	s.done = make(chan struct{})
	s.started = true
	go func() {
		defer close(s.done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			s.Tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-s.wake:
			}
		}
	}()
}

// Shutdown stops the runner and waits for its current tick. Active runs
// stay active and continue at the next start.
func (s *Service) Shutdown(ctx context.Context) {
	if !s.started {
		return
	}
	s.stop()
	select {
	case <-s.done:
	case <-ctx.Done():
	}
}

// Tick dispatches ready items and polls active runs once. A failing or
// panicking handler affects only its own item.
func (s *Service) Tick(ctx context.Context) {
	s.tickMu.Lock()
	defer s.tickMu.Unlock()
	items, err := s.st.ReadyWorkItems(ctx)
	if err != nil {
		log.Printf("workflow: %v", err)
		return
	}
	for _, w := range items {
		s.guard(w.ID, func() error { return s.dispatch(ctx, w) })
	}
	runs, err := s.st.ActiveWorkRuns(ctx)
	if err != nil {
		log.Printf("workflow: %v", err)
		return
	}
	for _, run := range runs {
		s.guard(run.WorkItemID, func() error { return s.poll(ctx, run) })
	}
}

func (s *Service) guard(itemID int64, f func() error) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("workflow: item %d: panic: %v\n%s", itemID, p, debug.Stack())
		}
	}()
	if err := f(); err != nil && !errors.Is(err, store.ErrWorkItemStale) && !errors.Is(err, store.ErrRunEnded) {
		log.Printf("workflow: item %d: %v", itemID, err)
	}
}

// dispatch starts a run of a ready item's stage, and its handler if any.
func (s *Service) dispatch(ctx context.Context, w store.WorkItem) error {
	d, err := s.Definition(ctx, w)
	if err != nil {
		return err
	}
	to, err := Transition(d, w, EvDispatch, "")
	if err != nil {
		return err
	}
	history, err := s.st.WorkTransitions(ctx, w.ID)
	if err != nil {
		return err
	}
	actor, err := s.engineActor(ctx, history)
	if err != nil {
		return err
	}
	msg := ""
	if s.Manual(w.Stage) {
		msg = "Manual stage: report its outcome when it is done."
	}
	version, runID, err := s.st.ApplyWorkChange(ctx, store.WorkChange{ItemID: w.ID, Version: w.Version,
		Event: EvDispatch, To: to, ActorID: actor, StartRun: true, Message: &msg})
	if err != nil {
		return err
	}
	if s.Manual(w.Stage) {
		return s.st.SetWorkRunProgress(ctx, runID, "", msg, store.WaitsPerson)
	}
	w.Version, w.State = version, to.State
	runs, err := s.st.WorkRuns(ctx, w.ID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.ID == runID {
			return s.start(ctx, w, run)
		}
	}
	return nil
}

// start calls the handler's Start for an active run without a ref.
func (s *Service) start(ctx context.Context, w store.WorkItem, run store.WorkRun) error {
	h := s.handlers[run.Stage]
	r, err := s.runValue(ctx, w, run)
	if err != nil {
		return err
	}
	ref, err := s.callStart(ctx, h, r)
	var later LaterError
	switch {
	case errors.As(err, &later):
		return s.st.SetWorkRunProgress(ctx, run.ID, "", later.Reason, store.WaitsTurn)
	case err != nil:
		return s.finish(ctx, w, run, Outcome{Status: Failed, Message: err.Error()}, r.ActorID)
	case ref == "":
		return s.finish(ctx, w, run, Outcome{Status: Failed, Message: "the stage handler returned no reference"}, r.ActorID)
	}
	return s.st.SetWorkRunProgress(ctx, run.ID, ref, "Started.", "")
}

// poll checks an active run of a stage that has a handler.
func (s *Service) poll(ctx context.Context, run store.WorkRun) error {
	h := s.handlers[run.Stage]
	if h == nil {
		return nil // manual: a person reports the outcome
	}
	w, err := s.st.WorkItemByID(ctx, run.WorkItemID)
	if err != nil {
		return err
	}
	if run.Ref == "" {
		return s.start(ctx, w, run)
	}
	r, err := s.runValue(ctx, w, run)
	if err != nil {
		return err
	}
	out, err := s.callPoll(ctx, h, r)
	if err != nil {
		// Possibly transient: keep the run and say so.
		return errors.Join(err, s.st.SetWorkRunProgress(ctx, run.ID, run.Ref, "Checking failed, retrying: "+err.Error(), ""))
	}
	if out.Status == Pending {
		ref := run.Ref
		if out.Ref != "" {
			ref = out.Ref
		}
		if out.Message == run.Message && out.Waits == run.Waits && ref == run.Ref {
			return nil
		}
		return s.st.SetWorkRunProgress(ctx, run.ID, ref, out.Message, out.Waits)
	}
	return s.finish(ctx, w, run, out, r.ActorID)
}

// finish applies a run's outcome to its item. A run that ended meanwhile
// (e.g. its item was cancelled) changes nothing.
func (s *Service) finish(ctx context.Context, w store.WorkItem, run store.WorkRun, out Outcome, actorID int64) error {
	event, status := EvSucceed, store.RunSucceeded
	switch out.Status {
	case Failed:
		event, status = EvFail, store.RunFailed
	case Returned:
		event, status = EvReturn, store.RunReturned
	case Dropped:
		event = EvCancel
	case Succeeded:
	default:
		return fmt.Errorf("unknown outcome %q", out.Status)
	}
	if out.ActorID != 0 {
		actorID = out.ActorID
	}
	d, err := s.Definition(ctx, w)
	if err != nil {
		return err
	}
	to, err := Transition(d, w, event, out.Message)
	if err != nil {
		return err
	}
	msg := out.Message
	if out.Status == Dropped {
		msg = store.NothingPrefix + msg
	}
	_, _, err = s.st.ApplyWorkChange(ctx, store.WorkChange{ItemID: w.ID, Version: w.Version, Event: event, To: to,
		ActorID: actorID, Comment: out.Message, Message: &msg, FinishRunID: run.ID, RunStatus: status, RunMessage: out.Message})
	if err == nil {
		s.Wake()
	}
	return err
}

func (s *Service) callStart(ctx context.Context, h StageHandler, r Run) (ref string, err error) {
	defer recoverAs(&err)
	return h.Start(ctx, r)
}

func (s *Service) callPoll(ctx context.Context, h StageHandler, r Run) (out Outcome, err error) {
	defer recoverAs(&err)
	return h.Poll(ctx, r, r.Ref)
}

func (s *Service) callCancel(ctx context.Context, h StageHandler, r Run) (err error) {
	defer recoverAs(&err)
	return h.Cancel(ctx, r, r.Ref)
}

func recoverAs(err *error) {
	if p := recover(); p != nil {
		log.Printf("workflow: handler panic: %v\n%s", p, debug.Stack())
		*err = fmt.Errorf("the stage handler crashed: %v", p)
	}
}
