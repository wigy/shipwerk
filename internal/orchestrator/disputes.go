package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// A dispute: something found a problem, and the coding agent changed nothing
// and explained why. Whoever found it decides once more, knowing the
// explanation; if they still find it, a person decides. jobs.disputed_by
// keeps who, until they are satisfied or the coding agent commits something.
const (
	disputeReview = "review"
	disputeTests  = "tests"
	disputeCI     = "ci"       // GitHub hasn't been asked to run CI again yet
	disputeRerun  = "ci_rerun" // it has
	disputeQA     = "qa"

	// CIRerunGrace is how long GitHub may still show the failed run after it
	// was asked to run it again.
	CIRerunGrace = time.Minute
)

// disputeNext is where the job goes to be decided again, by who disputes.
var disputeNext = map[string]struct{ stage, message string }{
	disputeReview: {store.StageReview, "the review agent reviews it again, knowing why."},
	disputeTests:  {store.StageTest, "the tests run once more."},
	disputeCI:     {store.StageCI, "CI runs once more."},
	disputeQA:     {store.StageQA, "the QA agent tests it again, knowing why."},
}

// disputed tells whose finding the coding agent left as it is, given the
// feedback it got: empty when a person asked for the change, or it isn't
// something to decide again (a conflict must be merged).
func (o *Orchestrator) disputed(ctx context.Context, jobID int64, feedback []store.Feedback) (string, error) {
	by := ""
	for _, f := range feedback {
		switch f.Source {
		case feedbackPR: // asked for no change, says the coding agent
		case disputeReview, disputeTests, disputeCI:
			by = f.Source
		case disputeQA:
			// A person declines with the same source; only agents have a run.
			tests, err := o.store.JobTests(ctx, jobID)
			if err != nil {
				return "", err
			}
			if len(tests) == 0 || tests[len(tests)-1].RunID == 0 {
				return "", nil
			}
			by = disputeQA
		default:
			return "", nil
		}
	}
	return by, nil
}

// settle ends a dispute by any of who.
func (s *step) settle(ctx context.Context, who ...string) error {
	for _, w := range who {
		if s.j.DisputedBy == w {
			return s.update(ctx, store.JobFields{"disputed_by": ""})
		}
	}
	return nil
}

// explanation is why the coding agent changed nothing.
func explanation(j store.Job) string {
	if e := strings.TrimSpace(j.Summary); e != "" {
		return e
	}
	return "(It gave no explanation.)"
}

// disagreement waits for a person, with both sides: the first line says what
// happened, one line each what they say.
func disagreement(j store.Job, what, who, finding, choices string) outcome {
	return wait(j, fmt.Sprintf("%s, and the coding agent says nothing needs changing. %s\n%s: %s\nCoding agent: %s",
		what, choices, who, clip(finding, 220), clip(explanation(j), 220)))
}

// disputeSection tells the review agent what it found before and why the
// coding agent changed nothing.
func disputeSection(j store.Job, r store.JobReview) string {
	return fmt.Sprintf(`# Your earlier review, and the coding agent's answer

You reviewed this change before and requested changes. The coding agent changed nothing and explained why. Review the change again in that light. Its explanation is a claim, not evidence: check it in the code, and against the spec and the decisions. Approve if it holds and nothing else must change. If a finding still stands, request changes and say why the explanation doesn't settle it: a person decides then.

## Your review

%s

## The coding agent's explanation

%s

`, reviewFeedback(r), explanation(j))
}
