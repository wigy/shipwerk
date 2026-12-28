package web

import (
	"context"
	"errors"
	"strings"

	"github.com/wigy/shipwerk/internal/importer"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/store"
)

// planButton is the button that starts the planner, the same on the board,
// the summary and the planning page (the template plan-button).
type planButton struct {
	Label, Title string
	Class        string
	Disabled     bool
}

// planButton words the button by what pressing it would do: disabled with the
// reason when planning can't start, secondary when nothing has changed since
// the plan was made (planning again still works: the running app's telemetry
// may tell something new).
func (s *Server) planButton(ctx context.Context, p store.Project, agent store.Agent, hasPlan bool, active []store.Run) (planButton, error) {
	for _, run := range active {
		if run.AgentKey == planner.AgentKey {
			return planButton{Label: "Agent is working…", Title: "The " + agent.Name + " agent is planning this project", Disabled: true}, nil
		}
	}
	cant := func(label, title string) (planButton, error) {
		return planButton{Label: label, Title: title, Class: "unavailable", Disabled: true}, nil
	}
	if p.Stopped() {
		return cant("Project is stopped", "Press Start on the project's board to plan again")
	}
	if agent.Stopped {
		return cant("Planner is stopped", "Start the "+agent.Name+" agent on the overview to plan")
	}
	c, err := s.store.ContextByName(ctx, "vision")
	if err != nil {
		return planButton{}, err
	}
	vision, err := s.store.Document(ctx, p.ID, c)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return planButton{}, err
	}
	if strings.TrimSpace(vision.BodyMD) == "" {
		return cant("Write the vision first", "Planning starts from the project's vision")
	}
	title := "The " + agent.Name + " agent turns the vision into modules and asks questions where it needs more information"
	if !hasPlan {
		return planButton{Label: "Launch planning", Title: title}, nil
	}
	outdated, err := s.store.PlanOutdated(ctx, p.ID, planner.AgentKey, importer.AgentKey)
	if err != nil {
		return planButton{}, err
	}
	if !outdated {
		return planButton{Label: "Plan again", Class: "secondary",
			Title: "The vision, answers, decisions and milestones haven't changed since the plan was made"}, nil
	}
	return planButton{Label: "Continue planning", Title: title}, nil
}
