// Package checkpoint lists the points in the pipeline where work either
// waits for a human or continues automatically. The list and the defaults
// live here; the store keeps only the modes a human has chosen.
package checkpoint

import "slices"

// Modes.
const (
	Human = "human" // wait for a person
	Auto  = "auto"  // continue automatically
)

// Review modes: who reviews a change before its pull request.
const (
	ReviewHuman = "human" // a person reviews; the review agent doesn't run
	ReviewAgent = "agent" // the review agent reviews and its verdict applies
	ReviewNone  = "none"  // no review
)

// Manual testing modes: who tests a work item on the QA server.
const (
	TestHuman = "human" // a person follows the specs' testing sections
	TestAgent = "agent" // the QA agent does
	TestNone  = "none"  // no manual testing: specs have no testing section
	TestSkip  = "skip"  // no QA at all: as none, and nothing asks for approval after QA
)

// ManualTests reports whether a manual_testing mode has anyone test
// changes.
func ManualTests(mode string) bool { return mode != TestNone && mode != TestSkip }

// Automated test levels: which tests every change must bring and pass.
const (
	TestsNone        = "none"        // no automated tests are required
	TestsUnit        = "unit"        // unit tests for the logic a change adds or changes
	TestsIntegration = "integration" // also tests across real components
)

// Option is one mode a checkpoint can be set to.
type Option struct {
	Value string
	Label string
}

// binary are the modes of most checkpoints.
var binary = []Option{{Human, "Human check"}, {Auto, "Automatic"}}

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
	// Warning is shown when the checkpoint is set to one of WarnOn (Auto
	// unless set).
	Warning string
	WarnOn  []string
	// Options lists the modes; empty means Human and Auto.
	Options []Option
}

// Modes returns the modes the checkpoint can be set to.
func (c Checkpoint) Modes() []Option {
	if len(c.Options) > 0 {
		return c.Options
	}
	return binary
}

// Allows reports whether mode is one of the checkpoint's modes.
func (c Checkpoint) Allows(mode string) bool {
	for _, o := range c.Modes() {
		if o.Value == mode {
			return true
		}
	}
	return false
}

// WarnModes are the modes that show the warning.
func (c Checkpoint) WarnModes() []string {
	if len(c.WarnOn) > 0 {
		return c.WarnOn
	}
	return []string{Auto}
}

// Warns reports whether mode shows the warning.
func (c Checkpoint) Warns(mode string) bool {
	return c.Warning != "" && slices.Contains(c.WarnModes(), mode)
}

// Stages in pipeline order.
var Stages = []string{"Planning", "Specs", "Coding", "Review", "Delivery", "QA", "Release"}

