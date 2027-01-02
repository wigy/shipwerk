package workflow

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// SpecWriter is what the specs stage needs from the spec writer.
type SpecWriter interface {
	// WorkItem starts writing specs for an item and returns the agent run
	// id; approveNote, if set, approves the specs it stores.
	WorkItem(ctx context.Context, w store.WorkItem, feedback []string, approveNote string, actorID int64) (int64, error)
	Stop(ctx context.Context, runID, actorID int64) error
}

const (
	declinedMessage = "The spec writer found nothing to change: "
	declinedAdvice  = " Cancel the item if you agree, or retry."
)

// Declined returns the spec writer's reason when it found that an item needs
// no change and a person decides about it, else "".
func Declined(w store.WorkItem) string {
	why, ok := strings.CutPrefix(w.Message, declinedMessage)
	if !ok || w.State != store.WorkFailed {
		return ""
	}
	return strings.TrimSuffix(why, declinedAdvice)
}

// SpecsStage writes an item's specs with the spec writer agent. When the
// item's workflow asks for approval after specs, the specs wait for it (the
// approval approves them); otherwise they are approved at once.
type SpecsStage struct {
	Store  *store.Store
	Writer SpecWriter
}

func (h SpecsStage) approveNote(ctx context.Context, w store.WorkItem) (string, error) {
	_, settings, err := projectDefinition(ctx, h.Store, w.ProjectID, w.Type)
	if err != nil {
		return "", err
	}
	for _, st := range settings {
		if st.Key != StageSpecs || st.ApprovalAfter {
			continue
		}
		switch st.Source {
		case SourceCheckpoint:
			return "Approved automatically: the spec approval checkpoint is set to automatic.", nil
		case SourceProject:
			return "Approved automatically: this project's " + w.Type + " workflow asks no approval after specs.", nil
		}
		return "Approved automatically: a " + w.Type + "'s specs need no approval in its workflow.", nil
	}
	return "", nil
}

func (h SpecsStage) Start(ctx context.Context, run Run) (string, error) {
	note, err := h.approveNote(ctx, run.Item)
	if err != nil {
		return "", err
	}
	id, err := h.Writer.WorkItem(ctx, run.Item, run.Comments, note, run.ActorID)
	if err != nil {
		return "", laterIfBusy(err)
	}
	return strconv.FormatInt(id, 10), nil
}

// laterIfBusy turns refusals that pass by themselves into LaterError.
func laterIfBusy(err error) error {
	var busy store.AgentBusyError
	var stopped store.AgentStoppedError
	switch {
	case errors.Is(err, store.ErrRunActive):
		return LaterError{"The spec writer is already writing specs for this module; waiting for it."}
	case errors.As(err, &busy):
		return LaterError{busy.Error()}
	case errors.As(err, &stopped):
		return LaterError{stopped.Error()}
	case errors.Is(err, store.ErrProjectStopped):
		return LaterError{"The project is stopped: this goes on once it is started."}
	}
	return err
}

func (h SpecsStage) Poll(ctx context.Context, run Run, ref string) (Outcome, error) {
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil {
		return Outcome{}, fmt.Errorf("bad ref %q", ref)
	}
	r, err := h.Store.Run(ctx, id)
	if err != nil {
		return Outcome{}, err
	}
	agent, err := h.Store.Agent(ctx, r.AgentKey)
	if err != nil {
		return Outcome{}, err
	}
	switch r.Status {
	case "running":
		return Outcome{Status: Pending, Message: "The spec writer is writing specs."}, nil
	case "failed":
		switch r.Outcome() {
		case "interrupted":
			// The server restarted during the run: write them again.
			ref, err := h.Start(ctx, run)
			var later LaterError
			if errors.As(err, &later) {
				return Outcome{Status: Pending, Waits: store.WaitsTurn, Message: later.Reason}, nil
			}
			if err != nil {
				return Outcome{}, err
			}
			return Outcome{Status: Pending, Message: "Restarted the spec writer after a server restart.", Ref: ref}, nil
		case "stopped":
			return Outcome{Status: Failed, Message: "The spec run was stopped by " + r.StoppedBy + "."}, nil
		}
		if why, ok := strings.CutPrefix(r.Error, store.DeclinedPrefix); ok {
			cp, err := h.Store.ProjectCheckpoint(ctx, run.Item.ProjectID, "nothing_to_change")
			if err != nil {
				return Outcome{}, err
			}
			if !cp.IsAuto() {
				return Outcome{Status: Failed, ActorID: agent.ActorID, Message: declinedMessage + why + declinedAdvice}, nil
			}
			return Outcome{Status: Dropped, ActorID: agent.ActorID, Message: why}, nil
		}
		return Outcome{Status: Failed, Message: "The spec writer failed: " + r.Error}, nil
	}
	n, err := h.Store.RunSpecCount(ctx, id)
	if err != nil {
		return Outcome{}, err
	}
	if n == 0 {
		return Outcome{Status: Failed, ActorID: agent.ActorID,
			Message: "The spec writer asked questions instead of writing specs. Answer them, then retry."}, nil
	}
	return Outcome{Status: Succeeded, ActorID: agent.ActorID, Message: fmt.Sprintf("Wrote %d spec(s).", n)}, nil
}

