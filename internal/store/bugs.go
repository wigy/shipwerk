package store

import (
	"context"
	"strings"
	"unicode/utf8"
)

// MaxBugTitle is the longest title of a bug report, in characters.
const MaxBugTitle = 200

// bugFirstStage is the first stage of the bug workflow
// (workflow.StageSpecs); a reported bug waits there in state new.
const bugFirstStage = "specs"

// CreateBug stores a bug report: a work item of type bug in its initial
// state, which the workflow engine picks up later. Title and description are
// required and the title may have at most MaxBugTitle characters.
func (s *Store) CreateBug(ctx context.Context, projectID int64, title, description string, actorID int64) (int64, error) {
	title = strings.TrimSpace(title)
	description = strings.TrimSpace(strings.ReplaceAll(description, "\r\n", "\n"))
	switch {
	case title == "":
		return 0, ValidationError("a bug report needs a title")
	case utf8.RuneCountInString(title) > MaxBugTitle:
		return 0, ValidationError("the title can have at most 200 characters")
	case description == "":
		return 0, ValidationError("a bug report needs a description")
	}
	return s.CreateWorkItem(ctx, WorkItem{ProjectID: projectID, Type: WorkBug, Title: title, DescriptionMD: description},
		bugFirstStage, actorID)
}
