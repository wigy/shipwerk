package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// QA deploys jobs and runs the QA agent for the qa stage (qa.JobQA).
type QA interface {
	// DeployJob deploys the job's head to env, to be tested or for a person
	// (store.ForTest, …), and returns the deployment id.
	DeployJob(ctx context.Context, j store.Job, env string, forPerson int, actorID int64) (int64, error)
	// TestJob starts the QA agent on the job's spec as deployed by dep and
	// returns its agent run id.
	TestJob(ctx context.Context, j store.Job, dep store.Deployment, actorID int64) (int64, error)
	// Gone tells why a deployment runs no more, or "" when it does.
	Gone(ctx context.Context, dep store.Deployment) string
	// Report reads the QA agent's reply: its verdict on the spec, and what
	// it found.
	Report(j store.Job, reply string) (verdict QAVerdict, notes string, err error)
}

// QAVerdict is the QA agent's verdict on a job's spec.
type QAVerdict int

const (
	QAFailed QAVerdict = iota
	QAPassed
	QAUntestable // it couldn't follow the testing steps with its tools: a person tests
)

// QA stage limits.
const (
	QAPollInterval = 5 * time.Second  // while deploying or the QA agent tests
	QAHeldInterval = 30 * time.Second // while another job holds the test server
	MaxTestDeploys = 3                // deployments of one head when they go away under test, before a person decides
	MaxQARounds    = 2                // QA agent failures sent back to the coding agent before a person decides
)

// qa tests the job's head on the project's test server, as the
// manual_testing checkpoint says: not at all, by a person (who accepts or
// declines with a comment) or by the QA agent (whose failures go back to
// the coding agent). The head is deployed automatically when deploy_qa is
// automatic and the QA server isn't held by another job's testing;
// otherwise a person presses Deploy.
func (o *Orchestrator) qa(ctx context.Context, s *step) outcome {
	j := s.j
	if j.Tested() {
		return advance(j, "Tested "+short(j.HeadCommit)+" already.")
	}
	cp, err := o.store.ProjectCheckpoint(ctx, j.ProjectID, "manual_testing")
	if err != nil {
		return fail(j, err.Error())
	}
	if cp.Mode == checkpoint.TestSkip {
		return s.skipTest(ctx, "No testing: this project skips QA.")
	}
	if !checkpoint.ManualTests(cp.Mode) {
		return s.skipTest(ctx, "No testing: manual testing is off for this project.")
	}
	if strings.TrimSpace(j.SpecTest) == "" {
		return s.skipTest(ctx, "No testing: the spec has no manual testing section.")
	}
	target, err := o.store.TestTarget(ctx, j.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return wait(j, "No server to test on: add a QA or production server in the project's settings, then retry, or continue without testing.")
	}
	if err != nil {
		return fail(j, err.Error())
	}
	// The QA agent couldn't settle this head, so a person tests it.
	person := j.QAPersonHead != "" && j.QAPersonHead == j.HeadCommit
	dep, deployed := s.deployment(ctx, target.Env)
	if !deployed {
		// A person who pressed Deploy to test gets the head at once.
		if !person || j.QADeployHead != j.HeadCommit {
			if out, merged := o.catchUp(ctx, s); merged {
				return out
			}
		}
		return s.deployForTest(ctx, target)
	}
	switch dep.Status {
	case store.DeployRunning:
		return later(j, QAPollInterval, fmt.Sprintf("Deploying %s to %s (deployment %d)", short(j.HeadCommit), target.Label(), dep.ID))
	case store.DeployFailed:
		return wait(j, fmt.Sprintf("Deployment %d of %s to %s failed: %s. Retry to deploy again, or continue without testing.",
			dep.ID, short(j.HeadCommit), target.Label(), dep.Error))
	}
	if dep.Ended != "" && j.QARun == 0 {
		if cp.Mode == checkpoint.TestAgent && !person {
			return s.redeploy(ctx, dep, dep.Ended)
		}
		return wait(j, "The test deployment runs no more: "+dep.Ended+". Deploy it again to test it, or continue without testing.")
	}
	if cp.Mode == checkpoint.TestHuman || person {
		return ask(j, testIt(j, target, dep))
	}
	out := s.agentTest(ctx, dep)
	if out.status == store.JobWaiting {
		// It stays up for them where there is a place for that, and the next
		// change is tested beside it.
		bg := context.WithoutCancel(ctx)
		if err := s.update(bg, store.JobFields{"qa_person_head": j.HeadCommit, "qa_person_since": isoTime(s.o.Now()), "qa_deploy_head": ""}); err != nil {
			return fail(j, err.Error())
		}
		if err := s.o.store.SetForPerson(bg, dep.ID, store.ForPersonKept); err != nil {
			return fail(j, err.Error())
		}
	}
	return out
}

func at(url string) string {
	if url == "" {
		return ""
	}
	return " at " + url
}

