package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/store"
)

// boardMerged is how many merged jobs the board shows at most.
const boardMerged = 8

// boardHues is how many module colours app.css has (.hue-0 …).
const boardHues = 8

// boardCard is one spec on the board, or the job carrying it.
type boardCard struct {
	Module string
	Hue    int
	Title  string
	URL    string
	Job    store.Job // ID 0: a spec without a job
	Status string    // what happens to it now
	Needs  string    // why it needs a person; empty when it doesn't
	Asks   bool      // Needs is a planned step, not a problem
	Sides  bool      // Needs has a line for each side of a disagreement
	Moving bool      // something is being done for it (Job.Working)
	// What a person can do from the card.
	Actions []boardAction
	Links   []boardLink
}

type boardAction struct{ Key, Label, Confirm string }
type boardLink struct {
	URL, Label string
	Out        bool // opens in a new window
}

type boardStack struct {
	Module string
	Cards  []boardCard
}

// boardLane is a stage of the board. Ready groups its cards by module.
type boardLane struct {
	Key, Title, Note string
	Cards            []boardCard
	Stacks           []boardStack
	Count            int
}

// boardLanes are the lanes jobs move through, in order, with the job stages
// each holds.
var boardLanes = []struct {
	key, title string
	stages     []string
}{
	{"coding", "Coding", []string{store.StageImplement, store.StageTest}},
	{"review", "Review", []string{store.StageReview, store.StagePublish}},
	{"ci", "CI", []string{store.StageCI}},
	{"qa", "QA", []string{store.StageQA}},
	{"merge", "Merge", []string{store.StageMerge}},
}

