package workflow

import (
	"context"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

// In a stopped project a running stage finishes, and the next one waits.
func TestStoppedProjectStartsNoStage(t *testing.T) {
	ctx := context.Background()
	e := setup(t, StageSpecs, StageCoding)
	id := e.create(t, store.WorkBug, true)
	e.tick(1)
	is(t, e.item(t, id), StageSpecs, store.WorkRunning)
	if _, err := e.st.StopProject(ctx, 1, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	e.h[StageSpecs].then(Outcome{Status: Succeeded})
	e.tick(3)
	is(t, e.item(t, id), StageCoding, store.WorkReady)
	if _, err := e.st.StartProject(ctx, 1); err != nil {
		t.Fatal(err)
	}
	e.tick(1)
	is(t, e.item(t, id), StageCoding, store.WorkRunning)
}
