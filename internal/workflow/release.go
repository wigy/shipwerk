package workflow

import (
	"context"
	"errors"
	"log"

	"github.com/wigy/shipwerk/internal/store"
)

// Releaser is what the release stage needs to release.
type Releaser interface {
	// Release releases everything waiting (the version chosen by the
	// rules when version is empty) and returns the release id.
	Release(ctx context.Context, projectID int64, version string, actorID int64) (int64, error)
}

// ReleaseStage waits until a release ships the item, then succeeds. A
// release is a batch made on the Releases page; with the release_live
// checkpoint automatic, an item reaching this stage starts one at once. A
// person may also report the stage's outcome (e.g. released by hand).
type ReleaseStage struct {
	Store    *store.Store
	Releaser Releaser
}

const releaseWait = "wait"

func (h ReleaseStage) AwaitsPerson(ref string) bool { return true }

func (h ReleaseStage) Start(ctx context.Context, run Run) (string, error) {
	auto, err := h.Store.ProjectCheckpoint(ctx, run.Item.ProjectID, "release_live")
	if err != nil {
		return "", err
	}
	if auto.IsAuto() {
		_, err := h.Releaser.Release(ctx, run.Item.ProjectID, "", run.ActorID)
		var invalid store.ValidationError
		if errors.As(err, &invalid) {
			// Not releasable now (e.g. no repository to tag): a person
			// releases from the Releases page.
			log.Printf("release of project %d for item %d: %v", run.Item.ProjectID, run.Item.ID, err)
		} else if err != nil {
			return "", err
		}
	}
	return releaseWait, nil
}

func (h ReleaseStage) Poll(ctx context.Context, run Run, ref string) (Outcome, error) {
	rel, err := h.Store.ItemRelease(ctx, run.Item.ID, run.StartedAt)
	if errors.Is(err, store.ErrNotFound) {
		return Outcome{Status: Pending, Waits: store.WaitsPerson, Message: "Waiting to be released: release it on the Releases page."}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	switch rel.Status {
	case store.ReleaseDeploying:
		return Outcome{Status: Pending, Message: "Releasing " + rel.Version + ": deploying to production."}, nil
	case store.ReleaseFailed:
		why := rel.Error
		if why == "" {
			why = rel.DeployError
		}
		return Outcome{Status: Pending, Waits: store.WaitsPerson, Message: "Release " + rel.Version + " failed: " + why + ". Retry it on the Releases page."}, nil
	}
	return Outcome{Status: Succeeded, Message: "Released in " + rel.Version + "."}, nil
}

func (h ReleaseStage) Cancel(ctx context.Context, run Run, ref string) error { return nil }
