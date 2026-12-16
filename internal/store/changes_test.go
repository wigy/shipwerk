package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestChanges(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	other, err := Open(ctx, filepath.Join(t.TempDir(), "other.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	n, o := st.Changes(), other.Changes()
	if _, err := st.Projects(ctx); err != nil {
		t.Fatal(err)
	}
	if st.Changes() != n {
		t.Error("reading counted as a change")
	}
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	if st.Changes() == n {
		t.Error("a write wasn't counted")
	}
	if other.Changes() != o {
		t.Error("a write to one database counted in another")
	}

	n = st.Changes()
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE projects SET name = 'x'"); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if st.Changes() != n {
		t.Error("a write rolled back was counted")
	}
	st.Touch()
	if st.Changes() != n+1 {
		t.Error("Touch wasn't counted")
	}
}