func (h SpecsStage) Cancel(ctx context.Context, run Run, ref string) error {
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil {
		return nil
	}
	return h.Writer.Stop(ctx, id, run.ActorID)
}

// Coding is what the coding stage needs from coding jobs.
type Coding interface {
	// Submit queues a job for an approved spec; store.ErrModuleBusy if
	// the module has an active job.
	Submit(ctx context.Context, projectID, specID, actorID int64) (int64, error)
	Job(ctx context.Context, projectID, jobID int64) (store.Job, error)
	SpecJobs(ctx context.Context, projectID, specID int64) ([]store.Job, error)
	Cancel(ctx context.Context, projectID, jobID, actorID int64) error
}

// CodingStage implements an item's approved specs one at a time, in order,
// as coding jobs; it succeeds once every job is merged. Specs merged in an
// earlier run are not redone. After a return from QA it first adds a
// follow-up spec made of the return comment.
type CodingStage struct {
	Store  *store.Store
	Coding Coding
}

// merged reports whether a job's pull request was merged.
func merged(j store.Job) bool { return j.Status == store.JobDone && j.Stage == store.StageDone }

func (h CodingStage) Start(ctx context.Context, run Run) (string, error) {
	if run.Returned != nil {
		if err := h.followUp(ctx, run); err != nil {
			return "", err
		}
	}
	return "coding", nil
}

