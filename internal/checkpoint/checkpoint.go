// Package checkpoint lists the points in the pipeline where work either
// waits for a human or continues automatically. The list and the defaults
// live here; the store keeps only the modes a human has chosen.
package checkpoint

// Modes.
const (
	Human = "human" // wait for a person
	Auto  = "auto"  // continue automatically
)

// Checkpoint is one decision point in the pipeline.
type Checkpoint struct {
	Key         string
	Stage       string
	Name        string
	Description string // what happens in each mode
	Default     string
	// InUse is false for checkpoints of parts that aren't built yet; their
	// setting takes effect once those parts exist.
	InUse bool
	// Warning is shown when the checkpoint is set to Auto.
	Warning string
}

// Stages in pipeline order.
var Stages = []string{"Planning", "Specs", "Coding", "Review", "Delivery"}

// All checkpoints, in pipeline order.
var All = []Checkpoint{
	{Key: "plan_apply", Stage: "Planning", Name: "Apply plan changes",
		Description: "Human: changes the planner proposes to modules and relations wait for review. Automatic: they replace the plan right away.",
		Default:     Auto},
	{Key: "module_in_progress", Stage: "Planning", Name: "Mark module in progress",
		Description: "Automatic: a planned module turns in progress when specs are written for it. Human: its status changes only when a person sets it.",
		Default:     Auto, InUse: true},
	{Key: "spec_approval", Stage: "Specs", Name: "Approve specs",
		Description: "Human: new specs wait for approval. Automatic: they are approved as soon as they are written.",
		Default:     Human, InUse: true,
		Warning: "Specs will go to implementation without anyone reading them."},
	{Key: "start_coding", Stage: "Coding", Name: "Start coding",
		Description: "Human: an approved spec starts when a person presses Start coding. Automatic: when a spec is approved, the module's next approved spec is queued for a coding agent (one job per module at a time).",
		Default:     Human, InUse: true},
	{Key: "review_verdict", Stage: "Review", Name: "Act on the review",
		Description: "Automatic: an approving review lets the change continue to a pull request, and requested changes go back to the coding agent (at most twice). Human: a person reads every review and accepts it or sends the work back.",
		Default:     Auto, InUse: true},
	{Key: "open_pr", Stage: "Delivery", Name: "Open pull request",
		Description: "Automatic: after review the branch is pushed and a pull request is opened on GitHub. Human: a person confirms first.",
		Default:     Auto, InUse: true},
	{Key: "merge_pr", Stage: "Delivery", Name: "Merge pull request",
		Description: "Human: a person confirms the merge after review and CI pass. Automatic: the pull request is squash-merged once the reviewed commit passes CI.",
		Default:     Human, InUse: true,
		Warning: "Code written and reviewed only by agents will reach the default branch."},
	{Key: "deploy_qa", Stage: "Delivery", Name: "Deploy to QA",
		Description: "Automatic: merged changes are deployed to the QA server. Human: a person starts the deployment.",
		Default:     Auto},
	{Key: "release_live", Stage: "Delivery", Name: "Release to production",
		Description: "Human: a person releases to the live server. Automatic: changes accepted in QA are released.",
		Default:     Human,
		Warning:     "Changes will reach production without a person deciding."},
}

// ByKey finds a checkpoint.
func ByKey(key string) (Checkpoint, bool) {
	for _, c := range All {
		if c.Key == key {
			return c, true
		}
	}
	return Checkpoint{}, false
}
