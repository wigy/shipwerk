package workflow

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/qa"
	"github.com/wigy/shipwerk/internal/store"
)

// Deployer is what the QA stage needs to deploy.
type Deployer interface {
	// Start deploys the default branch to env for a work item run and
	// returns the deployment id.
	Start(ctx context.Context, projectID int64, env string, workRunID, actorID int64) (int64, error)
	// Gone tells why a deployment runs no more, or "" when it does.
	Gone(ctx context.Context, dep store.Deployment) string
}

// Tester is what the QA stage needs from the QA agent.
type Tester interface {
	// Test starts the QA agent and returns its agent run id.
	Test(ctx context.Context, w store.WorkItem, dep store.Deployment, specs []store.Spec, actorID int64) (int64, error)
	Stop(ctx context.Context, runID, actorID int64) error
}

// PersonStep is a handler whose run can wait for a person to report the
// stage's outcome, as in a manual stage.
type PersonStep interface {
	AwaitsPerson(ref string) bool
}

// QAStage tests an item by hand, as the project's manual_testing checkpoint
// says. With no testing, or QA skipped, it passes at once. Otherwise it deploys the default
// branch to the QA server, or to production for a project without one (the
// deploy_qa checkpoint, or always for production, can make it wait for a
// person to press Deploy), and then either the QA agent follows each spec's
// manual testing section (failures return the item to coding) or a person
// does and reports the outcome.
//
// When every spec of the item with a testing section was already tested in
// its job, before the change merged, the stage passes at once.
//
// The run's ref tells where it is: "skip", "tested", "deploy-wait", "deploy:<id>",
// "await:<deployment id>" (a person tests), "test:<agent run id>" or
// "untested:<agent run id>" (the QA agent couldn't follow some steps with its
// tools, and failed none: a person tests).
type QAStage struct {
	Store  *store.Store
	Deploy Deployer
	Tester Tester
}

// QADeployWait is the ref of a QA run that waits for a person to deploy.
const QADeployWait = qaDeployWait

const (
	qaSkip       = "skip"
	qaTested     = "tested"
	qaUnit       = "unit" // no spec has anything to test by hand
	qaDeployWait = "deploy-wait"
	qaDeploy     = "deploy:"
	qaAwait      = "await:"
	qaTest       = "test:"
	qaUntested   = "untested:"
)

// AwaitsPerson: a person may report while the stage waits for them to
// deploy or to test.
func (h QAStage) AwaitsPerson(ref string) bool {
	return ref == qaDeployWait || strings.HasPrefix(ref, qaAwait) || strings.HasPrefix(ref, qaUntested)
}

func (h QAStage) mode(ctx context.Context, projectID int64) (string, error) {
	c, err := h.Store.ProjectCheckpoint(ctx, projectID, "manual_testing")
	return c.Mode, err
}

// ErrNoTestServer fails the stage when there is nowhere to test.
var ErrNoTestServer = store.ValidationError("No server to test on: add a QA or production deployment in the project's settings, then retry.")

func (h QAStage) Start(ctx context.Context, run Run) (string, error) {
	mode, err := h.mode(ctx, run.Item.ProjectID)
	if err != nil {
		return "", err
	}
	if !checkpoint.ManualTests(mode) {
		return qaSkip, nil
	}
	if specs, err := h.testable(ctx, run.Item); err != nil {
		return "", err
	} else if len(specs) == 0 {
		return qaUnit, nil
	}
	if tested, err := h.Store.ItemTestedInJobs(ctx, run.Item.ID); err != nil {
		return "", err
	} else if tested {
		return qaTested, nil
	}
	target, err := h.Store.TestTarget(ctx, run.Item.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrNoTestServer
	}
	if err != nil {
		return "", err
	}
	if target.Env == store.EnvQA {
		auto, err := h.Store.ProjectCheckpoint(ctx, run.Item.ProjectID, "deploy_qa")
		if err != nil {
			return "", err
		}
		if auto.IsAuto() {
			return h.deploy(ctx, run, target)
		}
	}
	return qaDeployWait, nil
}

