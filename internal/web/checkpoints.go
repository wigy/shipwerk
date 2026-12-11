package web

import (
	"errors"
	"net/http"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// checkpointsPage shows every pipeline checkpoint, grouped by stage.
func (s *Server) checkpointsPage(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.Checkpoints(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	type stage struct {
		Name        string
		Checkpoints []store.CheckpointSetting
	}
	var stages []stage
	for _, name := range checkpoint.Stages {
		st := stage{Name: name}
		for _, c := range all {
			if c.Stage == name {
				st.Checkpoints = append(st.Checkpoints, c)
			}
		}
		stages = append(stages, st)
	}
	s.render(w, "checkpoints", map[string]any{"Stages": stages, "Section": "checkpoints"})
}

// saveCheckpoint autosaves one checkpoint's mode (form: mode).
func (s *Server) saveCheckpoint(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	err := s.store.SetCheckpoint(r.Context(), r.PathValue("key"), r.PostFormValue("mode"), s.who(r.Context()).ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case isUserError(err):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case err != nil:
		s.fail(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// projectCheckpointStages groups a project's checkpoint settings by stage.
type projectCheckpointStage struct {
	Name        string
	Checkpoints []store.ProjectCheckpointSetting
}

func groupProjectCheckpoints(all []store.ProjectCheckpointSetting) []projectCheckpointStage {
	var stages []projectCheckpointStage
	for _, name := range checkpoint.Stages {
		st := projectCheckpointStage{Name: name}
		for _, c := range all {
			if c.Stage == name {
				st.Checkpoints = append(st.Checkpoints, c)
			}
		}
		stages = append(stages, st)
	}
	return stages
}

// inheritMode is the form value that removes a project's override.
const inheritMode = "inherit"

// saveProjectCheckpoint autosaves one checkpoint's mode for a project (form:
// mode, or "inherit" to follow the global setting again).
func (s *Server) saveProjectCheckpoint(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	key, mode := r.PathValue("key"), r.PostFormValue("mode")
	var err error
	if mode == inheritMode {
		err = s.store.ClearProjectCheckpoint(r.Context(), p.ID, key)
	} else {
		err = s.store.SetProjectCheckpoint(r.Context(), p.ID, key, mode, s.who(r.Context()).ID)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case isUserError(err):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case err != nil:
		s.fail(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
