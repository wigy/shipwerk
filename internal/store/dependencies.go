package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Which plan relations make a module wait for another: a module is coded
// after the modules it depends on, uses or extends ("contains" doesn't
// order them).
var prerequisiteKinds = map[string]bool{"depends_on": true, "uses": true, "extends": true}

// Prerequisites returns, by module key, the modules each must wait for:
// those it depends on, uses or extends, leaving out relations in a cycle
// (they would wait for each other forever).
func Prerequisites(rels []Relation) map[string][]string {
	edges := map[string][]string{}
	for _, r := range rels {
		if prerequisiteKinds[r.Kind] && r.From != r.To && !slices.Contains(edges[r.From], r.To) {
			edges[r.From] = append(edges[r.From], r.To)
		}
	}
	reaches := func(from, to string) bool {
		seen := map[string]bool{}
		stack := []string{from}
		for len(stack) > 0 {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if n == to {
				return true
			}
			if seen[n] {
				continue
			}
			seen[n] = true
			stack = append(stack, edges[n]...)
		}
		return false
	}
	out := map[string][]string{}
	for from, tos := range edges {
		for _, to := range tos {
			if !reaches(to, from) {
				out[from] = append(out[from], to)
			}
		}
	}
	return out
}

// OrderByPrerequisites sorts module keys so that a module comes after the
// ones it waits for; otherwise (and within cycles) the given order stays.
func OrderByPrerequisites(keys []string, rels []Relation) []string {
	pre := Prerequisites(rels)
	in := map[string]bool{}
	for _, k := range keys {
		in[k] = true
	}
	var out []string
	done := map[string]bool{}
	var visit func(k string, path map[string]bool)
	visit = func(k string, path map[string]bool) {
		if done[k] || path[k] {
			return
		}
		path[k] = true
		for _, p := range pre[k] {
			if in[p] {
				visit(p, path)
			}
		}
		delete(path, k)
		done[k] = true
		out = append(out, k)
	}
	for _, k := range keys {
		visit(k, map[string]bool{})
	}
	return out
}

// stillToBuild tells whether a spec is still to be built: not rejected and not
// implemented.
func stillToBuild(sp Spec) bool { return sp.Status != SpecRejected && !sp.Implemented() }

// MaxJobsLimit is the most a project's Jobs at a time may be set to.
const MaxJobsLimit = 10

// MaxWaitingJobs is how many of a project's jobs may wait for a person before
// no more start on their own (or its Jobs at a time, if that is more), so
// unfinished changes don't pile up while nobody is there.
const MaxWaitingJobs = 5

// MaxJobs is how many of the project's jobs may be queued or running before
// no more start on their own; 0 means no limit. Jobs that wait for a person
// don't count (MaxWaitingJobs).
func (s *Store) MaxJobs(ctx context.Context, projectID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT max_jobs FROM projects WHERE id = ?`, projectID).Scan(&n)
	return n, notFound(err)
}

// SetMaxJobs sets the project's Jobs at a time (0 to MaxJobsLimit).
func (s *Store) SetMaxJobs(ctx context.Context, projectID int64, n int) error {
	if n < 0 || n > MaxJobsLimit {
		return ValidationError(fmt.Sprintf("jobs at a time must be between 0 (no limit) and %d", MaxJobsLimit))
	}
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET max_jobs = ? WHERE id = ?`, n, projectID)
	return err
}

