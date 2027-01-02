package store

import (
	"context"
	"slices"
	"strings"
)

// Who a deployment is for (Deployment.ForPerson). A QA Runner gives each its
// own address, so one can be tested while another is kept for a person. On
// other servers, which run one version at a time, all are ForTest.
const (
	ForTest       = 0 // tested next, by the QA agent or a person: these take turns
	ForPersonKept = 1 // the QA agent left the change to a person: kept up, or put back, by Shipwerk
	ForPersonAsks = 2 // the same, but the person pressed Deploy
)

// NoRoom is the error of a deployment for a person that found no free place
// on the QA Runner. It is tried again later.
const NoRoom = "the QA server had no room for it"

// PersonJob is a job whose change the QA agent left to a person.
type PersonJob struct {
	Job
	Deployment Deployment // of its head, if HasDeployment
	HasDeploy  bool
	Kept       int // how often Shipwerk put this head up for a person in the last hours
}

// MaxKept is how often Shipwerk puts a change up for a person within 6
// hours: one that keeps ending, as its app crashes, say, isn't built again
// and again.
const MaxKept = 3

// GivenUp tells whether its deployments ended too often lately.
func (j PersonJob) GivenUp() bool {
	return j.Kept >= MaxKept && j.HasDeploy && j.Deployment.Status == DeployDone && j.Deployment.Ended != ""
}

// Failed tells whether its deployment failed for a reason of its own, so
// trying again needs a person.
func (j PersonJob) Failed() bool {
	return j.HasDeploy && j.Deployment.Status == DeployFailed && j.Deployment.Error != NoRoom
}

// PersonJobs returns the project's jobs whose change the QA agent left to a
// person, in the order they get the place for it: first the one a person
// pressed Deploy for last, then the longest waiting, and last those whose
// deployment failed or keeps ending.
func (s *Store) PersonJobs(ctx context.Context, projectID int64) ([]PersonJob, error) {
	jobs, err := s.queryJobs(ctx, `WHERE j.project_id = ? AND j.stage = 'qa' AND j.status IN ('queued', 'running', 'waiting')
		AND j.qa_person_head != '' AND j.qa_person_head = j.head_commit AND j.tested_head != j.head_commit
		ORDER BY j.qa_person_since, j.id`, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]PersonJob, 0, len(jobs))
	for _, j := range jobs {
		p := PersonJob{Job: j}
		if j.QADeployment != 0 {
			d, err := s.Deployment(ctx, projectID, j.QADeployment)
			if err != nil {
				return nil, err
			}
			if d.Commit == j.HeadCommit {
				p.Deployment, p.HasDeploy = d, true
			}
		}
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deployments WHERE job_id = ? AND commit_sha = ? AND for_person = 1 AND status = 'done'
			AND started_at > strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-6 hours')`, j.ID, j.HeadCommit).Scan(&p.Kept)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	// 0 asked for and not deployed yet, 1 asked for, 2 waiting, 3 failed.
	rank := func(j PersonJob) int {
		switch {
		case j.Failed(), j.GivenUp():
			return 3
		case j.QADeployHead != j.HeadCommit:
			return 2
		case !j.HasDeploy:
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b PersonJob) int {
		ra, rb := rank(a), rank(b)
		if ra != rb {
			return ra - rb
		}
		if ra == 1 {
			return int(b.Deployment.ID - a.Deployment.ID)
		}
		return 0
	})
	return out, nil
}

// PersonProjects returns the projects that have PersonJobs.
func (s *Store) PersonProjects(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT project_id FROM jobs WHERE stage = 'qa' AND status IN ('queued', 'running', 'waiting')
		AND qa_person_head != '' AND qa_person_head = head_commit ORDER BY project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SetForPerson says who a deployment is for. Only QA Runners' deployments
// can be for a person.
func (s *Store) SetForPerson(ctx context.Context, deploymentID int64, who int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE deployments SET for_person = ? WHERE id = ? AND runner_api != '' AND for_person != ?`, who, deploymentID, who)
	return err
}

// DeployingNow tells whether a deployment to env is under way.
func (s *Store) DeployingNow(ctx context.Context, projectID int64, env string) (bool, error) {
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE project_id = ? AND env = ? AND status = 'running')`, projectID, env).Scan(&on)
	return on, err
}

// AttachPersonDeployment makes a deployment that of j's head, if j still
// waits for a person with that head.
func (s *Store) AttachPersonDeployment(ctx context.Context, j Job, deploymentID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET qa_deployment = ?, qa_run = NULL
		WHERE id = ? AND status = 'waiting' AND stage = 'qa' AND head_commit = ? AND qa_person_head = head_commit AND COALESCE(qa_deployment, 0) = ?`,
		deploymentID, j.ID, j.HeadCommit, j.QADeployment)
	return err
}

// SetWaitReason changes what a job waiting in QA says, if it still says old.
func (s *Store) SetWaitReason(ctx context.Context, j Job, reason string) error {
	if reason == j.Reason {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET reason = ? WHERE id = ? AND status = 'waiting' AND stage = 'qa' AND reason = ?`, reason, j.ID, j.Reason)
	return err
}

// personLine starts the reason of a job the QA agent left to a person, once
// its deployment has changed since.
const personLine = "The QA agent left this change to a person. "

// PersonReason is why such a job waits, with where its deployment stands
// (state). What the QA agent found stays below. A person's planned test
// (asks) has nothing to keep.
func PersonReason(old, state string, asks bool) string {
	if asks {
		return state
	}
	first, details, more := strings.Cut(old, "\n")
	switch {
	case more: // the first line told where it ran and what to do
		return personLine + state + "\n" + details
	case strings.HasPrefix(first, personLine):
		return personLine + state
	}
	return personLine + state + "\nBefore that: " + old
}

// SaysPersonState tells whether a reason comes from PersonReason.
func SaysPersonState(reason string) bool { return strings.HasPrefix(reason, personLine) }
