package specwriter

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// ProviderError means the spec writer's provider can't be used.
type ProviderError struct{ Err error }

func (e ProviderError) Error() string { return "Spec writer provider: " + e.Err.Error() }
func (e ProviderError) Unwrap() error { return e.Err }

// Launcher starts spec runs in the background: for a module of the plan, or
// for a work item. It gathers the project context for the prompt.
type Launcher struct {
	Store  *store.Store
	Runs   *runctl.Controller
	Client func(provider string) (*llm.Client, error)
	// Timeout bounds one run, retries included; default 20 minutes.
	Timeout time.Duration
	// After, if set, runs after a module run stored its result (e.g. to
	// start coding approved specs).
	After func(ctx context.Context, projectID int64, moduleKey string)
}

func (l *Launcher) timeout() time.Duration {
	if l.Timeout > 0 {
		return l.Timeout
	}
	return 20 * time.Minute
}

// context gathers what every spec prompt includes.
func (l *Launcher) context(ctx context.Context, projectID int64) (Input, error) {
	st := l.Store
	var in Input
	var err error
	if c, err := st.ContextByName(ctx, "vision"); err == nil {
		if d, err := st.Document(ctx, projectID, c); err == nil {
			in.Vision = d.BodyMD
		}
	}
	if in.Modules, err = st.Modules(ctx, projectID); err != nil {
		return in, err
	}
	if in.Relations, err = st.Relations(ctx, projectID); err != nil {
		return in, err
	}
	if in.Decisions, err = st.Items(ctx, store.Decisions, projectID); err != nil {
		return in, err
	}
	if in.Milestones, err = st.Items(ctx, store.Milestones, projectID); err != nil {
		return in, err
	}
	if in.Repositories, err = st.Repositories(ctx, projectID); err != nil {
		return in, err
	}
	if in.PlanningQuestions, err = st.Questions(ctx, projectID, store.TopicPlanning); err != nil {
		return in, err
	}
	testing, err := st.ProjectCheckpoint(ctx, projectID, "manual_testing")
	in.ManualTesting = testing.Mode != checkpoint.TestNone
	return in, err
}

func (l *Launcher) agent(ctx context.Context) (store.Agent, *llm.Client, error) {
	agent, err := l.Store.Agent(ctx, AgentKey)
	if err != nil {
		return agent, nil, err
	}
	client, err := l.Client(agent.Provider)
	if err != nil {
		return agent, nil, ProviderError{err}
	}
	return agent, client, nil
}

// Module starts the spec writer on module m and returns the run id. It
// returns store.ErrRunActive if one runs already, and the refusals of
// runctl (busy, stopped).
func (l *Launcher) Module(ctx context.Context, projectID int64, m store.Module, actorID int64) (int64, error) {
	agent, client, err := l.agent(ctx)
	if err != nil {
		return 0, err
	}
	in, err := l.context(ctx, projectID)
	if err != nil {
		return 0, err
	}
	in.Module = m
	if in.ExistingSpecs, err = l.Store.ModuleSpecs(ctx, projectID, m.Key); err != nil {
		return 0, err
	}
	if in.Questions, err = l.Store.SourceQuestions(ctx, projectID, store.TopicSpecs, store.SourceModule, m.Key); err != nil {
		return 0, err
	}
	prompt := Prompt(in)
	run, err := l.Runs.Begin(context.Background(), projectID, agent, m.ID, actorID, prompt)
	if err != nil {
		return 0, err
	}
	go func() {
		defer run.End()
		ctx, cancel := context.WithTimeout(run.Context, l.timeout())
		defer cancel()
		if err := Run(ctx, l.Store, client, agent, projectID, run.ID, m, prompt, in.ManualTesting); err != nil {
			logErr(run.ID, projectID, err)
			return
		}
		if l.After != nil {
			l.After(ctx, projectID, m.Key)
		}
	}()
	return run.ID, nil
}

// WorkItem starts the spec writer on a work item and returns the run id.
// feedback are comments on rejected earlier specs; approveNote, if set,
// approves the new specs with that note.
func (l *Launcher) WorkItem(ctx context.Context, w store.WorkItem, feedback []string, approveNote string, actorID int64) (int64, error) {
	agent, client, err := l.agent(ctx)
	if err != nil {
		return 0, err
	}
	in, err := l.context(ctx, w.ProjectID)
	if err != nil {
		return 0, err
	}
	in.WorkItem, in.Feedback = &w, feedback
	for _, m := range in.Modules {
		if m.ID == w.ModuleID {
			in.Module = m
		}
	}
	if in.ExistingSpecs, err = l.Store.WorkItemSpecs(ctx, w.ProjectID, w.ID); err != nil {
		return 0, err
	}
	if in.Questions, err = l.Store.SourceQuestions(ctx, w.ProjectID, store.TopicSpecs, store.SourceWorkItem, strconv.FormatInt(w.ID, 10)); err != nil {
		return 0, err
	}
	prompt := Prompt(in)
	run, err := l.Runs.Begin(context.Background(), w.ProjectID, agent, w.ModuleID, actorID, prompt)
	if err != nil {
		return 0, err
	}
	go func() {
		defer run.End()
		ctx, cancel := context.WithTimeout(run.Context, l.timeout())
		defer cancel()
		if err := RunWorkItem(ctx, l.Store, client, agent, run.ID, w, approveNote, prompt, in.ManualTesting); err != nil {
			logErr(run.ID, w.ProjectID, err)
		}
	}()
	return run.ID, nil
}

// Stop stops a spec run.
func (l *Launcher) Stop(ctx context.Context, runID, actorID int64) error {
	_, err := l.Runs.StopRun(ctx, runID, actorID)
	return err
}

func logErr(runID, projectID int64, err error) {
	if errors.Is(err, store.ErrRunEnded) || errors.Is(err, context.Canceled) {
		log.Printf("spec run %d (project %d) was stopped", runID, projectID)
		return
	}
	log.Printf("spec run %d (project %d): %v", runID, projectID, err)
}
