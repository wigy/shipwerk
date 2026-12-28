package github

// CIResult is the combined state of a commit's workflow runs.
type CIResult string

const (
	CINone     CIResult = "none"     // no workflow run for the commit yet
	CIPending  CIResult = "pending"  // some run hasn't finished
	CIApproval CIResult = "approval" // a run waits for approval on GitHub
	CIPassed   CIResult = "passed"   // all succeeded or were skipped
	CIFailed   CIResult = "failed"   // some failed, was cancelled or timed out
)

// Aggregate combines workflow runs: pending while any is unfinished, failed
// once all finished and any failed, passed if all succeeded or were
// skipped.
func Aggregate(runs []WorkflowRun) CIResult {
	if len(runs) == 0 {
		return CINone
	}
	result := CIPassed
	for _, r := range runs {
		switch {
		case r.Status == "action_required" || r.Status == "waiting" || r.Conclusion == "action_required":
			return CIApproval
		case r.Status != "completed":
			result = CIPending
		case r.Conclusion == "success" || r.Conclusion == "skipped" || r.Conclusion == "neutral":
		default:
			if result != CIPending {
				result = CIFailed
			}
		}
	}
	return result
}
