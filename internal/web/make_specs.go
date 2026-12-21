package web

import "github.com/wigy/shipwerk/internal/store"

// specsButton is the button that runs the spec writer on a module. A run
// adds to the module's specs, so the text tells what it does now.
type specsButton struct {
	Label, Title, Class string
	Busy                bool
}

// makeSpecs is the button of a module with these specs. answered: people
// answered all its questions, some since the spec writer last read them.
func makeSpecs(specs []store.Spec, answered, running, queued bool) specsButton {
	b := specsButton{Label: "Make Specs", Title: "The spec writer agent writes one or more implementation specs for this module"}
	switch {
	case !hasSpecs(specs):
	case answered:
		b.Label = "Continue with Answers"
		b.Title = "The spec writer goes on with your answers and adds the specs still missing; existing ones stay as they are"
	default:
		b.Label, b.Class = "Make More Specs", "secondary"
		b.Title = "Adds specs for what is still missing; existing ones stay as they are"
	}
	switch {
	case running:
		b.Label, b.Busy = "Spec writer working…", true
	case queued:
		b.Label, b.Busy = "Queued for specs", true
	}
	return b
}

// hasSpecs reports whether any of a module's specs isn't rejected.
func hasSpecs(specs []store.Spec) bool {
	for _, sp := range specs {
		if sp.Status != store.SpecRejected {
			return true
		}
	}
	return false
}