// board is a project's front page: every spec from approval to merge, in
// the lane of the stage it is in.
func (s *Server) board(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	lanes, needy, err := s.boardLanes(ctx, p)
	if err != nil {
		s.fail(w, err)
		return
	}
	agent, err := s.store.Agent(ctx, planner.AgentKey)
	if err != nil {
		s.fail(w, err)
		return
	}
	runs, err := s.store.ActiveRuns(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	complete := 0
	for _, m := range mods {
		if m.Status == "complete" {
			complete++
		}
	}
	var moving []boardCard
	for _, l := range lanes {
		for _, c := range l.Cards {
			if c.Job.Active() && c.Needs == "" {
				moving = append(moving, c)
			}
		}
	}
	plan, err := s.planButton(ctx, p, agent, len(mods) > 0, runs)
	if err != nil {
		s.fail(w, err)
		return
	}
	works, err := s.store.AgentWorks(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "board", map[string]any{"Project": p, "Working": works[p.ID], "Agent": agent, "Plan": plan, "Lanes": lanes, "Needy": needy, "Moving": moving,
		"Modules": mods, "Complete": complete, "Summary": store.ProjectOverview{RunningRuns: len(runs)}})
}

// boardLanes sorts the project's specs and jobs into lanes; needy are the
// cards of jobs that need a person.
func (s *Server) boardLanes(ctx context.Context, p store.Project) (lanes []boardLane, needy []boardCard, err error) {
	specs, err := s.store.Specs(ctx, p.ID)
	if err != nil {
		return nil, nil, err
	}
	jobs, err := s.store.Jobs(ctx, p.ID) // newest first
	if err != nil {
		return nil, nil, err
	}
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		return nil, nil, err
	}
	tc, err := s.testingContext(ctx, p.ID)
	if err != nil {
		return nil, nil, err
	}
	order := map[string]int{}
	for i, m := range mods {
		order[m.Key] = i
	}
	titles := map[int64]store.Spec{}
	for _, sp := range specs {
		titles[sp.ID] = sp
	}
	newCard := func(key string, sp store.Spec) boardCard {
		c := boardCard{Module: sp.ModuleTitle, Title: sp.Title, URL: fmt.Sprintf("/projects/%d/specs/%d", p.ID, sp.ID)}
		if c.Module == "" {
			c.Module = key
		}
		if i, ok := order[key]; ok {
			c.Hue = i % boardHues
		}
		return c
	}

	byLane := map[string][]boardCard{}
	latest := map[int64]store.Job{} // by spec
	for _, j := range jobs {
		if _, seen := latest[j.SpecID]; seen {
			continue
		}
		latest[j.SpecID] = j
		sp := titles[j.SpecID]
		failed := j.Status == store.JobFailed && sp.Status == store.SpecApproved && !sp.Implemented()
		if !j.Active() && !failed {
			continue
		}
		c := newCard(j.ModuleKey, sp)
		c.Title, c.URL, c.Job = j.SpecTitle, jobURL(p.ID, j.ID), j
		s.boardJob(ctx, &c, tc)
		if c.Needs != "" {
			needy = append(needy, c)
		}
		for _, l := range boardLanes {
			if slices.Contains(l.stages, j.Stage) {
				byLane[l.key] = append(byLane[l.key], c)
			}
		}
	}

	approve := boardLane{Key: "approve", Title: "To approve"}
	ready := boardLane{Key: "ready", Title: "Ready"}
	var waiting []boardCard
	keys := map[int]string{}
	for _, sp := range specs {
		c := newCard(sp.ModuleKey, sp)
		switch {
		case sp.Status == store.SpecWaiting:
			c.Needs, c.Asks = "Waits for your approval.", true
			c.Links = []boardLink{{URL: c.URL, Label: "Read and decide"}}
			approve.Cards = append(approve.Cards, c)
		case sp.Status == store.SpecApproved && !sp.Implemented():
			j, has := latest[sp.ID]
			if has && j.Status != store.JobCancelled {
				continue // in a job's lane
			}
			if has {
				c.Status = fmt.Sprintf("Job %d was cancelled", j.ID)
			}
			keys[len(waiting)] = sp.ModuleKey
			waiting = append(waiting, c)
		}
	}
	// Stacks follow the plan's order of modules; what isn't in the plan
	// comes last.
	stackOf := map[string]int{}
	var stackKeys []string
	for i, c := range waiting {
		k := keys[i]
		at, ok := stackOf[k]
		if !ok {
			at = len(ready.Stacks)
			stackOf[k] = at
			stackKeys = append(stackKeys, k)
			ready.Stacks = append(ready.Stacks, boardStack{Module: c.Module})
		}
		ready.Stacks[at].Cards = append(ready.Stacks[at].Cards, c)
	}
	rank := func(k string) int {
		if i, ok := order[k]; ok {
			return i
		}
		return len(mods)
	}
	slices.SortStableFunc(stackKeys, func(a, b string) int { return rank(a) - rank(b) })
	sorted := make([]boardStack, 0, len(stackKeys))
	for _, k := range stackKeys {
		sorted = append(sorted, ready.Stacks[stackOf[k]])
	}
	ready.Stacks, ready.Count = sorted, len(waiting)
	if ready.Count > 0 {
		if ready.Note, err = s.boardStarts(ctx, p); err != nil {
			return nil, nil, err
		}
	}

	merged := boardLane{Key: "merged", Title: "Merged", Note: "Nothing released yet"}
	since := ""
	rel, err := s.store.LatestRelease(ctx, p.ID)
	if err == nil {
		since, merged.Note = rel.CreatedAt, "Since release "+rel.Version
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, nil, err
	}
	for _, j := range jobs {
		if j.Status != store.JobDone || j.FinishedAt <= since {
			continue
		}
		merged.Count++
		if len(merged.Cards) == boardMerged {
			continue
		}
		c := newCard(j.ModuleKey, titles[j.SpecID])
		c.Title, c.URL, c.Job = j.SpecTitle, jobURL(p.ID, j.ID), j
		merged.Cards = append(merged.Cards, c)
	}

	approve.Count = len(approve.Cards)
	lanes = append(lanes, approve, ready)
	for _, l := range boardLanes {
		lanes = append(lanes, boardLane{Key: l.key, Title: l.title, Cards: byLane[l.key], Count: len(byLane[l.key])})
	}
	return append(lanes, merged), needy, nil
}

