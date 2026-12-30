package agentkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// Attach writes the files an app sent with a work item's request into the
// folder dir, which it makes anew, and returns them without their content.
// There are none, and no folder, for an item no app sent (or no item, 0).
func Attach(ctx context.Context, st *store.Store, itemID int64, dir string) ([]store.RequestFile, error) {
	if itemID == 0 {
		return nil, nil
	}
	r, err := st.AppRequest(ctx, itemID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil || len(r.Files) == 0 {
		return nil, err
	}
	if err := os.RemoveAll(dir); err != nil { // whatever the repository has there
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, f := range r.Files {
		got, err := st.AppRequestFile(ctx, itemID, f.ID)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, got.Name), got.Content, 0o644); err != nil {
			return nil, err
		}
	}
	return r.Files, nil
}

// FileList lists attachments for a prompt.
func FileList(files []store.RequestFile) string {
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "- %s (%d bytes)\n", f.Name, f.Size)
	}
	return b.String()
}
