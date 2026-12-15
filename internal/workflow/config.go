package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// Where a stage's approval choice comes from.
const (
	SourceDefault    = "default"    // the workflow's definition
	SourceCheckpoint = "checkpoint" // the spec approval (specs stage) or manual testing (QA stage) checkpoint
	SourceProject    = "project"    // a person's choice for the project
)

// StageSetting is a stage of a project's workflow with its effective
// approval choice and where that comes from.
type StageSetting struct {
	Stage
	Default      bool   // ApprovalAfter in the definition
	Source       string // SourceDefault, SourceCheckpoint or SourceProject
	Configurable bool   // false for the last stage (nothing follows it) and for a skipped one
	Skipped      bool   // the project skips QA
	UpdatedBy    string // for SourceProject
	UpdatedAt    string
}

// ProjectWorkflow is one item type's workflow as a project runs it.
type ProjectWorkflow struct {
	Type       string
	Stages     []StageSetting
	Customized bool // the project changed at least one approval
}

// projectDefinition returns the workflow items of a type follow in a
// project. A person's choice for the project wins; otherwise the approval
// after specs follows the project's spec approval checkpoint when that is
// automatic
// (the specs are then approved without asking); otherwise the definition's
// default applies. While the manual testing checkpoint skips QA, nothing
// asks for approval after QA, whatever was chosen.
func projectDefinition(ctx context.Context, st *store.Store, projectID int64, itemType string) (Definition, []StageSetting, error) {
	d, ok := Definitions[itemType]
	if !ok {
		return d, nil, fmt.Errorf("no workflow for %q", itemType)
	}
	cp, err := st.ProjectCheckpoint(ctx, projectID, "spec_approval")
	if err != nil {
		return d, nil, err
	}
	testing, err := st.ProjectCheckpoint(ctx, projectID, "manual_testing")
	if err != nil {
		return d, nil, err
	}
	chosen, err := st.WorkflowApprovals(ctx, projectID)
	if err != nil {
		return d, nil, err
	}
	d.Stages = slices.Clone(d.Stages)
	settings := make([]StageSetting, len(d.Stages))
	for i := range d.Stages {
		s := &d.Stages[i]
		set := StageSetting{Default: s.ApprovalAfter, Source: SourceDefault, Configurable: i < len(d.Stages)-1}
		if s.Key == StageSpecs && s.ApprovalAfter && cp.IsAuto() {
			s.ApprovalAfter, set.Source = false, SourceCheckpoint
		}
		if s.Key == StageQA && testing.Mode == checkpoint.TestSkip {
			s.ApprovalAfter, set.Source, set.Configurable, set.Skipped = false, SourceCheckpoint, false, true
		}
		for _, c := range chosen {
			if c.ItemType == itemType && c.Stage == s.Key && set.Configurable {
				s.ApprovalAfter, set.Source, set.UpdatedBy, set.UpdatedAt = c.Approval, SourceProject, c.UpdatedBy, c.UpdatedAt
			}
		}
		set.Stage = *s
		settings[i] = set
	}
	return d, settings, nil
}

// Workflows returns a project's workflows, features first.
func (s *Service) Workflows(ctx context.Context, projectID int64) ([]ProjectWorkflow, error) {
	var out []ProjectWorkflow
	for _, t := range store.WorkTypes {
		_, settings, err := projectDefinition(ctx, s.st, projectID, t)
		if err != nil {
			return nil, err
		}
		w := ProjectWorkflow{Type: t, Stages: settings}
		for _, st := range settings {
			w.Customized = w.Customized || st.Source == SourceProject
		}
		out = append(out, w)
	}
	return out, nil
}

// SetApprovals sets, for one item type of a project, after which stages a
// person approves: approvals holds every configurable stage, true where an
// approval is wanted. Only stages whose effective choice changes are
// stored. Items already waiting for approval keep waiting; the change
// applies from their next stage on.
func (s *Service) SetApprovals(ctx context.Context, projectID int64, itemType string, approvals map[string]bool, actorID int64) error {
	d, ok := Definitions[itemType]
	if !ok {
		return store.ValidationError("choose the feature or the bug workflow")
	}
	_, current, err := projectDefinition(ctx, s.st, projectID, itemType)
	if err != nil {
		return err
	}
	changed := map[string]bool{}
	for key, on := range approvals {
		i := d.index(key)
		if i < 0 {
			return store.ValidationError(fmt.Sprintf("the %s workflow has no stage %q", itemType, key))
		}
		if !current[i].Configurable {
			if on && current[i].Skipped {
				return store.ValidationError("this project skips QA, so nothing can wait for approval after it")
			}
			if on {
				return store.ValidationError(fmt.Sprintf("%s is the last stage: nothing follows it to wait for, so it can't ask for approval", current[i].Label))
			}
			continue
		}
		if current[i].ApprovalAfter != on {
			changed[key] = on
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return s.st.SetWorkflowApprovals(ctx, projectID, itemType, changed, actorID)
}

// ResetApprovals returns one item type of a project to the default
// approvals.
func (s *Service) ResetApprovals(ctx context.Context, projectID int64, itemType string) error {
	if _, ok := Definitions[itemType]; !ok {
		return store.ValidationError("choose the feature or the bug workflow")
	}
	return s.st.ResetWorkflowApprovals(ctx, projectID, itemType)
}
