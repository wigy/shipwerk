package release

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// Automatic releases: while a project's release_live checkpoint is
// automatic, whatever waits (work items in the release stage, specs merged
// without one, and commits made outside Shipwerk when the project says so)
// is released at the times its release settings allow. A
// release is not made while the latest one deploys or failed (a person
// retries it), while production deploys, or while the project is stopped.

// Due tells why an automatic release of the project can't happen now, or
// "" when it may.
func (r *Releaser) Due(ctx context.Context, projectID int64) (string, error) {
	p, err := r.Store.Project(ctx, projectID)
	if err != nil {
		return "", err
	}
	if p.Stopped() {
		return "the project is stopped", nil
	}
	cp, err := r.Store.ProjectCheckpoint(ctx, projectID, "release_live")
	if err != nil {
		return "", err
	}
	if !cp.IsAuto() {
		return "releases are made by a person", nil
	}
	settings, err := r.Store.ProjectReleaseSettings(ctx, projectID)
	if err != nil {
		return "", err
	}
	if !settings.Open(r.now()) {
		return "automatic releases happen " + settings.Window(), nil
	}
	rels, err := r.Store.Releases(ctx, projectID)
	if err != nil {
		return "", err
	}
	if len(rels) > 0 {
		switch rels[0].Status {
		case store.ReleaseDeploying:
			return rels[0].Version + " is being deployed", nil
		case store.ReleaseFailed:
			return rels[0].Version + " failed: retry it on the Releases page", nil
		}
	}
	dep, err := r.Store.LatestDeployment(ctx, projectID, store.EnvProduction)
	if err == nil && dep.Status == store.DeployRunning {
		return "production is being deployed", nil
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	return "", nil
}

// ReleaseIfDue releases what waits when an automatic release of the
// project may happen now (Due), and returns the release's id; 0 when
// nothing was released.
func (r *Releaser) ReleaseIfDue(ctx context.Context, projectID, actorID int64) (int64, error) {
	why, err := r.Due(ctx, projectID)
	if err != nil || why != "" {
		return 0, err
	}
	p, err := r.Plan(ctx, projectID)
	if err != nil || p.Problem != "" || len(p.Items)+len(p.Specs) == 0 && !p.OnlyOther() {
		return 0, err
	}
	if p.OnlyOther() {
		settings, err := r.Store.ProjectReleaseSettings(ctx, projectID)
		if err != nil || !settings.Outside {
			return 0, err
		}
		why, err := r.outsideHeld(ctx, projectID, p, settings.Changelog)
		if err != nil {
			return 0, err
		}
		if r.setOutside(projectID, p.Commit, why); why != "" {
			return 0, nil
		}
	}
	// This plan, not a new one: CI passed on its commit.
	return r.release(ctx, projectID, p, "", actorID)
}

// Start looks at every project every interval until ctx ends and makes the
// automatic releases that are due, attributed to actorID.
func (r *Releaser) Start(ctx context.Context, every time.Duration, actorID int64) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
			ps, err := r.Store.Projects(ctx)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("automatic releases: %v", err)
				}
				continue
			}
			for _, p := range ps {
				if id, err := r.ReleaseIfDue(ctx, p.ID, actorID); err != nil && ctx.Err() == nil {
					log.Printf("automatic release of project %d: %v", p.ID, err)
				} else if id != 0 {
					log.Printf("project %d: automatic release %d", p.ID, id)
				}
			}
		}
	}()
}
