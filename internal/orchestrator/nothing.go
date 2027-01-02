package orchestrator

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// nothingSection tells the coding agent how to close a spec that changes
// nothing. Making no changes isn't enough: it may also be stuck.
const nothingSection = "# If there is nothing to change\n\n" +
	"Should the code already do everything the spec asks for, so that no change is needed, commit nothing and end your reply with a paragraph that starts like this:\n\n" +
	"    Nothing to change: <why, in a few plain sentences that the person who asked for this can be shown>\n\n" +
	"The spec is then closed without a person looking at it, and the person who asked is told why, so write it only when you have checked it in the code. " +
	"When something should change but you can't do it as the spec says, or the spec contradicts itself or the code, don't write it: explain what is in the way and what you suggest, and a person decides.\n\n"

var nothingLine = regexp.MustCompile(`(?mi)^[ \t>*_#-]*nothing to change[*_]*:[*_]*[ \t]*`)

// nothingToChange is the reason in the coding agent's reply why nothing
// should change, or "" if it doesn't say so.
func nothingToChange(reply string) string {
	m := nothingLine.FindAllStringIndex(reply, -1)
	if len(m) == 0 {
		return ""
	}
	return strings.TrimSpace(reply[m[len(m)-1][1]:])
}

// mayDrop tells whether the coding agent may close j's spec as changing
// nothing, as the nothing_to_change checkpoint says. Never one that tells
// what QA found: testing it again would only find it again.
func (o *Orchestrator) mayDrop(ctx context.Context, j store.Job) (bool, error) {
	sp, err := o.store.Spec(ctx, j.ProjectID, j.SpecID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || sp.FollowUp() {
		return false, err
	}
	cp, err := o.store.ProjectCheckpoint(ctx, j.ProjectID, "nothing_to_change")
	return err == nil && cp.IsAuto(), err
}
