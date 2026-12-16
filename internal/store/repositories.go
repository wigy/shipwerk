package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Repository is a Git repository holding (part of) a project's code.
type Repository struct {
	ID            int64
	ProjectID     int64
	Name          string
	URL           string
	DefaultBranch string
	LocalPath     string // the agent checkout, made by internal/checkout
	CheckoutError string // why making it failed last, if it did
	TestCmd       string // runs all automated tests in a checkout, e.g. go test ./...
	UpdatedBy     string
	UpdatedAt     string
}

var (
	ErrDuplicateName = errors.New("another repository of this project has that name")
	repoName         = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// https://host/path, ssh://..., git://..., file://... or scp-like git@host:path.
	repoURL    = regexp.MustCompile(`^((https?|ssh|git|file)://\S+|[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:\S+)$`)
	branchName = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

// ValidationError is a problem with user input.
type ValidationError string

func (e ValidationError) Error() string { return string(e) }

// Validate checks and normalizes the editable fields.
func (r *Repository) Validate() error {
	r.Name = strings.TrimSpace(r.Name)
	r.URL = strings.TrimSpace(r.URL)
	r.DefaultBranch = strings.TrimSpace(r.DefaultBranch)
	r.LocalPath = strings.TrimSpace(r.LocalPath)
	r.TestCmd = strings.TrimSpace(r.TestCmd)
	if rest, ok := strings.CutPrefix(r.LocalPath, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			r.LocalPath = filepath.Join(home, rest)
		}
	}
	switch {
	case !repoName.MatchString(r.Name):
		return ValidationError("name: use letters, digits, '.', '_' or '-'")
	case !repoURL.MatchString(r.URL):
		return ValidationError("URL: expected https://…, ssh://… or git@host:path")
	case !branchName.MatchString(r.DefaultBranch) || strings.Contains(r.DefaultBranch, ".."):
		return ValidationError("default branch: not a valid branch name")
	case r.LocalPath != "" && !filepath.IsAbs(r.LocalPath):
		return ValidationError("agent checkout: must be an absolute path or start with ~/")
	case strings.ContainsAny(r.TestCmd, "\n\r\x00"):
		return ValidationError("test command: one line")
	}
	if r.LocalPath != "" {
		r.LocalPath = filepath.Clean(r.LocalPath)
	}
	return nil
}

const repoColumns = `r.id, r.project_id, r.name, r.url, r.default_branch, r.local_path, r.checkout_error, r.test_cmd, a.name, r.updated_at
	FROM repositories r JOIN actors a ON a.id = r.updated_by`

func scanRepo(row interface{ Scan(...any) error }) (Repository, error) {
	var r Repository
	err := row.Scan(&r.ID, &r.ProjectID, &r.Name, &r.URL, &r.DefaultBranch, &r.LocalPath, &r.CheckoutError, &r.TestCmd, &r.UpdatedBy, &r.UpdatedAt)
	return r, err
}

func (s *Store) Repositories(ctx context.Context, projectID int64) ([]Repository, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+repoColumns+` WHERE r.project_id = ? ORDER BY r.position, r.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Repository
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Repository(ctx context.Context, projectID, id int64) (Repository, error) {
	r, err := scanRepo(s.db.QueryRowContext(ctx, `SELECT `+repoColumns+` WHERE r.project_id = ? AND r.id = ?`, projectID, id))
	return r, notFound(err)
}

// AddRepository validates r and appends it to the project's repositories.
func (s *Store) AddRepository(ctx context.Context, r Repository, actorID int64) (int64, error) {
	if err := r.Validate(); err != nil {
		return 0, err
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO repositories (project_id, position, name, url, default_branch, local_path, test_cmd, created_by, updated_by)
		VALUES (?, (SELECT COALESCE(MAX(position), 0) + 1 FROM repositories WHERE project_id = ?), ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`,
		r.ProjectID, r.ProjectID, r.Name, r.URL, r.DefaultBranch, r.LocalPath, r.TestCmd, actorID, actorID).Scan(&id)
	return id, uniqueErr(err)
}

// UpdateRepository validates and saves r, except its checkout (see
// SetCheckout). An unchanged save is a no-op.
func (s *Store) UpdateRepository(ctx context.Context, r Repository, actorID int64) error {
	if err := r.Validate(); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, fmt.Sprintf(`
		UPDATE repositories SET name = ?, url = ?, default_branch = ?, test_cmd = ?,
		       updated_by = ?, updated_at = %s
		WHERE project_id = ? AND id = ?
		  AND (name, url, default_branch, test_cmd) IS NOT (?, ?, ?, ?)`, isoNow),
		r.Name, r.URL, r.DefaultBranch, r.TestCmd, actorID, r.ProjectID, r.ID,
		r.Name, r.URL, r.DefaultBranch, r.TestCmd)
	if err != nil {
		return uniqueErr(err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	_, err = s.Repository(ctx, r.ProjectID, r.ID) // unchanged, or missing?
	return err
}

// SetCheckout records where a repository's agent checkout is and why making
// it failed, if it did.
func (s *Store) SetCheckout(ctx context.Context, id int64, path, problem string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE repositories SET local_path = ?, checkout_error = ? WHERE id = ?`, path, problem, id)
	return err
}

// SetMissingTestCmd sets the repository's test command if it has none, and
// reports whether it did: a command someone chose is never replaced.
func (s *Store) SetMissingTestCmd(ctx context.Context, projectID, id int64, cmd string, actorID int64) (bool, error) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || strings.ContainsAny(cmd, "\n\r\x00") {
		return false, ValidationError("test command: one line")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE repositories SET test_cmd = ?, updated_by = ?, updated_at = `+isoNow+`
		WHERE id = ? AND project_id = ? AND test_cmd = ''`, cmd, actorID, id, projectID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) DeleteRepository(ctx context.Context, projectID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM repositories WHERE project_id = ? AND id = ?`, projectID, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

func uniqueErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: repositories.project_id, repositories.name") {
		return ErrDuplicateName
	}
	return err
}
