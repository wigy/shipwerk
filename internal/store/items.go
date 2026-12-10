package store

import (
	"context"
	"fmt"
	"slices"
)

// ItemKind describes a list of titled, ordered Markdown items with a status
// that belong to a project. Milestones and decisions are both items.
type ItemKind struct {
	Key           string   // URL segment, e.g. "milestones"
	table         string   // fixed table name, never user input
	Singular      string   // "milestone"
	Plural        string   // "Milestones"
	Statuses      []string // allowed status values, in display order
	DefaultStatus string
	BodyLabel     string // what the Markdown body holds
}

var (
	Milestones = ItemKind{Key: "milestones", table: "milestones", Singular: "milestone", Plural: "Milestones",
		Statuses: []string{"planned", "in_progress", "done"}, DefaultStatus: "planned",
		BodyLabel: "Goal, scope and exit criteria"}
	Decisions = ItemKind{Key: "decisions", table: "decisions", Singular: "decision", Plural: "Decisions",
		Statuses: []string{"proposed", "accepted", "superseded"}, DefaultStatus: "accepted",
		BodyLabel: "Context and rationale"}
)

// ItemKinds lists every kind, for routing.
var ItemKinds = []ItemKind{Milestones, Decisions}

func ItemKindByKey(key string) (ItemKind, bool) {
	for _, k := range ItemKinds {
		if k.Key == key {
			return k, true
		}
	}
	return ItemKind{}, false
}

func (k ItemKind) ValidStatus(s string) bool { return slices.Contains(k.Statuses, s) }

type Item struct {
	ID        int64
	ProjectID int64
	Position  int
	Title     string
	Status    string
	BodyMD    string
	CreatedBy string
	UpdatedBy string
	UpdatedAt string
}

const itemColumns = `i.id, i.project_id, i.position, i.title, i.status, i.body_md, c.name, u.name, i.updated_at`

func (k ItemKind) from() string {
	return fmt.Sprintf(`FROM %s i JOIN actors c ON c.id = i.created_by JOIN actors u ON u.id = i.updated_by`, k.table)
}

func scanItem(row interface{ Scan(...any) error }) (Item, error) {
	var it Item
	err := row.Scan(&it.ID, &it.ProjectID, &it.Position, &it.Title, &it.Status, &it.BodyMD,
		&it.CreatedBy, &it.UpdatedBy, &it.UpdatedAt)
	return it, err
}

func (s *Store) Items(ctx context.Context, k ItemKind, projectID int64) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+itemColumns+` `+k.from()+` WHERE i.project_id = ? ORDER BY i.position, i.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) Item(ctx context.Context, k ItemKind, projectID, id int64) (Item, error) {
	it, err := scanItem(s.db.QueryRowContext(ctx,
		`SELECT `+itemColumns+` `+k.from()+` WHERE i.project_id = ? AND i.id = ?`, projectID, id))
	return it, notFound(err)
}

// CreateItem appends a new item at the end of the project's list.
func (s *Store) CreateItem(ctx context.Context, k ItemKind, projectID int64, title string, actorID int64) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, fmt.Sprintf(`
		INSERT INTO %[1]s (project_id, position, title, status, created_by, updated_by)
		VALUES (?, (SELECT COALESCE(MAX(position), 0) + 1 FROM %[1]s WHERE project_id = ?), ?, ?, ?, ?)
		RETURNING id`, k.table),
		projectID, projectID, title, k.DefaultStatus, actorID, actorID).Scan(&id)
	return id, err
}

// UpdateItem saves title, status and body. Saving unchanged values is a no-op,
// so autosave doesn't touch updated_by/updated_at.
func (s *Store) UpdateItem(ctx context.Context, k ItemKind, projectID, id int64, title, status, body string, actorID int64) error {
	if !k.ValidStatus(status) {
		return fmt.Errorf("invalid %s status %q", k.Singular, status)
	}
	res, err := s.db.ExecContext(ctx, fmt.Sprintf(`
		UPDATE %s SET title = ?, status = ?, body_md = ?, updated_by = ?, updated_at = %s
		WHERE project_id = ? AND id = ? AND (title, status, body_md) IS NOT (?, ?, ?)`, k.table, isoNow),
		title, status, body, actorID, projectID, id, title, status, body)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	_, err = s.Item(ctx, k, projectID, id) // unchanged, or missing?
	return err
}

func (s *Store) DeleteItem(ctx context.Context, k ItemKind, projectID, id int64) error {
	res, err := s.db.ExecContext(ctx,
		fmt.Sprintf(`DELETE FROM %s WHERE project_id = ? AND id = ?`, k.table), projectID, id)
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