// boardStarts says when the specs in Ready start.
func (s *Server) boardStarts(ctx context.Context, p store.Project) (string, error) {
	if p.Stopped() {
		return "None starts while the project is stopped", nil
	}
	cp, err := s.store.ProjectCheckpoint(ctx, p.ID, "start_coding")
	if err != nil {
		return "", err
	}
	if !cp.IsAuto() {
		return "Open one to start coding it", nil
	}
	n, err := s.store.MaxJobs(ctx, p.ID)
	switch {
	case err != nil:
		return "", err
	case n == 0:
		return "They start on their own", nil
	case n == 1:
		return "They start on their own, one at a time", nil
	}
	return fmt.Sprintf("They start on their own, %d at a time", n), nil
}

// boardDoing is what a running step does, by stage.
var boardDoing = map[string]string{
	store.StageImplement: "The coding agent is working",
	store.StageTest:      "Running the automated tests",
	store.StageReview:    "Being reviewed",
	store.StagePublish:   "Pushing to the pull request",
	store.StageCI:        "Checking CI",
	store.StageQA:        "Being tested",
	store.StageMerge:     "Merging",
}

// jobTip is the tooltip of a job's boat: which job it is and what happens
// to it now, line by line.
func jobTip(j store.Job) []string {
	now, _, _ := strings.Cut(strings.TrimSpace(j.Reason), "\n")
	switch {
	case j.Status == store.JobRunning:
		now = boardDoing[j.Stage]
	case j.Status == store.JobWaiting:
		if now == "" {
			now = "Waits for a person."
		}
		now = "Needs you: " + now
	case now == "":
		now = "Waiting for its turn"
	}
	return []string{fmt.Sprintf("Job %d", j.ID), j.SpecTitle, now}
}

// boardJob fills in what a job's card says and offers. Actions that need a
// comment, or reading something first, lead to the job's own page.
func (s *Server) boardJob(ctx context.Context, c *boardCard, tc testingContext) {
	j := c.Job
	reason, _, _ := strings.Cut(strings.TrimSpace(j.Reason), "\n")
	switch j.Status {
	case store.JobRunning:
		c.Status, c.Moving = boardDoing[j.Stage], true
		return
	case store.JobQueued:
		c.Status, c.Moving = reason, j.Working()
		if c.Status == "" {
			c.Status = "Waiting for its turn"
		}
		return
	case store.JobFailed:
		if reason == "" {
			reason, _, _ = strings.Cut(strings.TrimSpace(j.Error), "\n")
		}
		c.Needs = "Failed: " + reason
	default:
		c.Needs, c.Asks = reason, j.Asks
		if j.DisputedBy != "" && strings.Contains(j.Reason, "\n") {
			c.Needs, c.Sides = strings.TrimSpace(j.Reason), true
		}
		if reason == "" {
			c.Needs = "Waits for a person."
		}
	}
	if s.opts.Orchestrator == nil {
		return
	}
	can := orchestrator.Actions(j, false)
	offer := func(key, label, confirm string) {
		if slices.Contains(can, key) {
			c.Actions = append(c.Actions, boardAction{key, label, confirm})
		}
	}
	switch {
	case j.Stage == store.StageQA && j.Status == store.JobWaiting:
		if s.testingView(ctx, tc, j).OnServer {
			if tc.URL != "" {
				c.Links = append(c.Links, boardLink{URL: tc.URL, Label: "Open app", Out: true})
			}
			offer(orchestrator.ActAcceptTest, "Accept", "")
		}
		c.Links = append(c.Links, boardLink{URL: fmt.Sprintf("/projects/%d/testing/%d", j.ProjectID, j.ID), Label: "Testing steps"})
	case j.Stage == store.StageReview && j.Status == store.JobWaiting:
		c.Links = append(c.Links, boardLink{URL: c.URL, Label: "Read the change"})
		offer(orchestrator.ActAcceptReview, "Accept", "Accept the change of job "+fmt.Sprint(j.ID)+" and continue?")
	default:
		offer(orchestrator.ActConfirmPublish, "Open pull request", "")
		offer(orchestrator.ActConfirmMerge, "Merge", "")
		if len(c.Actions) == 0 {
			offer(orchestrator.ActRetry, "Retry", "")
		}
		c.Links = append(c.Links, boardLink{URL: c.URL, Label: "Details"})
	}
}
