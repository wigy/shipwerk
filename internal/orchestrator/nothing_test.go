package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

func TestNothingToChangeReply(t *testing.T) {
	for reply, want := range map[string]string{
		"I looked.\n\nNothing to change: the page has it.\nSee Settings.": "the page has it.\nSee Settings.",
		"**Nothing to change:** It works.":                                "It works.",
		"There is nothing to change: no, wait.":                           "",
		"I couldn't do it: the spec is wrong.":                            "",
		"Nothing to change:":                                              "",
	} {
		if got := nothingToChange(reply); got != want {
			t.Errorf("%q: %q, want %q", reply, got, want)
		}
	}
}

// The coding agent that says there is nothing to change ends the job and its
// spec; where a person decides about that, the job waits.
func TestNothingToChange(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{checkpoint.Auto, checkpoint.Human} {
		t.Run(mode, func(t *testing.T) {
			e := setup(t)
			e.overrideCheckpoint(t, "nothing_to_change", mode)
			if err := os.WriteFile(filepath.Join(e.dir, "coder-result"), []byte(`I looked.\n\nNothing to change: the page has it.`), 0o644); err != nil {
				t.Fatal(err)
			}
			e.agentModes(t, "coder", "nothing")
			sp := e.approvedSpec(t, "store", "One")
			id := e.createJob(t, sp)
			j := e.settle(t, id, time.Minute)
			if !strings.Contains(e.prompt("coder"), "# If there is nothing to change") {
				t.Error("the agent isn't told how to say so")
			}
			got, err := e.st.Spec(ctx, 1, sp.ID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == checkpoint.Human {
				if j.Status != store.JobWaiting || !strings.Contains(j.Reason, "found nothing to change: the page has it.") || got.Status != store.SpecApproved {
					t.Fatalf("%s %q, spec %s", j.Status, j.Reason, got.Status)
				}
				return
			}
			if j.Status != store.JobCancelled || j.Reason != "Nothing to change: the page has it." || j.FinishedAt == "" ||
				got.Status != store.SpecRejected || got.DecisionNote != j.Reason {
				t.Fatalf("%s %q, spec %s %q", j.Status, j.Reason, got.Status, got.DecisionNote)
			}
		})
	}
}
