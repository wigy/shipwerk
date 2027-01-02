package qa

import (
	"context"
	"strings"

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/store"
)

// JobQA is what the job pipeline's qa stage uses: it deploys a job's head
// and starts the QA agent on its spec.
type JobQA struct {
	*Tester
	Deployer *deploy.Deployer
}

// DeployJob deploys the job's head to env, to be tested or for a person, and
// returns the deployment's id.
func (q JobQA) DeployJob(ctx context.Context, j store.Job, env string, forPerson int, actorID int64) (int64, error) {
	return q.Deployer.Deploy(ctx, deploy.Request{ForPerson: forPerson, ProjectID: j.ProjectID, Env: env, JobID: j.ID, Commit: j.HeadCommit, ActorID: actorID})
}

// Gone tells why a deployment runs no more, or "" when it does.
func (q JobQA) Gone(ctx context.Context, dep store.Deployment) string {
	return q.Deployer.Gone(ctx, dep)
}

// Report reads the QA agent's reply on a job's spec.
func (q JobQA) Report(j store.Job, reply string) (orchestrator.QAVerdict, string, error) {
	r, err := Parse(reply, []store.Spec{JobSpec(j)})
	if err != nil {
		return orchestrator.QAFailed, "", err
	}
	res := r.Results[0]
	notes := strings.TrimSpace(r.Summary)
	if res.told() != "" {
		notes = strings.TrimSpace(notes + "\n\n" + res.told())
	}
	switch {
	case res.Passed:
		return orchestrator.QAPassed, notes, nil
	case res.Untestable:
		return orchestrator.QAUntestable, notes, nil
	}
	return orchestrator.QAFailed, notes, nil
}