// redeploy deploys the head again after its test deployment went away: that
// is the server's trouble, not the change's.
func (s *step) redeploy(ctx context.Context, dep store.Deployment, why string) outcome {
	n, err := s.o.store.TestDeployments(ctx, dep)
	if err != nil {
		return fail(s.j, err.Error())
	}
	if n >= MaxTestDeploys {
		return wait(s.j, fmt.Sprintf("The test deployment went away %d times before testing ended, the last time as %s. Retry to deploy again, or continue without testing.", n, why))
	}
	if err := s.update(ctx, store.JobFields{"qa_deployment": nil, "qa_run": nil}); err != nil {
		return fail(s.j, err.Error())
	}
	s.logf("Deployment %d went away before testing ended (%s): deploying again", dep.ID, why)
	return later(s.j, QAPollInterval, fmt.Sprintf("Deployment %d went away before testing ended (%s): deploying again", dep.ID, why))
}

// skipTest records that the head needs no testing and continues.
func (s *step) skipTest(ctx context.Context, msg string) outcome {
	if err := s.update(ctx, store.JobFields{"tested_head": s.j.HeadCommit, "test_status": store.TestSkipped}); err != nil {
		return fail(s.j, err.Error())
	}
	return advance(s.j, msg)
}

// deployment is the job's deployment of its current head to env, if any.
func (s *step) deployment(ctx context.Context, env string) (store.Deployment, bool) {
	if s.j.QADeployment == 0 {
		return store.Deployment{}, false
	}
	dep, err := s.o.store.Deployment(ctx, s.j.ProjectID, s.j.QADeployment)
	if err != nil || dep.Commit != s.j.HeadCommit || dep.Env != env {
		s.update(ctx, store.JobFields{"qa_deployment": nil}) // an earlier head's
		return store.Deployment{}, false
	}
	return dep, true
}

// deployForTest deploys the head, if it may now.
func (s *step) deployForTest(ctx context.Context, target store.DeployTarget) outcome {
	j := s.j
	if j.QADeployHead != j.HeadCommit { // no person asked for it
		auto := false
		if target.Env == store.EnvQA {
			cp, err := s.o.store.ProjectCheckpoint(ctx, j.ProjectID, "deploy_qa")
			if err != nil {
				return fail(j, err.Error())
			}
			auto = cp.IsAuto()
		}
		if !auto {
			return ask(j, fmt.Sprintf("Ready for testing: deploy %s to %s, then test it.", short(j.HeadCommit), target.Label()))
		}
		holder, err := s.o.store.QAHolder(ctx, j.ProjectID, target.Env)
		if err != nil {
			return fail(j, err.Error())
		}
		if holder != 0 && holder != j.ID {
			return later(j, QAHeldInterval, fmt.Sprintf("Waiting for job %d's testing on %s to finish", holder, target.Label()))
		}
		item, err := s.o.store.QAItemHolder(ctx, j.ProjectID, target.Env)
		if err != nil {
			return fail(j, err.Error())
		}
		if item != 0 {
			return later(j, QAHeldInterval, fmt.Sprintf("Waiting for work item %d's testing on %s to finish", item, target.Label()))
		}
	}
	if s.o.QA == nil {
		return wait(j, "This server can't deploy for testing. Continue without testing, or test it elsewhere and accept it.")
	}
	who := store.ForTest
	if j.QAPersonHead == j.HeadCommit {
		who = store.ForPersonAsks
	}
	id, err := s.o.QA.DeployJob(ctx, j, target.Env, who, s.o.systemActor(ctx))
	var verr store.ValidationError
	switch {
	case errors.Is(err, store.ErrDeployRunning):
		return later(j, QAPollInterval*3, "Waiting for another deployment to "+target.Label()+" to finish")
	case errors.As(err, &verr):
		return wait(j, "Can't deploy for testing: "+err.Error())
	case err != nil:
		return fail(j, err.Error())
	}
	if err := s.update(ctx, store.JobFields{"qa_deployment": id, "qa_run": nil}); err != nil {
		return fail(j, err.Error())
	}
	s.logf("Deploying %s to %s for testing (deployment %d)", short(j.HeadCommit), target.Label(), id)
	return later(j, QAPollInterval, fmt.Sprintf("Deploying %s to %s (deployment %d)", short(j.HeadCommit), target.Label(), id))
}

