// Package runctl is the run controller: every agent run starts through it,
// so people can stop a single run or a whole agent. It lives in the single
// Shipwerk process and keeps the cancel function of each run it started.
//
// Stopping and starting are serialized with run registration, so no run can
// start while its agent is being stopped. The store makes results
// conditional: a run's results are saved only in a transaction that also
// finds the run still running (store.ErrRunEnded otherwise), so a stop that
// wins the race discards them.
package runctl

import (
	"context"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/instrument"
	"github.com/wigy/shipwerk/internal/store"
)

// Controller starts, tracks and stops agent runs.
type Controller struct {
	st *store.Store

	mu      sync.Mutex
	running map[int64]entry // by run id
	started []func()        // called after an agent is started
}

type entry struct {
	agentID int64
	cancel  context.CancelFunc
}

func New(st *store.Store) *Controller {
	return &Controller{st: st, running: map[int64]entry{}}
}

// OnAgentStarted registers f to run (in its own goroutine) after an agent is
// started again, e.g. to dispatch work that waited for it.
func (c *Controller) OnAgentStarted(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.started = append(c.started, f)
}

// Run is a started run. Its Context ends when the run is stopped (or its
// parent ends); call End when the run's work is over.
type Run struct {
	ID      int64
	Context context.Context
	end     func()
}

// End releases the run's resources. It doesn't change the stored run.
func (r Run) End() { r.end() }

// Begin records a new run (see store.StartRun; it fails with
// store.AgentStoppedError for a stopped agent) and returns it with a context
// derived from parent that Stop* cancel.
func (c *Controller) Begin(parent context.Context, projectID int64, agent store.Agent, moduleID, startedBy int64, request string) (Run, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, err := c.st.StartRun(context.WithoutCancel(parent), projectID, agent, moduleID, startedBy, request)
	if err != nil {
		return Run{}, err
	}
	ctx, cancel := context.WithCancel(parent)
	c.running[id] = entry{agentID: agent.ID, cancel: cancel}
	started := time.Now()
	end := func() {
		c.mu.Lock()
		delete(c.running, id)
		c.mu.Unlock()
		cancel()
		c.reportEnd(context.WithoutCancel(parent), id, started)
	}
	return Run{ID: id, Context: ctx, end: end}, nil
}

// StopRun ends a running run as stopped by actorID and cancels its work.
// It reports whether the run was running; a finished run is left alone.
func (c *Controller) StopRun(ctx context.Context, runID, actorID int64) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ok, err := c.st.StopRun(ctx, runID, actorID)
	if e, found := c.running[runID]; found && ok {
		e.cancel()
	}
	return ok, err
}

// StopAgent stops an agent for all projects: it is stored as stopped first,
// then its running runs are stopped. It returns how many runs it stopped and
// whether the agent was started before.
func (c *Controller) StopAgent(ctx context.Context, agent store.Agent, actorID int64) (runs int, changed bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if changed, err = c.st.SetAgentStopped(ctx, agent.ID, true, actorID); err != nil {
		return 0, false, err
	}
	ids, err := c.st.RunningRunIDs(ctx, agent.ID)
	if err != nil {
		return 0, changed, err
	}
	for _, id := range ids {
		ok, err := c.st.StopRun(ctx, id, actorID)
		if err != nil {
			return runs, changed, err
		}
		if ok {
			runs++
		}
		if e, found := c.running[id]; found {
			e.cancel()
		}
	}
	return runs, changed, nil
}

// StartAgent lets a stopped agent run again. It reports whether the agent
// was stopped before.
func (c *Controller) StartAgent(ctx context.Context, agent store.Agent, actorID int64) (bool, error) {
	c.mu.Lock()
	changed, err := c.st.SetAgentStopped(ctx, agent.ID, false, actorID)
	hooks := c.started
	c.mu.Unlock()
	if changed {
		for _, f := range hooks {
			go f()
		}
	}
	return changed, err
}

// Active reports how many runs this process is tracking (for tests).
func (c *Controller) Active() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.running)
}

// reportEnd reports how a run ended as a business event, when telemetry
// is on.
func (c *Controller) reportEnd(ctx context.Context, id int64, started time.Time) {
	if !instrument.Enabled() {
		return
	}
	run, err := c.st.Run(ctx, id)
	if err != nil {
		return
	}
	attrs := []instrument.KV{{Key: "shipwerk.project_id", Value: run.ProjectID}, {Key: "run.id", Value: id},
		{Key: "agent", Value: run.AgentKey}, {Key: "outcome", Value: run.Outcome()}, {Key: "provider", Value: run.Provider},
		{Key: "model", Value: run.Model}, {Key: "input_tokens", Value: run.InputTokens}, {Key: "output_tokens", Value: run.OutputTokens},
		{Key: "duration_ms", Value: time.Since(started).Milliseconds()}}
	if run.Outcome() == "failed" {
		instrument.FailEvent(ctx, "agent_run.finished", attrs...)
	} else {
		instrument.Event(ctx, "agent_run.finished", attrs...)
	}
}
