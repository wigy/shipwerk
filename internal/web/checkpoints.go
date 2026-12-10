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
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	err := s.store.SetCheckpoint(r.Context(), r.PathValue("key"), r.PostFormValue("mode"), s.actor.ID)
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