// agentTest starts the QA agent on the deployed head, or acts on its
// finished run.
func (s *step) agentTest(ctx context.Context, dep store.Deployment) outcome {
	j := s.j
	if s.o.QA == nil {
		return wait(j, "The QA agent isn't available here. Test it yourself, then accept or decline it.")
	}
	if j.QARun != 0 {
		r, err := s.o.store.Run(ctx, j.QARun)
		if err != nil {
			return fail(j, err.Error())
		}
		switch {
		case r.Status == "running":
			return later(j, QAPollInterval, "The QA agent is testing")
		case r.Status == "failed" && r.Outcome() == "stopped":
			return wait(j, "The QA agent's run was stopped by "+r.StoppedBy+". Retry, or test it yourself.")
		case r.Status == "failed" && r.Outcome() != "interrupted":
			return wait(j, "The QA agent failed: "+r.Error+". Retry, or test it yourself.")
		case r.Status == "done":
			return s.applyTest(ctx, dep, r)
		}
		// Interrupted by a restart: test again.
	}
	id, err := s.o.QA.TestJob(ctx, j, dep, s.o.systemActor(ctx))
	var busy store.AgentBusyError
	var stopped store.AgentStoppedError
	switch {
	case errors.Is(err, store.ErrRunActive):
		return later(j, AgentRetryDelay, "Waiting for the QA agent to finish testing another change")
	case errors.As(err, &busy):
		return later(j, AgentRetryDelay, busy.Error())
	case errors.As(err, &stopped):
		return later(j, AgentRetryDelay, stopped.Error())
	case err != nil:
		return fail(j, err.Error())
	}
	if err := s.update(ctx, store.JobFields{"qa_run": id}); err != nil {
		return fail(j, err.Error())
	}
	s.logf("The QA agent tests %s (run #%d)", short(j.HeadCommit), id)
	return later(j, QAPollInterval, "The QA agent is testing")
}

// applyTest acts on the QA agent's finished run: a pass continues to
// merge; a failure goes back to the coding agent at most MaxQARounds times;
// steps it couldn't follow wait for a person to test, since the coding
// agent can't change that.
func (s *step) applyTest(ctx context.Context, dep store.Deployment, r store.Run) outcome {
	j := s.j
	bg := context.WithoutCancel(ctx)
	agent, err := s.o.store.Agent(ctx, r.AgentKey)
	if err != nil {
		return fail(j, err.Error())
	}
	verdict, notes, err := s.o.QA.Report(j, r.Response)
	if err != nil {
		w := wait(j, "The QA agent's report is unusable ("+err.Error()+"). Retry, or test it yourself.")
		w.actorID = agent.ActorID
		return w
	}
	if verdict != QAPassed {
		if why := s.o.QA.Gone(ctx, dep); why != "" {
			return s.redeploy(ctx, dep, why)
		}
	}
	if verdict == QAUntestable {
		if err := s.update(ctx, store.JobFields{"qa_run": nil}); err != nil {
			return fail(j, err.Error())
		}
		w := wait(j, fmt.Sprintf("The QA agent couldn't follow the testing steps on %s%s with its tools. Test it yourself, then accept it or decline it with a comment, or continue without testing.\nQA agent: %s",
			store.EnvLabel(dep.Env), at(dep.URL), clip(notes, 400)))
		w.actorID = agent.ActorID
		return w
	}
	passed := verdict == QAPassed
	t := store.JobTest{JobID: j.ID, Head: j.HeadCommit, Passed: passed, Comment: notes, DeploymentID: dep.ID, RunID: r.ID}
	if err := s.o.store.AddJobTest(bg, t, agent.ActorID); err != nil {
		return fail(j, err.Error())
	}
	var out outcome
	switch {
	case passed:
		if err := s.update(ctx, store.JobFields{"tested_head": j.HeadCommit, "test_status": store.TestPassed, "qa_run": nil}); err != nil {
			return fail(j, err.Error())
		}
		if err := s.settle(bg, disputeQA); err != nil {
			return fail(j, err.Error())
		}
		out = advance(j, "The QA agent tested "+short(j.HeadCommit)+": passed. "+notes)
	case j.DisputedBy == disputeQA:
		out = disagreement(j, "The QA agent failed "+short(j.HeadCommit)+" again", "QA agent", notes,
			"Accept the change, decline it with a comment, or retry to test again.")
	case j.QARounds >= MaxQARounds:
		out = wait(j, fmt.Sprintf("The QA agent found failures again after %d rounds. Read its notes, then accept the change, decline it with a comment, or retry.", j.QARounds))
	default:
		if err := s.o.store.AddFeedback(bg, j.ID, "qa", fmt.Sprintf("The QA agent tested commit %s on %s and it failed:\n\n%s", short(j.HeadCommit), store.EnvLabel(dep.Env), notes)); err != nil {
			return fail(j, err.Error())
		}
		if err := s.update(ctx, store.JobFields{"qa_rounds": j.QARounds + 1, "qa_run": nil, "qa_deployment": nil}); err != nil {
			return fail(j, err.Error())
		}
		out = back(store.StageImplement, fmt.Sprintf("The QA agent found failures in %s; back to the coding agent (round %d of %d).", short(j.HeadCommit), j.QARounds+1, MaxQARounds))
	}
	out.actorID = agent.ActorID
	return out
}

// declineFeedback is what the coding agent gets when a person declines.
func declineFeedback(j store.Job, dep store.Deployment, comment string) string {
	where := "the test server"
	if dep.ID != 0 {
		where = store.EnvLabel(dep.Env)
	}
	return fmt.Sprintf("A person tested commit %s on %s by the spec's testing steps and declined it:\n\n%s\n\nThe testing steps:\n\n%s",
		short(j.HeadCommit), where, strings.TrimSpace(comment), strings.TrimSpace(j.SpecTest))
}
