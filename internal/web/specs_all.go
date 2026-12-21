package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
)

// specQueue holds the modules that Make Specs for All queued, per project,
// and feeds them to the spec writer as it has room (its max_parallel is
// usually 1). It lives in memory: a restart forgets what was still queued.
type specQueue struct {
	mu      sync.Mutex
	queued  map[int64][]int64
	by      map[int64]int64 // who queued the project's modules last: runs are theirs
	running map[int64]bool  // a goroutine drains the project's queue
	// wait is how long to wait for room before trying again.
	wait time.Duration
}

func newSpecQueue() *specQueue {
	return &specQueue{queued: map[int64][]int64{}, by: map[int64]int64{}, running: map[int64]bool{}, wait: 5 * time.Second}
}

// Queued returns the project's queued module ids.
func (q *specQueue) Queued(projectID int64) []int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.queued[projectID])
}

// needsSpecs tells whether Make Specs for All includes m: not complete, no
// spec of its own but rejected ones, and no spec writer working on it.
func needsSpecs(m moduleView) bool {
	if m.Status == "complete" || m.Specifying || m.Queued {
		return false
	}
	for _, sp := range m.Specs {
		if sp.Status != "rejected" {
			return false
		}
	}
	return true
}

// makeAllSpecs queues the spec writer for every module that needs specs.
func (s *Server) makeAllSpecs(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	agent, err := s.store.Agent(ctx, specwriter.AgentKey)
	if err != nil {
		s.fail(w, err)
		return
	}
	switch {
	case s.specs.Runner == nil:
		s.renderPlanning(w, r, p, "Spec writer: this server can't run workspace agents")
		return
	case p.Stopped():
		s.renderPlanning(w, r, p, store.ErrProjectStopped.Error())
		return
	case agent.Stopped:
		s.renderPlanning(w, r, p, "The "+agent.Name+" agent is stopped. Start it on the overview to make specs.")
		return
	}
	views, err := s.moduleViews(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Modules others build on go first, so the spec writer sees their specs
	// when it writes the others'.
	rels, err := s.store.Relations(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var keys []string
	byKey := map[string]int64{}
	for _, m := range views {
		if needsSpecs(m) {
			keys = append(keys, m.Key)
			byKey[m.Key] = m.ID
		}
	}
	var ids []int64
	for _, k := range store.OrderByPrerequisites(keys, rels) {
		ids = append(ids, byKey[k])
	}
	s.queueSpecs(p.ID, ids, s.who(ctx).ID)
	http.Redirect(w, r, planningURL(p.ID), http.StatusSeeOther)
}

// queueSpecs adds modules to the project's queue and makes sure it drains.
func (s *Server) queueSpecs(projectID int64, ids []int64, actorID int64) {
	q := s.specQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	q.by[projectID] = actorID
	for _, id := range ids {
		if !slices.Contains(q.queued[projectID], id) {
			q.queued[projectID] = append(q.queued[projectID], id)
		}
	}
	if len(q.queued[projectID]) > 0 && !q.running[projectID] {
		q.running[projectID] = true
		go s.drainSpecs(projectID)
	}
	s.store.Touch() // pages show the queue
}

// drainSpecs starts the queued modules' spec runs in order, waiting while
// the spec writer is busy. A stopped agent or a server that can't run it
// empties the queue.
func (s *Server) drainSpecs(projectID int64) {
	q := s.specQueue
	for {
		q.mu.Lock()
		ids := q.queued[projectID]
		if len(ids) == 0 {
			delete(q.queued, projectID)
			delete(q.by, projectID)
			delete(q.running, projectID)
			q.mu.Unlock()
			return
		}
		id, by := ids[0], q.by[projectID]
		q.mu.Unlock()
		retry, drop := s.startQueuedSpecs(projectID, id, by)
		if retry {
			time.Sleep(q.wait)
			continue
		}
		q.mu.Lock()
		if drop {
			q.queued[projectID] = nil
		} else {
			q.queued[projectID] = slices.DeleteFunc(q.queued[projectID], func(x int64) bool { return x == id })
		}
		q.mu.Unlock()
		s.store.Touch()
	}
}

// startQueuedSpecs starts the spec writer on one queued module. retry: the
// agent has no room yet; drop: give up on the whole queue.
func (s *Server) startQueuedSpecs(projectID, moduleID, actorID int64) (retry, drop bool) {
	ctx := context.Background()
	mods, err := s.store.Modules(ctx, projectID)
	if err != nil {
		log.Printf("make specs for all (project %d): %v", projectID, err)
		return false, true
	}
	i := slices.IndexFunc(mods, func(m store.Module) bool { return m.ID == moduleID })
	if i < 0 || mods[i].Status == "complete" {
		return false, false // re-planned away, or completed meanwhile
	}
	_, err = s.specs.Module(ctx, projectID, mods[i], actorID)
	var busy store.AgentBusyError
	var perr specwriter.ProviderError
	var stopped store.AgentStoppedError
	switch {
	case err == nil, errors.Is(err, store.ErrRunActive):
		return false, false
	case errors.As(err, &busy), errors.Is(err, store.ErrProjectStopped): // goes on once started
		return true, false
	case errors.As(err, &stopped), errors.As(err, &perr):
		log.Printf("make specs for all (project %d): %v; the rest of the queue is dropped", projectID, err)
		return false, true
	}
	log.Printf("make specs for all (project %d, module %s): %v", projectID, mods[i].Key, err)
	return false, false
}
