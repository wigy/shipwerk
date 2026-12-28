package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
)

// telemetryCheck is one part of a project's telemetry setup, as the
// Telemetry page lists it.
type telemetryCheck struct {
	OK   bool
	Text string
	Dep  int64 // the deployment it is about, 0 if none
}

// telemetryStatus is what works of a project's telemetry and what doesn't.
type telemetryStatus struct {
	Checks  []telemetryCheck
	Seen    map[string]bool // kinds that arrived in the last 30 days
	Missing bool            // the app doesn't report something the project keeps
	ItemID  int64           // the open work item that sets it up, 0 if none
}

var kindNames = map[string]string{telemetry.KindHTTP: "HTTP requests", telemetry.KindDB: "Database queries",
	telemetry.KindEvent: "Business events", telemetry.KindCrash: "Crashes"}

func (s *Server) telemetryStatus(ctx context.Context, projectID int64) (telemetryStatus, error) {
	var st telemetryStatus
	kinds, err := s.store.TelemetryKinds(ctx, projectID)
	if err != nil {
		return st, err
	}
	for _, env := range store.Envs {
		t, err := s.store.DeployTarget(ctx, projectID, env)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return st, err
		}
		label := store.EnvLabel(env)
		dep, err := s.store.LatestDeployment(ctx, projectID, env)
		switch {
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return st, err
		case t.Runner():
			st.Checks = append(st.Checks, telemetryCheck{Text: label + ": no telemetry, because QA Runner doesn't pass the settings on"})
		case err != nil:
			st.Checks = append(st.Checks, telemetryCheck{Text: label + ": not deployed yet; its first deployment passes the settings"})
		case dep.Status == store.DeployRunning:
			st.Checks = append(st.Checks, telemetryCheck{Text: label + ": being deployed", Dep: dep.ID})
		case deploy.PassedTelemetry(dep.Log):
			st.Checks = append(st.Checks, telemetryCheck{OK: true, Text: label + ": the latest deployment passed the settings to the app", Dep: dep.ID})
		default:
			st.Checks = append(st.Checks, telemetryCheck{Text: label + ": the latest deployment passed no settings; its log says why", Dep: dep.ID})
		}
	}
	if len(st.Checks) == 0 {
		st.Checks = append(st.Checks, telemetryCheck{Text: "No server is configured, so Shipwerk passes the settings to no app"})
	}
	if s.opts.Telemetry == nil {
		return st, nil
	}
	if st.Seen, err = s.opts.Telemetry.SeenKinds(ctx, projectID, time.Now().Add(-30*24*time.Hour)); err != nil {
		return st, err
	}
	keep := keepMap(kinds)
	for _, k := range telemetry.Kinds {
		switch {
		case !keep[k]:
		case st.Seen[k]:
			st.Checks = append(st.Checks, telemetryCheck{OK: true, Text: kindNames[k] + ": arriving"})
		case k == telemetry.KindCrash && len(st.Seen) > 0:
			// The app reports: having no crashes is good news.
			st.Checks = append(st.Checks, telemetryCheck{OK: true, Text: kindNames[k] + ": none in the last 30 days"})
		default:
			st.Checks = append(st.Checks, telemetryCheck{Text: kindNames[k] + ": nothing has arrived in the last 30 days"})
			st.Missing = true
		}
	}
	items, err := s.store.WorkItems(ctx, projectID, store.WorkFilter{})
	if err != nil {
		return st, err
	}
	for _, w := range items {
		if w.Title == telemetry.SetupTitle && w.State != store.WorkDone && w.State != store.WorkCancelled {
			st.ItemID = w.ID
		}
	}
	return st, nil
}

// setUpTelemetry starts a work item that makes the app report telemetry,
// or goes to the one already open.
func (s *Server) setUpTelemetry(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.workEnabled(w) {
		return
	}
	ctx := r.Context()
	st, err := s.telemetryStatus(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	id := st.ItemID
	if id == 0 {
		if !st.Missing {
			http.Redirect(w, r, telemetryURL(p.ID), http.StatusSeeOther)
			return
		}
		kinds, err := s.store.TelemetryKinds(ctx, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		if id, err = s.opts.Work.Create(ctx, store.WorkItem{ProjectID: p.ID, Type: store.WorkFeature, Title: telemetry.SetupTitle,
			DescriptionMD: telemetry.SetupTask(keepMap(kinds), st.Seen)}, true, s.who(ctx).ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	http.Redirect(w, r, workItemURL(p.ID, id), http.StatusSeeOther)
}
