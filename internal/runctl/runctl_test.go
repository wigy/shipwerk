package runctl

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func setup(t *testing.T) (*store.Store, *Controller, store.Agent, store.Actor) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	agent, _ := st.Agent(ctx, "vision_to_plan")
	if err := st.UpdateAgent(ctx, agent.Key, agent.Provider, agent.Model, agent.SystemPrompt, 16, 1); err != nil {
		t.Fatal(err)
	}
	agent, _ = st.Agent(ctx, "vision_to_plan")
	wigy, _ := st.ActorByName(ctx, "wigy")
	return st, New(st), agent, wigy
}

func TestStopAndStart(t *testing.T) {
	ctx := context.Background()
	st, c, agent, wigy := setup(t)

	run, err := c.Begin(ctx, 1, agent, 0, wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	n, changed, err := c.StopAgent(ctx, agent, wigy.ID)
	if err != nil || n != 1 || !changed {
		t.Fatalf("stop agent: %d %v %v", n, changed, err)
	}
	if run.Context.Err() == nil {
		t.Error("run context not cancelled")
	}
	r, _ := st.Run(ctx, run.ID)
	if r.Outcome() != "stopped" || r.StoppedBy != "wigy" {
		t.Errorf("run after stop: %+v", r)
	}
	// Results arriving after the stop are discarded.
	if err := st.ApplyPlan(ctx, 1, run.ID, agent.ActorID, store.Plan{Modules: []store.Module{{Key: "x", Title: "X"}}}, "", 0, 0); !errors.Is(err, store.ErrRunEnded) {
		t.Fatalf("late results: %v", err)
	}
	if mods, _ := st.Modules(ctx, 1); len(mods) != 0 {
		t.Fatal("late results were saved")
	}
	run.End()

	// A stopped agent starts nothing; stopping again is a no-op.
	if _, err := c.Begin(ctx, 1, agent, 0, wigy.ID, "p"); !errors.As(err, new(store.AgentStoppedError)) {
		t.Fatalf("begin on stopped agent: %v", err)
	}
	if _, changed, _ := c.StopAgent(ctx, agent, wigy.ID); changed {
		t.Error("second stop changed something")
	}
	g, _ := st.Agent(ctx, agent.Key)
	if !g.Stopped || g.StoppedBy != "wigy" || g.StoppedAt == "" {
		t.Errorf("agent: %+v", g)
	}

	started := make(chan bool, 1)
	c.OnAgentStarted(func() { started <- true })
	if changed, err := c.StartAgent(ctx, agent, wigy.ID); err != nil || !changed {
		t.Fatalf("start: %v %v", changed, err)
	}
	<-started
	if changed, _ := c.StartAgent(ctx, agent, wigy.ID); changed {
		t.Error("second start changed something")
	}
	run, err = c.Begin(ctx, 1, agent, 0, wigy.ID, "p")
	if err != nil {
		t.Fatalf("begin after start: %v", err)
	}
	if err := st.ApplyPlan(ctx, 1, run.ID, agent.ActorID, store.Plan{}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	run.End()
	// Stopping a finished run changes nothing.
	if ok, err := c.StopRun(ctx, run.ID, wigy.ID); ok || err != nil {
		t.Errorf("stop finished run: %v %v", ok, err)
	}
	events, _ := st.AgentEvents(ctx, agent.ID, 10)
	if len(events) != 2 || events[0].Action != "start" || events[1].Action != "stop" || events[0].Actor != "wigy" {
		t.Errorf("events: %+v", events)
	}
	if c.Active() != 0 {
		t.Errorf("%d runs still tracked", c.Active())
	}
}

func TestStopRunLeavesAgentStarted(t *testing.T) {
	ctx := context.Background()
	st, c, agent, wigy := setup(t)
	writer, _ := st.Agent(ctx, "module_to_specs")
	a, _ := c.Begin(ctx, 1, agent, 0, wigy.ID, "a")
	b, err := c.Begin(ctx, 1, writer, 0, wigy.ID, "b")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.StopRun(ctx, a.ID, wigy.ID); !ok || err != nil {
		t.Fatalf("stop run: %v %v", ok, err)
	}
	if a.Context.Err() == nil || b.Context.Err() != nil {
		t.Fatal("wrong run cancelled")
	}
	if r, _ := st.Run(ctx, b.ID); r.Status != "running" {
		t.Fatal("other run stopped")
	}
	if g, _ := st.Agent(ctx, agent.Key); g.Stopped {
		t.Fatal("agent stopped")
	}
	if _, err := c.StopRun(ctx, 999, wigy.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
}

// Run with -race: no run may slip in while its agent is being stopped.
func TestBeginRacesStopAgent(t *testing.T) {
	ctx := context.Background()
	st, c, agent, wigy := setup(t)
	writer, _ := st.Agent(ctx, "module_to_specs")
	var wg sync.WaitGroup
	var mu sync.Mutex
	var begun []Run
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := agent
			if i%2 == 1 {
				a = writer
			}
			r, err := c.Begin(ctx, 1, a, 0, wigy.ID, "p")
			if err == nil {
				mu.Lock()
				begun = append(begun, r)
				mu.Unlock()
			}
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		c.StopAgent(ctx, agent, wigy.ID)
	}()
	go func() {
		defer wg.Done()
		c.StopAgent(ctx, writer, wigy.ID)
	}()
	wg.Wait()
	for _, g := range []store.Agent{agent, writer} {
		if ids, _ := st.RunningRunIDs(ctx, g.ID); len(ids) != 0 {
			t.Fatalf("%d runs running on stopped %s", len(ids), g.Key)
		}
	}
	for _, r := range begun {
		if r.Context.Err() == nil {
			t.Errorf("run %d not cancelled", r.ID)
		}
		r.End()
	}
}
