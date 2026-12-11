package qa

import (
	"context"
	"strings"

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/store"
)

// JobQA is what the job pipeline's qa stage uses: it deploys a job's head
// and starts the QA agent on its spec.
type JobQA struct {
	*Tester
	Deployer *deploy.Deployer
}

// DeployJob deploys the job's head to env for testing and returns the
// deployment's id.
func (q JobQA) DeployJob(ctx context.Context, j store.Job, env string, actorID int64) (int64, error) {
	return q.Deployer.Deploy(ctx, deploy.Request{ProjectID: j.ProjectID, Env: env, JobID: j.ID, Commit: j.HeadCommit, ActorID: actorID})
}

// Report reads the QA agent's reply on a job's spec.
func (q JobQA) Report(j store.Job, reply string) (bool, string, error) {
	r, err := Parse(reply, []store.Spec{JobSpec(j)})
	if err != nil {
		return false, "", err
	}
	notes := strings.TrimSpace(r.Summary)
	if len(r.Results) == 1 && strings.TrimSpace(r.Results[0].Notes) != "" {
		notes = strings.TrimSpace(notes + "\n\n" + r.Results[0].Notes)
	}
	return r.Passed(), notes, nil
}