func (h QAStage) deploy(ctx context.Context, run Run, target store.DeployTarget) (string, error) {
	if target.Env == store.EnvQA { // deploying would take the server from under another's test
		job, err := h.Store.QAHolder(ctx, run.Item.ProjectID, target.Env)
		if err != nil {
			return "", err
		}
		if job != 0 {
			return "", LaterError{fmt.Sprintf("Waiting for job %d's testing on %s to finish.", job, target.Label())}
		}
		item, err := h.Store.QAItemHolder(ctx, run.Item.ProjectID, target.Env)
		if err != nil {
			return "", err
		}
		if item != 0 && item != run.Item.ID {
			return "", LaterError{fmt.Sprintf("Waiting for work item %d's testing on %s to finish.", item, target.Label())}
		}
	}
	id, err := h.Deploy.Start(ctx, run.Item.ProjectID, target.Env, run.ID, run.ActorID)
	if errors.Is(err, store.ErrDeployRunning) {
		return "", LaterError{"Waiting for another deployment to " + target.Label() + " to finish."}
	}
	if err != nil {
		return "", err
	}
	return qaDeploy + strconv.FormatInt(id, 10), nil
}

// testable are the item's approved specs with a manual testing section.
func (h QAStage) testable(ctx context.Context, w store.WorkItem) ([]store.Spec, error) {
	specs, err := h.Store.WorkItemSpecs(ctx, w.ProjectID, w.ID)
	if err != nil {
		return nil, err
	}
	var out []store.Spec
	for _, sp := range specs {
		if sp.Status == store.SpecApproved && strings.TrimSpace(sp.TestMD) != "" {
			out = append(out, sp)
		}
	}
	return out, nil
}

func (h QAStage) Poll(ctx context.Context, run Run, ref string) (Outcome, error) {
	w := run.Item
	kind, id := ref, int64(0)
	for _, p := range []string{qaDeploy, qaAwait, qaTest, qaUntested} {
		if rest, ok := strings.CutPrefix(ref, p); ok {
			kind = p
			var err error
			if id, err = strconv.ParseInt(rest, 10, 64); err != nil {
				return Outcome{}, fmt.Errorf("bad ref %q", ref)
			}
		}
	}
	switch kind {
	case qaSkip:
		return Outcome{Status: Succeeded, Message: "Manual testing is off for this project."}, nil
	case qaTested:
		return Outcome{Status: Succeeded, Message: "Each spec was tested before its change merged."}, nil
	case qaUnit:
		return Outcome{Status: Succeeded, Message: "No spec has anything to test by hand: their automated tests check them."}, nil
	case qaDeployWait:
		dep, err := h.Store.RunDeployment(ctx, run.ID)
		if errors.Is(err, store.ErrNotFound) {
			target, err := h.Store.TestTarget(ctx, w.ProjectID)
			if err != nil {
				return Outcome{Status: Failed, Message: ErrNoTestServer.Error()}, nil
			}
			return Outcome{Status: Pending, Waits: store.WaitsPerson, Message: "Waiting for a person to deploy to " + target.Label() +
				": press Deploy, or report the outcome if it was tested otherwise."}, nil
		}
		if err != nil {
			return Outcome{}, err
		}
		return Outcome{Status: Pending, Message: deployingMessage(dep), Ref: qaDeploy + strconv.FormatInt(dep.ID, 10)}, nil
	case qaDeploy:
		dep, err := h.Store.Deployment(ctx, w.ProjectID, id)
		if err != nil {
			return Outcome{}, err
		}
		switch dep.Status {
		case store.DeployRunning:
			return Outcome{Status: Pending, Message: deployingMessage(dep)}, nil
		case store.DeployFailed:
			return Outcome{Status: Failed, Message: fmt.Sprintf("Deployment %d to %s failed: %s", dep.ID, store.EnvLabel(dep.Env), dep.Error)}, nil
		}
		return h.afterDeploy(ctx, run, dep)
	case qaAwait:
		dep, err := h.Store.Deployment(ctx, w.ProjectID, id)
		if err != nil {
			return Outcome{}, err
		}
		if dep.Ended != "" {
			return endedOutcome(dep), nil
		}
		return Outcome{Status: Pending, Waits: store.WaitsPerson, Message: awaitMessage(dep)}, nil
	case qaTest:
		return h.pollTest(ctx, run, id)
	case qaUntested:
		dep, err := h.Store.RunDeployment(ctx, run.ID)
		if err != nil {
			return Outcome{}, err
		}
		if dep.Ended != "" { // the server doesn't wait for a person (store.QAItemHolder)
			return Outcome{Status: Pending, Waits: store.WaitsPerson, Message: "The QA agent couldn't test everything, and its deployment runs no more (" + dep.Ended + "). " +
				"Report the outcome if you tested it otherwise: succeed, or return to coding with what failed. To have it deployed and tested again, report fail, then retry."}, nil
		}
		r, err := h.Store.Run(ctx, id)
		if err != nil {
			return Outcome{}, err
		}
		return h.report(ctx, run, r)
	}
	return Outcome{}, fmt.Errorf("bad ref %q", ref)
}

