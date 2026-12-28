package github

import "testing"

func TestAggregate(t *testing.T) {
	run := func(status, conclusion string) WorkflowRun {
		return WorkflowRun{Status: status, Conclusion: conclusion}
	}
	cases := []struct {
		runs []WorkflowRun
		want CIResult
	}{
		{nil, CINone},
		{[]WorkflowRun{run("completed", "success"), run("completed", "skipped")}, CIPassed},
		{[]WorkflowRun{run("completed", "success"), run("in_progress", "")}, CIPending},
		{[]WorkflowRun{run("completed", "failure"), run("queued", "")}, CIPending},
		{[]WorkflowRun{run("completed", "failure"), run("completed", "success")}, CIFailed},
		{[]WorkflowRun{run("completed", "timed_out")}, CIFailed},
		{[]WorkflowRun{run("completed", "cancelled")}, CIFailed},
		{[]WorkflowRun{run("action_required", "")}, CIApproval},
		{[]WorkflowRun{run("completed", "action_required")}, CIApproval},
	}
	for i, c := range cases {
		if got := Aggregate(c.runs); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}
