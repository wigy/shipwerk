package store

import (
	"context"
	"database/sql"
)

// ProjectOverview is what the overview page shows about one project.
type ProjectOverview struct {
	Project
	HasVision     bool
	Milestones    map[string]int // count by status
	Modules       map[string]int // count by status
	OpenQuestions int
	RunningRuns   int
	WaitingSpecs  int
	ActiveJobs    int
	Work          map[string]int // work items by state
}

// OpenWork counts work items that are neither done nor cancelled.
func (p ProjectOverview) OpenWork() int {
	n := 0
	for state, c := range p.Work {
		if state != WorkDone && state != WorkCancelled {
			n += c
		}
	}
	return n
}

// AgentOverview is an agent with its running runs (all projects).
type AgentOverview struct {
	Agent
	Running []Run
}

// Overview is a read-only picture of everything in Shipwerk.
type Overview struct {
	Projects []ProjectOverview
	Agents   []AgentOverview
	Recent   []Run // latest runs of all projects, newest first
}

// OverviewRecentRuns is how many recent runs the overview lists.
const OverviewRecentRuns = 20

// Overview gathers the overview with a fixed number of queries, however
// many projects there are.
func (s *Store) Overview(ctx context.Context) (Overview, error) {
	var o Overview
	ps, err := s.Projects(ctx)
	if err != nil {
		return o, err
	}
	byID := map[int64]*ProjectOverview{}
	o.Projects = make([]ProjectOverview, len(ps))
	for i, p := range ps {
		o.Projects[i] = ProjectOverview{Project: p, Milestones: map[string]int{}, Modules: map[string]int{}, Work: map[string]int{}}
		byID[p.ID] = &o.Projects[i]
	}
	// count runs a "project_id, key, n" query into the projects.
	count := func(q string, add func(p *ProjectOverview, key string, n int)) error {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var key sql.NullString
			var n int
			if err := rows.Scan(&id, &key, &n); err != nil {
				return err
			}
			if p := byID[id]; p != nil {
				add(p, key.String, n)
			}
		}
		return rows.Err()
	}
	queries := []struct {
		q   string
		add func(p *ProjectOverview, key string, n int)
	}{
		{`SELECT d.project_id, NULL, COUNT(*) FROM documents d JOIN document_contexts c ON c.id = d.context_id
		  WHERE c.name = 'vision' AND TRIM(d.body_md) != '' GROUP BY d.project_id`,
			func(p *ProjectOverview, _ string, n int) { p.HasVision = n > 0 }},
		{`SELECT project_id, status, COUNT(*) FROM milestones GROUP BY project_id, status`,
			func(p *ProjectOverview, k string, n int) { p.Milestones[k] = n }},
		{`SELECT project_id, status, COUNT(*) FROM modules GROUP BY project_id, status`,
			func(p *ProjectOverview, k string, n int) { p.Modules[k] = n }},
		{`SELECT project_id, NULL, COUNT(*) FROM questions q WHERE ` + openQuestion + ` GROUP BY project_id`,
			func(p *ProjectOverview, _ string, n int) { p.OpenQuestions = n }},
		{`SELECT project_id, NULL, COUNT(*) FROM agent_runs WHERE status = 'running' GROUP BY project_id`,
			func(p *ProjectOverview, _ string, n int) { p.RunningRuns = n }},
		{`SELECT project_id, NULL, COUNT(*) FROM specs WHERE status = 'waiting_approval' GROUP BY project_id`,
			func(p *ProjectOverview, _ string, n int) { p.WaitingSpecs = n }},
		{`SELECT project_id, NULL, COUNT(*) FROM jobs WHERE status IN ('queued', 'running', 'waiting') GROUP BY project_id`,
			func(p *ProjectOverview, _ string, n int) { p.ActiveJobs = n }},
		{`SELECT project_id, state, COUNT(*) FROM work_items GROUP BY project_id, state`,
			func(p *ProjectOverview, k string, n int) { p.Work[k] = n }},
	}
	for _, q := range queries {
		if err := count(q.q, q.add); err != nil {
			return o, err
		}
	}

	agents, err := s.Agents(ctx)
	if err != nil {
		return o, err
	}
	running, err := s.queryRuns(ctx, `WHERE r.status = 'running' ORDER BY r.id`)
	if err != nil {
		return o, err
	}
	for _, g := range agents {
		a := AgentOverview{Agent: g}
		for _, r := range running {
			if r.AgentKey == g.Key {
				a.Running = append(a.Running, r)
			}
		}
		o.Agents = append(o.Agents, a)
	}
	o.Recent, err = s.queryRuns(ctx, `ORDER BY r.id DESC LIMIT ?`, OverviewRecentRuns)
	return o, err
}