// jobRoom tells why no more of the project's jobs may start now, or "".
func (s *Store) jobRoom(ctx context.Context, projectID int64) (string, error) {
	limit, err := s.MaxJobs(ctx, projectID)
	if err != nil || limit == 0 {
		return "", err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, status, reason FROM jobs WHERE project_id = ? AND status IN ('queued', 'running', 'waiting') ORDER BY id`, projectID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var jobs, waiting []string
	for rows.Next() {
		var id int64
		var status, reason string
		if err := rows.Scan(&id, &status, &reason); err != nil {
			return "", err
		}
		if s := fmt.Sprintf("job %d %s", id, jobState(status, reason)); status == JobWaiting {
			waiting = append(waiting, s)
		} else {
			jobs = append(jobs, s)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(waiting) >= maxWaiting(limit) {
		return fmt.Sprintf("Waits for a person: %d jobs wait for one already, and no more start until some are handled: %s.", len(waiting), strings.Join(waiting, "; ")), nil
	}
	if len(jobs) < limit {
		return "", nil
	}
	if limit == 1 {
		return fmt.Sprintf("Waits for its turn: the project codes one spec at a time, and %s.", jobs[0]), nil
	}
	return fmt.Sprintf("Waits for its turn: the project codes %d specs at a time, and %s.", limit, strings.Join(jobs, "; ")), nil
}

func maxWaiting(maxJobs int) int { return max(MaxWaitingJobs, maxJobs) }

// jobState says what an active job is doing, for messages about what
// waits for it: a job waiting for a person holds up the rest until
// someone acts, so its reason is given.
func jobState(status, reason string) string {
	switch status {
	case JobWaiting:
		if i := strings.IndexByte(reason, '\n'); i >= 0 {
			reason = reason[:i]
		}
		if reason = strings.TrimSuffix(strings.TrimSpace(reason), "."); reason != "" {
			return "waits for a person: " + reason
		}
		return "waits for a person"
	case JobRunning:
		return "is running"
	}
	return "is queued"
}

// SpecDependencies returns the specs sp depends on, in the order they
// were named.
func (s *Store) SpecDependencies(ctx context.Context, projectID, specID int64) ([]Spec, error) {
	return s.querySpecs(ctx, `JOIN spec_dependencies sd ON sd.depends_on = s.id
		WHERE s.project_id = ? AND sd.spec_id = ? ORDER BY sd.rowid`, projectID, specID)
}

// WaitsFor tells what keeps an approved spec from being coded on its own,
// or "" when nothing does: a stopped project, the project's Jobs at a time (MaxJobs), a spec it depends on that is still to be built,
// or, for a module's spec no other open spec depends on, a module it
// waits for (Prerequisites) that still has specs to build. A person may
// still start it.
func (s *Store) WaitsFor(ctx context.Context, sp Spec) (string, error) {
	if err := projectRuns(ctx, s.db, sp.ProjectID); errors.Is(err, ErrProjectStopped) {
		return "Waits for the project to be started: it is stopped.", nil
	} else if err != nil {
		return "", err
	}
	if why, err := s.jobRoom(ctx, sp.ProjectID); err != nil || why != "" {
		return why, err
	}
	deps, err := s.SpecDependencies(ctx, sp.ProjectID, sp.ID)
	if err != nil {
		return "", err
	}
	for _, d := range deps {
		if stillToBuild(d) {
			return fmt.Sprintf("Waits for spec %q (%s) to be merged: it builds on it.", d.Title, d.ModuleKey), nil
		}
	}
	if sp.WorkItemID != 0 {
		return "", nil
	}
	// Another spec still to be built needs this one merged first: the
	// plan's relations don't hold it back, or they would wait for each
	// other.
	var needed bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM spec_dependencies sd
		JOIN specs o ON o.id = sd.spec_id
		WHERE sd.depends_on = ? AND o.status != 'rejected' AND o.implemented_at IS NULL)`, sp.ID).Scan(&needed); err != nil {
		return "", err
	}
	if needed {
		return "", nil
	}
	rels, err := s.Relations(ctx, sp.ProjectID)
	if err != nil {
		return "", err
	}
	pre := Prerequisites(rels)[sp.ModuleKey]
	if len(pre) == 0 {
		return "", nil
	}
	mods, err := s.Modules(ctx, sp.ProjectID)
	if err != nil {
		return "", err
	}
	for _, key := range pre {
		i := slices.IndexFunc(mods, func(m Module) bool { return m.Key == key })
		if i < 0 || mods[i].Status == "complete" {
			continue
		}
		specs, err := s.ModuleSpecs(ctx, sp.ProjectID, key)
		if err != nil {
			return "", err
		}
		for _, o := range specs {
			if o.WorkItemID != 0 || !stillToBuild(o) {
				continue
			}
			// A spec there that waits for one of this module's own
			// specs comes after them, whatever the plan says.
			waitsForUs := false
			odeps, err := s.SpecDependencies(ctx, sp.ProjectID, o.ID)
			if err != nil {
				return "", err
			}
			for _, d := range odeps {
				waitsForUs = waitsForUs || (stillToBuild(d) && d.WorkItemID == 0 && d.ModuleKey == sp.ModuleKey)
			}
			if !waitsForUs {
				return fmt.Sprintf("Waits for module %s, which it builds on: its spec %q isn't merged yet.", mods[i].Title, o.Title), nil
			}
		}
	}
	return "", nil
}
