// Package workflow carries work items (features and bugs) through their
// stages: specs, coding, QA and release. Definitions and the transition
// function are pure; Service stores transitions and Runner executes stages
// through StageHandlers. Stages without a handler are manual: a person
// reports their outcome.
package workflow

import (
	"fmt"

	"github.com/wigy/shipwerk/internal/store"
)

// Stage keys.
const (
	StageSpecs   = "specs"
	StageCoding  = "coding"
	StageQA      = "qa"
	StageRelease = "release"
)

// Events.
const (
	EvStart    = "start"
	EvDispatch = "dispatch"
	EvSucceed  = "succeed"
	EvFail     = "fail"
	EvReturn   = "return"
	EvApprove  = "approve"
	EvReject   = "reject"
	EvRetry    = "retry"
	EvCancel   = "cancel"
	EvPause    = "pause"
	EvResume   = "resume"
)

// Stage is one step of a workflow.
type Stage struct {
	Key           string
	Label         string
	ApprovalAfter bool   // a person approves the stage's result before the next stage
	ReturnTo      string // the earlier stage a "return" goes back to; empty if none
}

// Definition is a workflow: its stages in order.
type Definition struct {
	Type   string
	Stages []Stage
}

// Definitions by item type. Bugs also pass through specs, because coding
// implements specs; their specs need no approval. The approval after specs
// follows the spec approval checkpoint (see Service.definition).
var Definitions = map[string]Definition{
	store.WorkFeature: {Type: store.WorkFeature, Stages: []Stage{
		{Key: StageSpecs, Label: "Specs", ApprovalAfter: true},
		{Key: StageCoding, Label: "Coding"},
		{Key: StageQA, Label: "QA", ApprovalAfter: true, ReturnTo: StageCoding},
		{Key: StageRelease, Label: "Release"},
	}},
	store.WorkBug: {Type: store.WorkBug, Stages: []Stage{
		{Key: StageSpecs, Label: "Specs"},
		{Key: StageCoding, Label: "Coding"},
		{Key: StageQA, Label: "QA", ApprovalAfter: true, ReturnTo: StageCoding},
		{Key: StageRelease, Label: "Release"},
	}},
}

func (d Definition) index(stage string) int {
	for i, s := range d.Stages {
		if s.Key == stage {
			return i
		}
	}
	return -1
}

// Stage returns a stage by key.
func (d Definition) Stage(key string) (Stage, bool) {
	if i := d.index(key); i >= 0 {
		return d.Stages[i], true
	}
	return Stage{}, false
}

// TransitionError refuses an event the item's state doesn't allow.
type TransitionError struct {
	Event, Stage, State string
	Paused              bool
}

func (e *TransitionError) Error() string {
	if e.Paused && e.Event == EvDispatch {
		return "the item is paused"
	}
	return fmt.Sprintf("%q is not possible while the item is %s in %s", e.Event, label(e.State), e.Stage)
}

// ErrCommentRequired refuses a reject or return without a comment.
var ErrCommentRequired = store.ValidationError("say why: a comment is required")

func label(s string) string {
	switch s {
	case store.WorkApproval:
		return "waiting for approval"
	}
	return s
}

// next moves past the item's current stage: the next stage as ready, or done
// after the last one.
func (d Definition) next(w store.WorkItem) store.WorkItem {
	i := d.index(w.Stage)
	if i+1 >= len(d.Stages) {
		w.State = store.WorkDone
		return w
	}
	w.Stage, w.State = d.Stages[i+1].Key, store.WorkReady
	return w
}

// Transition applies an event to an item and returns the changed item. It
// changes only Stage, State and Paused, and is pure.
func Transition(d Definition, w store.WorkItem, event, comment string) (store.WorkItem, error) {
	refuse := &TransitionError{Event: event, Stage: w.Stage, State: w.State, Paused: w.Paused}
	stage, ok := d.Stage(w.Stage)
	if !ok {
		return w, fmt.Errorf("stage %q is not in the %s workflow", w.Stage, d.Type)
	}
	ended := w.State == store.WorkDone || w.State == store.WorkCancelled
	switch event {
	case EvStart:
		if w.State != store.WorkNew {
			return w, refuse
		}
		w.State = store.WorkReady
	case EvDispatch:
		if w.State != store.WorkReady || w.Paused {
			return w, refuse
		}
		w.State = store.WorkRunning
	case EvSucceed:
		if w.State != store.WorkRunning {
			return w, refuse
		}
		if stage.ApprovalAfter {
			w.State = store.WorkApproval
		} else {
			w = d.next(w)
		}
	case EvFail:
		if w.State != store.WorkRunning {
			return w, refuse
		}
		w.State = store.WorkFailed
	case EvReturn:
		if (w.State != store.WorkRunning && w.State != store.WorkApproval) || stage.ReturnTo == "" {
			return w, refuse
		}
		if comment == "" {
			return w, ErrCommentRequired
		}
		w.Stage, w.State = stage.ReturnTo, store.WorkReady
	case EvApprove:
		if w.State != store.WorkApproval {
			return w, refuse
		}
		w = d.next(w)
	case EvReject:
		// Repeating a stage that only checks earlier work would pass again:
		// there people send the item back (Service.Apply makes it a return).
		if w.State != store.WorkApproval || stage.ReturnTo != "" {
			return w, refuse
		}
		if comment == "" {
			return w, ErrCommentRequired
		}
		w.State = store.WorkReady
	case EvRetry:
		if w.State != store.WorkFailed {
			return w, refuse
		}
		w.State = store.WorkReady
	case EvCancel:
		if ended {
			return w, refuse
		}
		w.State = store.WorkCancelled
	case EvPause:
		if ended || w.Paused {
			return w, refuse
		}
		w.Paused = true
	case EvResume:
		if ended || !w.Paused {
			return w, refuse
		}
		w.Paused = false
	default:
		return w, fmt.Errorf("unknown event %q", event)
	}
	return w, nil
}

// PersonEvents are the events a person may send; succeed, fail and return
// only report a manual stage's outcome.
var PersonEvents = []string{EvStart, EvApprove, EvReject, EvReturn, EvSucceed, EvFail, EvRetry, EvPause, EvResume, EvCancel}

// Allowed lists the events a person may send to the item now. manual tells
// whether its current stage has no handler, so a person reports its outcome.
func Allowed(d Definition, w store.WorkItem, manual bool) []string {
	var out []string
	for _, ev := range PersonEvents {
		switch ev {
		case EvSucceed, EvFail:
			if !manual {
				continue
			}
		case EvReturn:
			if w.State == store.WorkRunning && !manual {
				continue
			}
		}
		if _, err := Transition(d, w, ev, "comment"); err == nil {
			out = append(out, ev)
		}
	}
	return out
}
