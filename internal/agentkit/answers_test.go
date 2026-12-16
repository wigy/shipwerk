package agentkit

import (
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestAnswers(t *testing.T) {
	got := Answers([]store.Question{
		{Question: "TTL?", Answer: " 72h "},
		{Question: "Open?"},
		{Question: "Format?", Answer: "YAML", SourceKind: store.SourceModule, SourceRef: "files", SourceTitle: "Files"},
		{Question: "Gone?", Answer: "Yes", SourceKind: store.SourceWorkItem, SourceRef: "7"},
		{Question: "Decided?", Answer: "Yes", DecisionID: 3},
	})
	want := "About the project\nQ: TTL?\nA: 72h\n\nAbout module Files\nQ: Format?\nA: YAML\n\nAbout work item 7\nQ: Gone?\nA: Yes\n\n"
	if got != want {
		t.Errorf("%q", got)
	}
}
