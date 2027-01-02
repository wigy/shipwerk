package checkpoint

// Preset is a ready-made level of human involvement: a mode for each
// checkpoint in use. A new project picks one; its checkpoints can still be
// changed one by one afterwards.
type Preset struct {
	Key     string
	Name    string
	Summary string
	People  []string          // what people still do, for the choice
	Modes   map[string]string // checkpoint key → mode
}

// Presets, from the most human involvement to the least.
var Presets = []Preset{
	{Key: "hands_on", Name: "Hands-on",
		Summary: "A person decides every step; agents write specs and code when asked.",
		People:  []string{"approve specs and start coding", "review every change", "confirm each pull request and merge", "deploy to QA and test", "release"},
		Modes: map[string]string{
			"module_in_progress": Human, "module_complete": Human, "spec_approval": Human, "nothing_to_change": Human, "answer_questions": Human, "start_coding": Human, "review": ReviewHuman,
			"open_pr": Human, "merge_pr": Human, "deploy_qa": Human, "manual_testing": TestHuman, "release_live": Human,
		}},
	{Key: "balanced", Name: "Balanced",
		Summary: "Agents code, review and deploy to QA; a person approves specs, merges, tests and releases.",
		People:  []string{"approve specs", "confirm merges", "test on the QA server", "release"},
		Modes: map[string]string{
			"module_in_progress": Auto, "module_complete": Auto, "spec_approval": Human, "nothing_to_change": Auto, "answer_questions": Human, "start_coding": Auto, "review": ReviewAgent,
			"open_pr": Auto, "merge_pr": Human, "deploy_qa": Auto, "manual_testing": TestHuman, "release_live": Human,
		}},
	{Key: "autonomous", Name: "Autonomous",
		Summary: "Agents carry work from spec to tested merge on their own; a person decides releases.",
		People:  []string{"release"},
		Modes: map[string]string{
			"module_in_progress": Auto, "module_complete": Auto, "spec_approval": Auto, "nothing_to_change": Auto, "answer_questions": Auto, "start_coding": Auto, "review": ReviewAgent,
			"open_pr": Auto, "merge_pr": Auto, "deploy_qa": Auto, "manual_testing": TestAgent, "release_live": Human,
		}},
}

// ChosenApart are checkpoints the presets leave alone: the new project
// wizard asks for them on their own.
var ChosenApart = []string{"automated_tests"}

// PresetByKey finds a preset.
func PresetByKey(key string) (Preset, bool) {
	for _, p := range Presets {
		if p.Key == key {
			return p, true
		}
	}
	return Preset{}, false
}
