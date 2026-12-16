package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositories(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")

	rs, err := s.Repositories(ctx, 1)
	if err != nil || len(rs) != 1 || rs[0].URL != "https://github.com/wigy/shipwerk" || rs[0].DefaultBranch != "main" {
		t.Fatalf("seed: %+v %v", rs, err)
	}

	id, err := s.AddRepository(ctx, Repository{ProjectID: 1, Name: " docs ", URL: "git@github.com:wigy/docs.git", DefaultBranch: "main"}, wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.Repository(ctx, 1, id)
	if r.Name != "docs" {
		t.Fatalf("not trimmed: %+v", r)
	}
	if _, err := s.AddRepository(ctx, Repository{ProjectID: 1, Name: "docs", URL: "https://x/y", DefaultBranch: "main"}, wigy.ID); err != ErrDuplicateName {
		t.Fatalf("duplicate: %v", err)
	}
	// Only SetCheckout changes the checkout; saving the form doesn't.
	if err := s.SetCheckout(ctx, id, "/data/docs", "no access"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateRepository(ctx, r, wigy.ID); err != nil {
		t.Fatal(err)
	}
	r, _ = s.Repository(ctx, 1, id)
	if r.LocalPath != "/data/docs" || r.CheckoutError != "no access" {
		t.Fatalf("checkout: %+v", r)
	}
	r.Name = "shipwerk"
	if err := s.UpdateRepository(ctx, r, wigy.ID); err != ErrDuplicateName {
		t.Fatalf("rename onto existing: %v", err)
	}
	if err := s.DeleteRepository(ctx, 1, id); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRepository(ctx, 1, id); err != ErrNotFound {
		t.Fatalf("double delete: %v", err)
	}
}

func TestRepositoryValidate(t *testing.T) {
	ok := []Repository{
		{Name: "a", URL: "https://github.com/a/b", DefaultBranch: "main"},
		{Name: "a.b_c-d", URL: "ssh://git@host/a.git", DefaultBranch: "release/1.0"},
		{Name: "a", URL: "git@github.com:a/b.git", DefaultBranch: "main", LocalPath: "/src/a"},
	}
	for _, r := range ok {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	home, _ := os.UserHomeDir()
	r := Repository{Name: "a", URL: "https://x/y", DefaultBranch: "main", LocalPath: "~/repos/a"}
	if err := r.Validate(); err != nil || r.LocalPath != filepath.Join(home, "repos/a") {
		t.Errorf("~ not expanded: %q %v", r.LocalPath, err)
	}
	bad := []Repository{
		{Name: "", URL: "https://x/y", DefaultBranch: "main"},
		{Name: "a b", URL: "https://x/y", DefaultBranch: "main"},
		{Name: "a", URL: "github.com/a/b", DefaultBranch: "main"},
		{Name: "a", URL: "https://x/y z", DefaultBranch: "main"},
		{Name: "a", URL: "https://x/y", DefaultBranch: "a..b"},
		{Name: "a", URL: "https://x/y", DefaultBranch: "main", LocalPath: "relative/path"},
	}
	for _, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%+v: expected error", r)
		}
	}
}