// All checkpoints, in pipeline order.
var All = []Checkpoint{
	{Key: "plan_apply", Stage: "Planning", Name: "Apply plan changes",
		Description: "Human: changes the planner proposes to modules and relations wait for review. Automatic: they replace the plan right away.",
		Default:     Auto},
	{Key: "module_in_progress", Stage: "Planning", Name: "Mark module in progress",
		Description: "Automatic: a planned module turns in progress when specs are written for it. Human: its status changes only when a person sets it.",
		Default:     Auto, InUse: true},
	{Key: "module_complete", Stage: "Planning", Name: "Mark module complete",
		Description: "Automatic: a module turns complete when its last open spec is implemented or rejected, at least one is implemented, and the spec writer has no open questions about it. No more specs are written for a complete module until a person sets its status back. Human: only a person marks modules complete.",
		Default:     Auto, InUse: true},
	{Key: "spec_approval", Stage: "Specs", Name: "Approve specs",
		Description: "Human: new specs wait for approval. Automatic: they are approved as soon as they are written.",
		Default:     Human, InUse: true,
		Warning: "Specs will go to implementation without anyone reading them."},
	{Key: "answer_questions", Stage: "Specs", Name: "Answer questions",
		Description: "Human: the spec writer's questions wait for a person, who may take its suggestion with Use this. Automatic: its suggestion becomes the answer as soon as it asks, and the spec writer writes the specs on its suggestions in the same run instead of waiting for answers. A person can still change an answer; agents get the new one from then on.",
		Default:     Human, InUse: true,
		Warning: "Agents will decide what the spec writer would have asked a person."},
	{Key: "start_coding", Stage: "Coding", Name: "Start coding",
		Description: "Human: an approved spec starts when a person presses Start coding. Automatic: each module's approved specs are queued for a coding agent one at a time, in order: the next starts when the one before is merged, and none while that one's job has failed or was cancelled.",
		Default:     Human, InUse: true},
	{Key: "nothing_to_change", Stage: "Coding", Name: "Close what needs no change",
		Description: "Automatic: when the spec writer finds that a request needs no change, or the coding agent that the code already does all a spec asks for, it is closed with the agent's reason. If the project's app sent the request, the app gets the reason for the person who asked. Human: it waits for a person, who closes it or sends it back. Work an agent couldn't do always waits for a person.",
		Default:     Auto, InUse: true},
	{Key: "automated_tests", Stage: "Coding", Name: "Automated tests",
		Description: "Unit: every spec names the unit tests for the logic it adds or changes, the coding agent writes them, and the repository's test command must pass before the change is reviewed; failures go back to the coding agent. Unit + integration: also tests across real components (database, HTTP handlers, files), with outside services faked. No tests: none are required and the test command doesn't run.",
		Default:     TestsUnit, InUse: true,
		Options: []Option{{TestsNone, "No tests"}, {TestsUnit, "Unit"}, {TestsIntegration, "Unit + integration"}},
		Warning: "Changes merge without automated tests.", WarnOn: []string{TestsNone}},
	{Key: "review", Stage: "Review", Name: "Review the change",
		Description: "Agent: the review agent reviews every change; an approval continues to the pull request and requested changes go back to the coding agent (up to the review agent's round limit). Human: the review agent doesn't run; a person reads the change on the job page and accepts it or sends it back. No review: the change goes straight to the pull request; merging still follows the merge checkpoint.",
		Default:     ReviewAgent, InUse: true,
		Options: []Option{{ReviewHuman, "Human"}, {ReviewAgent, "Agent"}, {ReviewNone, "No review"}},
		Warning: "Code written by an agent goes to a pull request without anyone reviewing it.", WarnOn: []string{ReviewNone}},
	{Key: "open_pr", Stage: "Delivery", Name: "Open pull request",
		Description: "Automatic: after review the branch is pushed and a pull request is opened on GitHub. Human: a person confirms first.",
		Default:     Auto, InUse: true},
	{Key: "merge_pr", Stage: "Delivery", Name: "Merge pull request",
		Description: "Human: a person confirms the merge after review and CI pass. Automatic: the pull request is squash-merged once the reviewed commit passes CI.",
		Default:     Human, InUse: true,
		Warning: "Code written and reviewed only by agents will reach the default branch."},
	{Key: "deploy_qa", Stage: "QA", Name: "Deploy to QA",
		Description: "Automatic: when a work item reaches QA, the default branch is deployed to the QA server. Human: a person presses Deploy on the item first. Testing on production (a project without a QA server) always waits for a person to deploy.",
		Default:     Auto, InUse: true},
	{Key: "manual_testing", Stage: "QA", Name: "Manual testing",
		Description: "Human: a person follows each spec's manual testing section on the QA server (or production, without one) and reports the outcome. Agent: the QA agent follows them and returns failures to coding. No testing: specs have no testing section and the QA stage passes without deploying; work items still wait for approval after QA where the workflow asks for it. Skip QA: as no testing, and no approval after QA either, so work goes straight from coding to release.",
		Default:     TestHuman, InUse: true,
		Options: []Option{{TestHuman, "Human"}, {TestAgent, "Agent"}, {TestNone, "No testing"}, {TestSkip, "Skip QA"}},
		Warning: "Work items pass QA without anyone trying the change.", WarnOn: []string{TestNone, TestSkip}},
	{Key: "release_live", Stage: "Release", Name: "Release to production",
		Description: "Human: work that passed QA waits until a person releases it on the Releases page. Automatic: when an item reaches the release stage, everything waiting is released at once: the commit that passed QA is tagged with the next version and deployed to production. Specs built without a work item go along; on their own they wait for a person.",
		Default:     Human, InUse: true,
		Warning: "Changes will reach production without a person deciding."},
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

// TestsRequirement says what a test level asks of every change, for agents'
// prompts; empty for no tests.
func TestsRequirement(level string) string {
	switch level {
	case TestsUnit:
		return "Unit tests: every change adds or updates unit tests for the logic it adds or changes, and the whole suite passes."
	case TestsIntegration:
		return "Unit and integration tests: every change adds or updates unit tests for the logic it adds or changes, and integration tests for behaviour across real components (database, HTTP handlers, files; outside services faked), and the whole suite passes."
	}
	return ""
}
