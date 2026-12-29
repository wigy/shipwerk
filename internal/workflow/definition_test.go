package workflow

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

var allEvents = []string{EvStart, EvDispatch, EvSucceed, EvFail, EvReturn, EvApprove, EvReject, EvRetry, EvCancel, EvPause, EvResume}

// expected gives the result of every event in every state, for a stage
// with a gate and a return target and one without.
func expected(d Definition, w store.WorkItem, event string) (store.WorkItem, bool) {
	st, _ := d.Stage(w.Stage)
	next := func() store.WorkItem {
		i := slices.IndexFunc(d.Stages, func(s Stage) bool { return s.Key == w.Stage })
		if i == len(d.Stages)-1 {
			x := w
			x.State = store.WorkDone
			return x
		}
		x := w
		x.Stage, x.State = d.Stages[i+1].Key, store.WorkReady
		return x
	}
	ended := w.State == store.WorkDone || w.State == store.WorkCancelled
	x := w
	switch event {
	case EvStart:
		x.State = store.WorkReady
		return x, w.State == store.WorkNew
	case EvDispatch:
		x.State = store.WorkRunning
		return x, w.State == store.WorkReady && !w.Paused
	case EvSucceed:
		if st.ApprovalAfter {
			x.State = store.WorkApproval
			return x, w.State == store.WorkRunning
		}
		return next(), w.State == store.WorkRunning
	case EvFail:
		x.State = store.WorkFailed
		return x, w.State == store.WorkRunning
	case EvReturn:
		x.Stage, x.State = st.ReturnTo, store.WorkReady
		return x, st.ReturnTo != "" && (w.State == store.WorkRunning || w.State == store.WorkApproval)
	case EvApprove:
		return next(), w.State == store.WorkApproval
	case EvReject:
		x.State = store.WorkReady
		return x, w.State == store.WorkApproval && st.ReturnTo == ""
	case EvRetry:
		x.State = store.WorkReady
		return x, w.State == store.WorkFailed
	case EvCancel:
		x.State = store.WorkCancelled
		return x, !ended
	case EvPause:
		x.Paused = true
		return x, !ended && !w.Paused
	case EvResume:
		x.Paused = false
		return x, !ended && w.Paused
	}
	return w, false
}

func TestTransitionTable(t *testing.T) {
	for _, d := range Definitions {
		for _, st := range d.Stages {
			for _, state := range store.WorkStates {
				for _, paused := range []bool{false, true} {
					for _, ev := range allEvents {
						w := store.WorkItem{Type: d.Type, Stage: st.Key, State: state, Paused: paused, Title: "x"}
						name := fmt.Sprintf("%s/%s/%s/paused=%v/%s", d.Type, st.Key, state, paused, ev)
						want, ok := expected(d, w, ev)
						got, err := Transition(d, w, ev, "because")
						if ok != (err == nil) {
							t.Errorf("%s: err %v, want ok=%v", name, err, ok)
							continue
						}
						if ok && (got.Stage != want.Stage || got.State != want.State || got.Paused != want.Paused) {
							t.Errorf("%s: got %s/%s/%v, want %s/%s/%v", name, got.Stage, got.State, got.Paused, want.Stage, want.State, want.Paused)
						}
						if !ok && got != w {
							t.Errorf("%s: refused event changed the item", name)
						}
						var te *TransitionError
						if !ok && !errors.As(err, &te) {
							t.Errorf("%s: untyped error %v", name, err)
						}
					}
				}
			}
		}
	}
}

func TestCommentRequired(t *testing.T) {
	d := Definitions[store.WorkFeature]
	w := store.WorkItem{Type: store.WorkFeature, State: store.WorkApproval}
	for stage, ev := range map[string]string{StageSpecs: EvReject, StageQA: EvReturn} {
		w.Stage = stage
		if _, err := Transition(d, w, ev, ""); !errors.Is(err, ErrCommentRequired) {
			t.Errorf("%s without comment: %v", ev, err)
		}
	}
}

func TestFeatureAndBugReachDone(t *testing.T) {
	for _, typ := range store.WorkTypes {
		d := Definitions[typ]
		w := store.WorkItem{Type: typ, Stage: d.Stages[0].Key, State: store.WorkNew}
		w, _ = Transition(d, w, EvStart, "")
		gates := 0
		for w.State != store.WorkDone {
			var err error
			switch w.State {
			case store.WorkReady:
				w, err = Transition(d, w, EvDispatch, "")
			case store.WorkRunning:
				w, err = Transition(d, w, EvSucceed, "")
			case store.WorkApproval:
				gates++
				w, err = Transition(d, w, EvApprove, "")
			}
			if err != nil {
				t.Fatalf("%s: %v", typ, err)
			}
		}
		want := map[string]int{store.WorkFeature: 2, store.WorkBug: 1}[typ]
		if gates != want {
			t.Errorf("%s: %d gates, want %d", typ, gates, want)
		}
	}
}

// Allowed agrees with Transition, minus what only the engine does.
func TestAllowedAgreesWithTransition(t *testing.T) {
	for _, d := range Definitions {
		for _, st := range d.Stages {
			for _, state := range store.WorkStates {
				for _, manual := range []bool{false, true} {
					w := store.WorkItem{Type: d.Type, Stage: st.Key, State: state}
					allowed := Allowed(d, w, manual)
					for _, ev := range PersonEvents {
						_, err := Transition(d, w, ev, "c")
						engineOnly := !manual && (ev == EvSucceed || ev == EvFail || (ev == EvReturn && state == store.WorkRunning))
						want := err == nil && !engineOnly
						if slices.Contains(allowed, ev) != want {
							t.Errorf("%s/%s/%s manual=%v: %s allowed=%v want %v", d.Type, st.Key, state, manual, ev, !want, want)
						}
					}
					if slices.Contains(allowed, EvDispatch) {
						t.Error("dispatch offered to a person")
					}
				}
			}
		}
	}
}
