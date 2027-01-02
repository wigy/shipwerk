package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

const (
	PlaceInterval = 15 * time.Second // between looks at the place for a person
	NoRoomPause   = 10 * time.Minute // before trying again on a full QA server
)

// A change the QA agent leaves to a person stays up on a QA Runner beside
// the one being tested, so the person can open it when they come. There is
// one such place: PlaceForPeople keeps the first of store.PersonJobs there,
// deploying it again when it has lost it, and says on each such job where it
// stands. Servers that run one version at a time have no such place.

func (o *Orchestrator) watchPlaces(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			o.PlaceForPeople(ctx)
		}
	}
}

// PlaceForPeople looks once at every project that has such changes.
func (o *Orchestrator) PlaceForPeople(ctx context.Context) {
	projects, err := o.store.PersonProjects(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("orchestrator: changes for people to test: %v", err)
		}
		return
	}
	for _, id := range projects {
		if err := o.placeForPeople(ctx, id); err != nil && ctx.Err() == nil {
			log.Printf("orchestrator: changes for people to test in project %d: %v", id, err)
		}
	}
}

func (o *Orchestrator) placeForPeople(ctx context.Context, projectID int64) error {
	target, err := o.store.TestTarget(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !target.Runner() {
		return nil
	}
	if err != nil {
		return err
	}
	cp, err := o.store.ProjectCheckpoint(ctx, projectID, "deploy_qa")
	if err != nil {
		return err
	}
	p, err := o.store.Project(ctx, projectID)
	if err != nil {
		return err
	}
	auto := cp.IsAuto() && !p.Stopped() && o.QA != nil
	jobs, err := o.store.PersonJobs(ctx, projectID)
	if err != nil {
		return err
	}
	for i, j := range jobs {
		if j.Status != store.JobWaiting {
			continue // its own step deploys it
		}
		if i == 0 && auto && o.mayPlace(j) {
			if j, err = o.place(ctx, j, target.Env); err != nil {
				return err
			}
		}
		if err := o.tellPlace(ctx, j, jobs[0], target, auto); err != nil {
			return err
		}
	}
	return nil
}

// mayPlace tells whether j, whose turn it is, should be deployed now.
func (o *Orchestrator) mayPlace(j store.PersonJob) bool {
	d := j.Deployment
	switch {
	case !j.HasDeploy:
		return true
	case j.Failed() || j.GivenUp() || d.Up() || d.Status == store.DeployRunning:
		return false
	case d.Status == store.DeployFailed: // no room
		at, ok := parseTime(d.FinishedAt)
		return !ok || o.Now().Sub(at) >= NoRoomPause
	}
	return true // it ended
}

// place deploys j's head for a person, unless another deployment is under
// way: then it is tried again at the next look.
func (o *Orchestrator) place(ctx context.Context, j store.PersonJob, env string) (store.PersonJob, error) {
	if busy, err := o.store.DeployingNow(ctx, j.ProjectID, env); err != nil || busy {
		return j, err
	}
	id, err := o.QA.DeployJob(ctx, j.Job, env, store.ForPersonKept, o.systemActor(ctx))
	if errors.Is(err, store.ErrDeployRunning) {
		return j, nil
	}
	if err != nil {
		return j, err
	}
	if err := o.store.AttachPersonDeployment(ctx, j.Job, id); err != nil {
		return j, err
	}
	j.Deployment, err = o.store.Deployment(ctx, j.ProjectID, id)
	j.HasDeploy, j.QADeployment = err == nil, id
	return j, err
}

// tellPlace puts where j's deployment stands in the reason it waits. While
// the deployment the QA agent tested is up, its own words say enough.
func (o *Orchestrator) tellPlace(ctx context.Context, j, first store.PersonJob, t store.DeployTarget, auto bool) error {
	d := j.Deployment
	up := j.HasDeploy && d.Up()
	if up && (j.Asks && strings.HasPrefix(j.Reason, "Deployed ") || !j.Asks && !store.SaysPersonState(j.Reason)) {
		return nil
	}
	var state string
	switch {
	case up:
		state = testIt(j.Job, t, d)
	case j.HasDeploy && d.Status == store.DeployRunning:
		state = fmt.Sprintf("It is being deployed to %s for them (deployment %d).", t.Label(), d.ID)
	case j.Failed():
		state = fmt.Sprintf("Deploying it to %s failed (deployment %d): %s. Deploy it again, or continue without testing.", t.Label(), d.ID, strings.TrimSuffix(d.Error, "."))
	case j.GivenUp():
		state = fmt.Sprintf("Its deployment on %s keeps ending (the last one: %s). Deploy it again, or continue without testing.", t.Label(), d.Ended)
	case !auto:
		state = fmt.Sprintf("It isn't on %s now: deploy it to test it, or continue without testing.", t.Label())
	case first.ID != j.ID:
		state = fmt.Sprintf("Job %d's change is on %s for a person first, and this one follows. Press Deploy to have it there now.", first.ID, t.Label())
	case d.Error == store.NoRoom:
		state = fmt.Sprintf("%s has no room for it now; it is put there as soon as there is.", t.Label())
	default:
		state = fmt.Sprintf("It is put on %s for them next.", t.Label())
	}
	return o.store.SetWaitReason(ctx, j.Job, store.PersonReason(j.Reason, state, j.Asks))
}

// testIt asks a person to test a job's deployed head.
func testIt(j store.Job, t store.DeployTarget, d store.Deployment) string {
	return fmt.Sprintf("Deployed %s to %s%s. Test it by the spec's testing steps, then accept it or decline it with a comment.",
		short(j.HeadCommit), t.Label(), at(d.URL))
}