// followUp adds the spec for a QA return, once per return.
func (h CodingStage) followUp(ctx context.Context, run Run) error {
	w, ret := run.Item, run.Returned
	specs, err := h.Store.WorkItemSpecs(ctx, w.ProjectID, w.ID)
	if err != nil {
		return err
	}
	tag := store.FollowUpTag(ret.ID)
	var done []string
	for _, sp := range specs {
		if strings.Contains(sp.DecisionNote, tag) {
			return nil
		}
		if sp.Status == store.SpecApproved {
			done = append(done, "- "+sp.Title)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s returned this item from %s:\n\n> %s\n", ret.Actor, ret.FromStage,
		strings.ReplaceAll(strings.TrimSpace(ret.Comment), "\n", "\n> "))
	if len(done) > 0 {
		b.WriteString("\nThe item's earlier specs, already implemented:\n\n" + strings.Join(done, "\n") + "\n")
	}
	b.WriteString("\nFix what was found, with a test that shows it is fixed.")
	testing, err := h.Store.ProjectCheckpoint(ctx, w.ProjectID, "manual_testing")
	if err != nil {
		return err
	}
	test := ""
	if checkpoint.ManualTests(testing.Mode) {
		test = "Repeat what failed and check that it now works:\n\n> " +
			strings.ReplaceAll(strings.TrimSpace(ret.Comment), "\n", "\n> ")
	}
	_, err = h.Store.AddFollowUpSpec(ctx, w, store.Spec{Title: "Fix after " + strings.ToUpper(ret.FromStage) + ": " + w.Title,
		Summary: firstLine(ret.Comment), BodyMD: b.String(), TestMD: test,
		DecisionNote: "Written from " + ret.Actor + "'s comment " + tag + "."}, ret.ActorID)
	return err
}

// busyMessage says which job holds the spec's module, and what it waits for.
func busyMessage(err error, sp store.Spec) string {
	var busy *store.ModuleBusyError
	if !errors.As(err, &busy) {
		return fmt.Sprintf("Waiting for another job of module %s to finish before %q.", sp.ModuleKey, sp.Title)
	}
	var state string
	switch busy.Status {
	case store.JobWaiting:
		state = "waits for a person"
		if r := firstLine(busy.Reason); r != "" {
			state += ": " + strings.TrimSuffix(r, ".")
		}
	case store.JobRunning:
		state = "is running"
	default:
		state = "is queued"
	}
	return fmt.Sprintf("%q starts when job %d (%q) finishes; job %d %s.", sp.Title, busy.JobID, busy.SpecTitle, busy.JobID, state)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

func (h CodingStage) Poll(ctx context.Context, run Run, ref string) (Outcome, error) {
	w := run.Item
	specs, err := h.Store.WorkItemSpecs(ctx, w.ProjectID, w.ID)
	if err != nil {
		return Outcome{}, err
	}
	links, err := h.Store.CodingLinks(ctx, run.ID)
	if err != nil {
		return Outcome{}, err
	}
	n := 0
	for _, sp := range specs {
		if sp.Status != store.SpecApproved {
			continue
		}
		n++
		jobID, linked := links[sp.ID]
		if !linked && sp.Implemented() {
			continue // implemented by an earlier run or marked by a person
		}
		if !linked {
			jobs, err := h.Coding.SpecJobs(ctx, w.ProjectID, sp.ID)
			if err != nil {
				return Outcome{}, err
			}
			var active int64
			done := false
			for _, j := range jobs {
				done = done || merged(j)
				if j.Active() {
					active = j.ID
				}
			}
			if done {
				continue // merged in an earlier run
			}
			if active == 0 {
				if why, err := h.Store.WaitsFor(ctx, sp); err != nil {
					return Outcome{}, err
				} else if why != "" {
					return Outcome{Status: Pending, Waits: store.WaitsTurn, Message: fmt.Sprintf("%q: %s", sp.Title, why)}, nil
				}
				active, err = h.Coding.Submit(ctx, w.ProjectID, sp.ID, run.ActorID)
				var invalid store.ValidationError
				if errors.Is(err, store.ErrModuleBusy) {
					return Outcome{Status: Pending, Waits: store.WaitsTurn, Message: busyMessage(err, sp)}, nil
				}
				if errors.Is(err, store.ErrProjectStopped) { // stopped just now
					return Outcome{Status: Pending, Waits: store.WaitsTurn, Message: err.Error()}, nil
				}
				if errors.As(err, &invalid) {
					return Outcome{Status: Failed, Message: invalid.Error()}, nil
				}
				if err != nil {
					return Outcome{}, err
				}
			}
			if err := h.Store.LinkCodingJob(ctx, run.ID, sp.ID, active); err != nil {
				return Outcome{}, err
			}
			jobID = active
		}
		j, err := h.Coding.Job(ctx, w.ProjectID, jobID)
		if err != nil {
			return Outcome{}, err
		}
		switch {
		case merged(j):
			continue
		case j.Status == store.JobFailed || j.Status == store.JobCancelled:
			return Outcome{Status: Failed, Message: fmt.Sprintf("Job %d for %q %s: %s", j.ID, sp.Title, j.Status, j.Reason)}, nil
		case j.PRState == "closed":
			return Outcome{Status: Failed, Message: fmt.Sprintf("The pull request of job %d for %q was closed without merging.", j.ID, sp.Title)}, nil
		case j.Status == store.JobWaiting:
			return Outcome{Status: Pending, Waits: store.WaitsPerson, Message: fmt.Sprintf("Job %d for %q waits for a person: %s", j.ID, sp.Title, j.Reason)}, nil
		}
		return Outcome{Status: Pending, Message: fmt.Sprintf("Job %d is coding %q (%s).", j.ID, sp.Title, j.Stage)}, nil
	}
	if n == 0 {
		// The coding agent may have found that none of them changes anything.
		var why []string
		for _, sp := range specs {
			if w, ok := strings.CutPrefix(sp.DecisionNote, store.NothingPrefix); ok && sp.Status == store.SpecRejected {
				why = append(why, w)
			}
		}
		if len(why) > 0 {
			coder, err := h.Store.Agent(ctx, "coder")
			if err != nil {
				return Outcome{}, err
			}
			return Outcome{Status: Dropped, ActorID: coder.ActorID, Message: strings.Join(why, "\n\n")}, nil
		}
		return Outcome{Status: Failed, Message: "The item has no approved specs to implement."}, nil
	}
	return Outcome{Status: Succeeded, Message: fmt.Sprintf("All %d spec(s) merged.", n)}, nil
}

func (h CodingStage) Cancel(ctx context.Context, run Run, ref string) error {
	links, err := h.Store.CodingLinks(ctx, run.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, jobID := range links {
		j, err := h.Coding.Job(ctx, run.Item.ProjectID, jobID)
		if err == nil && j.Active() {
			err = h.Coding.Cancel(ctx, run.Item.ProjectID, jobID, run.ActorID)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Jobs is Coding over the job store and the orchestrator. Jobs run in the
// project's first repository.
type Jobs struct {
	Store        *store.Store
	Orchestrator interface {
		Dispatch(ctx context.Context)
		Cancel(ctx context.Context, projectID, jobID, actorID int64) (bool, error)
	}
}

func (c Jobs) Submit(ctx context.Context, projectID, specID, actorID int64) (int64, error) {
	repos, err := c.Store.Repositories(ctx, projectID)
	if err != nil {
		return 0, err
	}
	if len(repos) == 0 {
		return 0, store.ValidationError("the project has no repository; add one in the project settings")
	}
	id, err := c.Store.CreateJob(ctx, projectID, specID, repos[0].ID, actorID)
	if err == nil {
		c.Orchestrator.Dispatch(ctx)
	}
	return id, err
}

func (c Jobs) Job(ctx context.Context, projectID, jobID int64) (store.Job, error) {
	return c.Store.Job(ctx, projectID, jobID)
}

func (c Jobs) SpecJobs(ctx context.Context, projectID, specID int64) ([]store.Job, error) {
	return c.Store.SpecJobs(ctx, projectID, specID)
}

func (c Jobs) Cancel(ctx context.Context, projectID, jobID, actorID int64) error {
	_, err := c.Orchestrator.Cancel(ctx, projectID, jobID, actorID)
	return err
}
