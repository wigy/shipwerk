package store

import (
	"context"
	"fmt"
	"time"
)

// AgentWork is a running agent run that no job shows: planning, spec
// writing, an import, a work item's testing or a cron job's task.
type AgentWork struct {
	ProjectID   int64
	AgentKey    string
	AgentName   string
	ModuleKey   string // empty when the run isn't about one module
	ModuleTitle string
	Model       string
	StartedBy   string
	StartedAt   string
}

// Doing says what the agent does.
func (a AgentWork) Doing() string {
	switch a.AgentKey {
	case "vision_to_plan":
		return "Planning"
	case "module_to_specs":
		if a.ModuleTitle != "" {
			return "Writing specs for " + a.ModuleTitle
		}
		return "Writing specs"
	case "code_to_project":
		return "Reading the code"
	case "tester":
		return "Testing"
	case ServiceAgent:
		return "Working on a cron job"
	}
	return a.AgentName + " is working"
}

// Tip is the tooltip that explains the work, line by line.
func (a AgentWork) Tip() []string {
	at := a.StartedAt
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		at = t.UTC().Format("15:04") + " UTC"
	}
	return []string{a.Doing(), "Agent: " + a.AgentName, "Model: " + a.Model, "Started: " + at, "By: " + a.StartedBy}
}

// URL is the page that tells more about the work.
func (a AgentWork) URL() string {
	base := fmt.Sprintf("/projects/%d", a.ProjectID)
	switch {
	case a.AgentKey == "module_to_specs" && a.ModuleKey != "":
		return base + "/specs/modules/" + a.ModuleKey
	case a.AgentKey == "vision_to_plan":
		return base + "/planning"
	case a.AgentKey == "code_to_project":
		return base + "/setup/analysis"
	}
	return "/overview"
}

// AgentWorks returns what agents do now outside jobs, by project. The coding
// and review agents only work for jobs, the QA agent also for work items.
func (s *Store) AgentWorks(ctx context.Context) (map[int64][]AgentWork, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.project_id, g.key, g.name, COALESCE(m.key, ''), COALESCE(m.title, ''),
		       r.model, w.name, r.started_at
		FROM agent_runs r
		JOIN agents g ON g.id = r.agent_id
		JOIN actors w ON w.id = r.started_by
		LEFT JOIN modules m ON m.id = r.module_id
		WHERE r.status = 'running' AND g.key NOT IN ('coder', 'reviewer')
		  AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.qa_run = r.id)
		ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]AgentWork{}
	for rows.Next() {
		var a AgentWork
		if err := rows.Scan(&a.ProjectID, &a.AgentKey, &a.AgentName, &a.ModuleKey, &a.ModuleTitle,
			&a.Model, &a.StartedBy, &a.StartedAt); err != nil {
			return nil, err
		}
		out[a.ProjectID] = append(out[a.ProjectID], a)
	}
	return out, rows.Err()
}
