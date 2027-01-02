package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

// The workflows page: a project's work items waiting for approval, and
// after which stages its feature and bug workflows ask for approval.

func workflowsURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/workflows"
}

// approvalRow is an item waiting for approval with what approving does.
type approvalRow struct {
	store.WorkItem
	StageLabel string
	Specs      int // specs that approving the specs stage approves
	Allowed    map[string]bool
}

func (s *Server) workflowsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.workEnabled(w) {
		return
	}
	s.renderWorkflows(w, r, p, "", http.StatusOK)
}

func (s *Server) renderWorkflows(w http.ResponseWriter, r *http.Request, p store.Project, msg string, code int) {
	ctx := r.Context()
	work := s.opts.Work
	items, err := s.store.WorkItems(ctx, p.ID, store.WorkFilter{State: store.WorkApproval})
	if err != nil {
		s.fail(w, err)
		return
	}
	var waiting []approvalRow
	for _, it := range items {
		def, err := work.Definition(ctx, it)
		if err != nil {
			s.fail(w, err)
			return
		}
		row := approvalRow{WorkItem: it, StageLabel: it.Stage, Allowed: map[string]bool{}}
		if st, ok := def.Stage(it.Stage); ok {
			row.StageLabel = st.Label
		}
		if it.Stage == workflow.StageSpecs {
			specs, err := s.store.WorkItemSpecs(ctx, p.ID, it.ID)
			if err != nil {
				s.fail(w, err)
				return
			}
			for _, sp := range specs {
				if sp.Status == store.SpecWaiting {
					row.Specs++
				}
			}
		}
		for _, ev := range workflow.Allowed(def, it, work.Manual(it.Stage)) {
			row.Allowed[ev] = true
		}
		waiting = append(waiting, row)
	}
	flows, err := work.Workflows(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	manual := map[string]bool{}
	for _, f := range flows {
		for _, st := range f.Stages {
			manual[st.Key] = work.Manual(st.Key)
		}
	}
	nothing, err := s.store.ProjectCheckpoint(ctx, p.ID, "nothing_to_change")
	if err != nil {
		s.fail(w, err)
		return
	}
	s.renderStatus(w, code, "workflows", map[string]any{"Nothing": nothing, "Project": p, "Waiting": waiting, "Workflows": flows,
		"Manual": manual, "Message": msg, "Saved": r.URL.Query().Get("saved")})
}

// saveWorkflow stores one item type's approval choices (form: approval
// checkboxes named after their stages; action=reset returns to defaults).
func (s *Server) saveWorkflow(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.workEnabled(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	typ := r.PathValue("type")
	var err error
	if r.PostFormValue("action") == "reset" {
		err = s.opts.Work.ResetApprovals(r.Context(), p.ID, typ)
	} else {
		approvals := map[string]bool{}
		if def, ok := workflow.Definitions[typ]; ok {
			for _, st := range def.Stages {
				approvals[st.Key] = false
			}
		}
		for _, stage := range r.PostForm["approval"] {
			approvals[stage] = true
		}
		err = s.opts.Work.SetApprovals(r.Context(), p.ID, typ, approvals, s.who(r.Context()).ID)
	}
	var invalid store.ValidationError
	if errors.As(err, &invalid) {
		s.renderWorkflows(w, r, p, invalid.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, workflowsURL(p.ID)+"?saved="+typ+"#workflow-"+typ, http.StatusSeeOther)
}
