package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// approvals returns stage → effective approval of a project's workflow.
func approvals(t *testing.T, e env, projectID int64, typ string) map[string]string {
	t.Helper()
	flows, err := e.svc.Workflows(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range flows {
		if f.Type != typ {
			continue
		}
		for _, st := range f.Stages {
			v := "off"
			if st.ApprovalAfter {
				v = "on"
			}
			out[st.Key] = v + "/" + st.Source
		}
	}
	return out
}

func TestWorkflowApprovalSettings(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	if got := approvals(t, e, 1, store.WorkFeature); got[StageSpecs] != "on/default" || got[StageCoding] != "off/default" || got[StageQA] != "on/default" {
		t.Fatalf("feature defaults %v", got)
	}
	if got := approvals(t, e, 1, store.WorkBug); got[StageSpecs] != "off/default" || got[StageQA] != "on/default" {
		t.Fatalf("bug defaults %v", got)
	}

	// The spec approval checkpoint turns the feature's approval after specs
	// off, unless the project chose otherwise.
	if err := e.st.SetCheckpoint(ctx, "spec_approval", checkpoint.Auto, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	if got := approvals(t, e, 1, store.WorkFeature); got[StageSpecs] != "off/checkpoint" {
		t.Fatalf("with automatic spec approval %v", got)
	}
	set := func(typ string, on ...string) error {
		m := map[string]bool{StageSpecs: false, StageCoding: false, StageQA: false, StageRelease: false}
		for _, s := range on {
			m[s] = true
		}
		return e.svc.SetApprovals(ctx, 1, typ, m, e.wigy.ID)
	}
	if err := set(store.WorkFeature, StageSpecs, StageCoding); err != nil {
		t.Fatal(err)
	}
	got := approvals(t, e, 1, store.WorkFeature)
	if got[StageSpecs] != "on/project" || got[StageCoding] != "on/project" || got[StageQA] != "off/project" {
		t.Fatalf("after save %v", got)
	}
	// Only changes are stored; other projects and types keep defaults.
	rows, _ := e.st.WorkflowApprovals(ctx, 1)
	if len(rows) != 3 || rows[0].UpdatedBy != "wigy" {
		t.Fatalf("stored %+v", rows)
	}
	if got := approvals(t, e, 2, store.WorkFeature); got[StageCoding] != "off/default" {
		t.Fatalf("other project %v", got)
	}
	if got := approvals(t, e, 1, store.WorkBug); got[StageQA] != "on/default" {
		t.Fatalf("bug changed %v", got)
	}

	// Invalid choices store nothing.
	var invalid store.ValidationError
	for name, err := range map[string]error{
		"last stage":    set(store.WorkBug, StageRelease),
		"unknown stage": e.svc.SetApprovals(ctx, 1, store.WorkBug, map[string]bool{"deploy": true}, e.wigy.ID),
		"unknown type":  e.svc.SetApprovals(ctx, 1, "chore", map[string]bool{StageQA: true}, e.wigy.ID),
	} {
		if !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if rows, _ := e.st.WorkflowApprovals(ctx, 1); len(rows) != 3 {
		t.Fatalf("invalid save stored rows: %+v", rows)
	}

	if err := e.svc.ResetApprovals(ctx, 1, store.WorkFeature); err != nil {
		t.Fatal(err)
	}
	if got := approvals(t, e, 1, store.WorkFeature); got[StageSpecs] != "off/checkpoint" || got[StageCoding] != "off/default" {
		t.Fatalf("after reset %v", got)
	}
}

// The project's choices drive the items: an approval after coding is
// asked, and specs without an approval point are approved at once.
func TestProjectApprovalsDriveItems(t *testing.T) {
	ctx := context.Background()
	e, _ := specsEnv(t, twoSpecs)
	if err := e.svc.SetApprovals(ctx, 1, store.WorkFeature, map[string]bool{StageSpecs: false, StageCoding: true, StageQA: true}, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	id := e.create(t, store.WorkFeature, true)
	w := e.settle(t, id)
	is(t, w, StageCoding, store.WorkRunning) // coding is manual here
	specs, _ := e.st.WorkItemSpecs(ctx, 1, id)
	if specs[0].Status != store.SpecApproved || !strings.Contains(specs[0].DecisionNote, "this project's feature workflow") {
		t.Fatalf("specs not approved by the project's choice: %+v", specs[0])
	}
	e.apply(t, id, EvSucceed, "")
	is(t, e.item(t, id), StageCoding, store.WorkApproval)
	e.apply(t, id, EvApprove, "")
	is(t, e.item(t, id), StageQA, store.WorkReady)
}