// ProjectCounts is what a project's navigation shows next to its sections.
type ProjectCounts struct {
	WaitingSpecs  int // specs waiting for approval
	ActiveJobs    int // queued, running or waiting jobs
	OpenWork      int // work items neither done nor cancelled
	WorkAttention int // work items waiting for approval or failed, and the app's requests nobody started
	WorkApprovals int // work items waiting for approval
	OpenQuestions int // open questions of any topic, but finished work items'
	PlanQuestions int // unanswered planning questions
	ToRelease     int // work items waiting in the release stage, and specs merged without one
	Testing       int // active jobs in the qa stage
	ToTest        int // of those, the ones waiting for a person
	CronFailed    int // enabled cron jobs whose latest run failed
}

// ProjectCounts counts one project's open items in a single query.
func (s *Store) ProjectCounts(ctx context.Context, projectID int64) (ProjectCounts, error) {
	var c ProjectCounts
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM specs WHERE project_id = ?1 AND status = 'waiting_approval'),
		(SELECT COUNT(*) FROM jobs WHERE project_id = ?1 AND status IN ('queued', 'running', 'waiting')),
		(SELECT COUNT(*) FROM work_items WHERE project_id = ?1 AND state NOT IN ('done', 'cancelled')),
		(SELECT COUNT(*) FROM work_items WHERE project_id = ?1 AND (state IN ('waiting_approval', 'failed') OR
			state = 'new' AND id IN (SELECT work_item_id FROM app_requests))),
		(SELECT COUNT(*) FROM work_items WHERE project_id = ?1 AND state = 'waiting_approval'),
		(SELECT COUNT(*) FROM questions q WHERE q.project_id = ?1 AND `+openQuestion+`),
		(SELECT COUNT(*) FROM questions WHERE project_id = ?1 AND TRIM(answer) = '' AND topic = ?2),
		(SELECT COUNT(*) FROM work_items WHERE project_id = ?1 AND stage = 'release' AND state = 'running') +
			(SELECT COUNT(*) FROM jobs j JOIN specs s ON s.id = j.spec_id WHERE j.project_id = ?1 AND `+unreleasedJobs+`
				AND j.repository_id = COALESCE((SELECT repository_id FROM deploy_targets WHERE project_id = ?1 AND env = 'production'),
					(SELECT id FROM repositories WHERE project_id = ?1 ORDER BY position, id LIMIT 1))),
		(SELECT COUNT(*) FROM jobs WHERE project_id = ?1 AND stage = 'qa' AND status IN ('queued', 'running', 'waiting')),
		(SELECT COUNT(*) FROM jobs WHERE project_id = ?1 AND stage = 'qa' AND status = 'waiting'),
		(SELECT COUNT(*) FROM cron_jobs c WHERE c.project_id = ?1 AND c.enabled AND
			(SELECT status FROM cron_runs WHERE job_id = c.id AND status != 'running' ORDER BY id DESC LIMIT 1) = 'failed')`, projectID, TopicPlanning).
		Scan(&c.WaitingSpecs, &c.ActiveJobs, &c.OpenWork, &c.WorkAttention, &c.WorkApprovals, &c.OpenQuestions, &c.PlanQuestions, &c.ToRelease,
			&c.Testing, &c.ToTest, &c.CronFailed)
	return c, err
}