func deployingMessage(dep store.Deployment) string {
	return fmt.Sprintf("Deploying %s to %s (deployment %d).", short(dep.Commit), store.EnvLabel(dep.Env), dep.ID)
}

func awaitMessage(dep store.Deployment) string {
	at := ""
	if dep.URL != "" {
		at = " at " + dep.URL
	}
	return fmt.Sprintf("Deployed %s to %s%s. Follow each spec's manual testing section there, then report: "+
		"succeed, fail, or return to coding with what failed.", short(dep.Commit), store.EnvLabel(dep.Env), at)
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// endedOutcome is for a deployment that ended before its testing did.
func endedOutcome(dep store.Deployment) Outcome {
	return Outcome{Status: Failed, Message: fmt.Sprintf("Deployment %d runs no more: %s. Retry to deploy again.", dep.ID, dep.Ended)}
}

// maxTestDeploys bounds how often one run deploys again by itself.
const maxTestDeploys = 3

// redeploy deploys again after the deployment under test went away, when
// the project deploys to QA automatically; otherwise a person retries.
func (h QAStage) redeploy(ctx context.Context, run Run, dep store.Deployment, why string) (Outcome, error) {
	dep.Ended = why
	auto, err := h.Store.ProjectCheckpoint(ctx, run.Item.ProjectID, "deploy_qa")
	if err != nil {
		return Outcome{}, err
	}
	n, err := h.Store.TestDeployments(ctx, dep)
	if err != nil {
		return Outcome{}, err
	}
	target, err := h.Store.TestTarget(ctx, run.Item.ProjectID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Outcome{}, err
	}
	if err != nil || !auto.IsAuto() || dep.Env != store.EnvQA || target.Env != dep.Env || n >= maxTestDeploys {
		return endedOutcome(dep), nil
	}
	ref, err := h.deploy(ctx, run, target)
	var later LaterError
	if errors.As(err, &later) {
		return Outcome{Status: Pending, Waits: store.WaitsTurn, Message: later.Reason}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Status: Pending, Ref: ref, Message: fmt.Sprintf("Deployment %d went away before testing ended (%s): deploying again.", dep.ID, why)}, nil
}

// afterDeploy starts testing on a finished deployment.
func (h QAStage) afterDeploy(ctx context.Context, run Run, dep store.Deployment) (Outcome, error) {
	mode, err := h.mode(ctx, run.Item.ProjectID)
	if err != nil {
		return Outcome{}, err
	}
	if dep.Ended != "" {
		if mode == checkpoint.TestAgent {
			return h.redeploy(ctx, run, dep, dep.Ended)
		}
		return endedOutcome(dep), nil
	}
	await := Outcome{Status: Pending, Waits: store.WaitsPerson, Message: awaitMessage(dep), Ref: qaAwait + strconv.FormatInt(dep.ID, 10)}
	switch mode {
	case checkpoint.TestNone, checkpoint.TestSkip:
		return Outcome{Status: Succeeded, Message: "Manual testing was turned off for this project."}, nil
	case checkpoint.TestHuman:
		return await, nil
	}
	specs, err := h.testable(ctx, run.Item)
	if err != nil {
		return Outcome{}, err
	}
	if len(specs) == 0 {
		await.Message = "Deployed, but no spec of this item has a manual testing section for the QA agent. " +
			"Test it yourself and report, or add sections to the specs and retry."
		return await, nil
	}
	id, err := h.Tester.Test(ctx, run.Item, dep, specs, run.ActorID)
	var busy store.AgentBusyError
	var stopped store.AgentStoppedError
	switch {
	case errors.Is(err, store.ErrRunActive):
		return Outcome{Status: Pending, Waits: store.WaitsTurn, Message: "Waiting for the QA agent to finish testing another item."}, nil
	case errors.As(err, &busy):
		return Outcome{Status: Pending, Waits: store.WaitsTurn, Message: busy.Error()}, nil
	case errors.As(err, &stopped):
		return Outcome{Status: Pending, Waits: store.WaitsPerson, Message: stopped.Error()}, nil
	case err != nil:
		return Outcome{}, err
	}
	return Outcome{Status: Pending, Message: "The QA agent is testing.", Ref: qaTest + strconv.FormatInt(id, 10)}, nil
}

func (h QAStage) pollTest(ctx context.Context, run Run, runID int64) (Outcome, error) {
	r, err := h.Store.Run(ctx, runID)
	if err != nil {
		return Outcome{}, err
	}
	switch r.Status {
	case "running":
		return Outcome{Status: Pending, Message: "The QA agent is testing."}, nil
	case "failed":
		switch r.Outcome() {
		case "interrupted":
			// The server restarted during the run: test again on the
			// same deployment.
			dep, err := h.Store.RunDeployment(ctx, run.ID)
			if err != nil {
				return Outcome{}, err
			}
			return h.afterDeploy(ctx, run, dep)
		case "stopped":
			return Outcome{Status: Failed, Message: "The QA run was stopped by " + r.StoppedBy + "."}, nil
		}
		return Outcome{Status: Failed, Message: "The QA agent failed: " + r.Error + ". Retry, or test by hand."}, nil
	}
	out, err := h.report(ctx, run, r)
	if err != nil || out.Status == Succeeded {
		return out, err
	}
	// Whatever it found, a server that went away says nothing of the work.
	dep, err := h.Store.RunDeployment(ctx, run.ID)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	if why := h.Deploy.Gone(ctx, dep); why != "" {
		return h.redeploy(ctx, run, dep, why)
	}
	return out, nil
}

// report acts on the QA agent's finished run: failures return the item to
// coding; steps it couldn't follow, with no failure, wait for a person to
// test and report.
func (h QAStage) report(ctx context.Context, run Run, r store.Run) (Outcome, error) {
	agent, err := h.Store.Agent(ctx, r.AgentKey)
	if err != nil {
		return Outcome{}, err
	}
	specs, err := h.testable(ctx, run.Item)
	if err != nil {
		return Outcome{}, err
	}
	report, err := qa.Parse(r.Response, specs)
	if err != nil {
		return Outcome{Status: Failed, Message: "The QA agent's report doesn't match the item's specs: " + err.Error()}, nil
	}
	if report.Failed() {
		return Outcome{Status: Returned, ActorID: agent.ActorID, Message: report.Failures(specs)}, nil
	}
	if !report.Passed() {
		return Outcome{Status: Pending, Waits: store.WaitsPerson, Ref: qaUntested + strconv.FormatInt(r.ID, 10),
			Message: report.Untested(specs) + "\n\nTest those by hand, then report: succeed, fail, or return to coding with what failed."}, nil
	}
	return Outcome{Status: Succeeded, ActorID: agent.ActorID,
		Message: fmt.Sprintf("The QA agent tested %d spec(s): all passed. %s", len(specs), strings.TrimSpace(report.Summary))}, nil
}

func (h QAStage) Cancel(ctx context.Context, run Run, ref string) error {
	if rest, ok := strings.CutPrefix(ref, qaTest); ok {
		if id, err := strconv.ParseInt(rest, 10, 64); err == nil {
			return h.Tester.Stop(ctx, id, run.ActorID)
		}
	}
	return nil // a deployment runs to its end
}
