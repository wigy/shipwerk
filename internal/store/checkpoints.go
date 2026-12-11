package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/wigy/shipwerk/internal/checkpoint"
)

// CheckpointSetting is a checkpoint with its global mode, which every project
// without an override of its own inherits.
type CheckpointSetting struct {
	checkpoint.Checkpoint
	Mode      string
	UpdatedBy string // empty while the default applies
	UpdatedAt string
}

// IsAuto reports whether work continues automatically at the checkpoint.
func (c CheckpointSetting) IsAuto() bool { return c.Mode == checkpoint.Auto }

// Checkpoint returns a checkpoint's global setting. Code acting for a project
// uses ProjectCheckpoint instead.
func (s *Store) Checkpoint(ctx context.Context, key string) (CheckpointSetting, error) {
	c, ok := checkpoint.ByKey(key)
	if !ok {
		return CheckpointSetting{}, ErrNotFound
	}
	out := CheckpointSetting{Checkpoint: c, Mode: c.Default}
	err := s.db.QueryRowContext(ctx, `
		SELECT m.mode, a.name, m.updated_at
		FROM checkpoint_modes m JOIN actors a ON a.id = m.updated_by
		WHERE m.key = ?`, key).Scan(&out.Mode, &out.UpdatedBy, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return out, err
}

// Checkpoints returns every checkpoint with its global mode, in pipeline order.
func (s *Store) Checkpoints(ctx context.Context) ([]CheckpointSetting, error) {
	out := make([]CheckpointSetting, 0, len(checkpoint.All))
	for _, c := range checkpoint.All {
		cs, err := s.Checkpoint(ctx, c.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, nil
}

// SetCheckpoint chooses a checkpoint's mode. An unchanged choice is a no-op.
func (s *Store) SetCheckpoint(ctx context.Context, key, mode string, actorID int64) error {
	if err := validateCheckpointMode(key, mode); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO checkpoint_modes (key, mode, updated_by) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET mode = excluded.mode, updated_by = excluded.updated_by,
		    updated_at = `+isoNow+`
		WHERE checkpoint_modes.mode IS NOT excluded.mode`, key, mode, actorID)
	return err
}

// validateCheckpointMode checks a mode chosen for a checkpoint, globally or
// for one project.
func validateCheckpointMode(key, mode string) error {
	c, ok := checkpoint.ByKey(key)
	if !ok {
		return ErrNotFound
	}
	if !c.Allows(mode) {
		var names []string
		for _, o := range c.Modes() {
			names = append(names, o.Value)
		}
		return ValidationError("mode must be one of " + strings.Join(names, ", "))
	}
	return nil
}

// CheckpointOverride is a mode a project chose for one checkpoint.
type CheckpointOverride struct {
	Key       string
	Mode      string
	UpdatedBy string
	UpdatedAt string
}

// ProjectCheckpointSetting is a checkpoint as it applies to one project.
type ProjectCheckpointSetting struct {
	checkpoint.Checkpoint
	Mode       string // effective: the project's override, else GlobalMode
	GlobalMode string // what the project would inherit
	Overridden bool
	UpdatedBy  string // who set the override; empty while inherited
	UpdatedAt  string
}

// IsAuto reports whether the project's work continues automatically at the
// checkpoint.
func (c ProjectCheckpointSetting) IsAuto() bool { return c.Mode == checkpoint.Auto }

// ProjectCheckpoint returns a checkpoint's effective setting for a project.
// Callers read it when they reach the checkpoint rather than keeping it.
func (s *Store) ProjectCheckpoint(ctx context.Context, projectID int64, key string) (ProjectCheckpointSetting, error) {
	global, err := s.Checkpoint(ctx, key)
	if err != nil {
		return ProjectCheckpointSetting{}, err
	}
	out := ProjectCheckpointSetting{Checkpoint: global.Checkpoint, Mode: global.Mode, GlobalMode: global.Mode}
	err = s.db.QueryRowContext(ctx, `
		SELECT o.mode, a.name, o.updated_at
		FROM project_checkpoint_overrides o JOIN actors a ON a.id = o.actor_id
		WHERE o.project_id = ? AND o.checkpoint_key = ?`, projectID, key).
		Scan(&out.Mode, &out.UpdatedBy, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	out.Overridden = err == nil
	return out, err
}

// ProjectCheckpoints returns every checkpoint as it applies to a project, in
// pipeline order.
func (s *Store) ProjectCheckpoints(ctx context.Context, projectID int64) ([]ProjectCheckpointSetting, error) {
	out := make([]ProjectCheckpointSetting, 0, len(checkpoint.All))
	for _, c := range checkpoint.All {
		cs, err := s.ProjectCheckpoint(ctx, projectID, c.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, nil
}

// ProjectCheckpointOverrides lists a project's overrides, by checkpoint key.
func (s *Store) ProjectCheckpointOverrides(ctx context.Context, projectID int64) ([]CheckpointOverride, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT o.checkpoint_key, o.mode, a.name, o.updated_at
		FROM project_checkpoint_overrides o JOIN actors a ON a.id = o.actor_id
		WHERE o.project_id = ? ORDER BY o.checkpoint_key`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CheckpointOverride
	for rows.Next() {
		var o CheckpointOverride
		if err := rows.Scan(&o.Key, &o.Mode, &o.UpdatedBy, &o.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SetProjectCheckpoint overrides a checkpoint's mode for one project, also
// when the mode equals the global one. An unchanged override is a no-op.
func (s *Store) SetProjectCheckpoint(ctx context.Context, projectID int64, key, mode string, actorID int64) error {
	if err := validateCheckpointMode(key, mode); err != nil {
		return err
	}
	if _, err := s.Project(ctx, projectID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO project_checkpoint_overrides (project_id, checkpoint_key, mode, actor_id) VALUES (?, ?, ?, ?)
		ON CONFLICT (project_id, checkpoint_key) DO UPDATE SET mode = excluded.mode, actor_id = excluded.actor_id,
		    updated_at = `+isoNow+`
		WHERE project_checkpoint_overrides.mode IS NOT excluded.mode`, projectID, key, mode, actorID)
	return err
}

// ClearProjectCheckpoint removes a project's override, so it inherits the
// global mode again. Clearing without an override is a no-op.
func (s *Store) ClearProjectCheckpoint(ctx context.Context, projectID int64, key string) error {
	if _, ok := checkpoint.ByKey(key); !ok {
		return ErrNotFound
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM project_checkpoint_overrides WHERE project_id = ? AND checkpoint_key = ?`, projectID, key)
	return err
}

// ApplyCheckpointPreset sets each of the preset's checkpoints for the
// project, in one transaction.
func (s *Store) ApplyCheckpointPreset(ctx context.Context, projectID int64, presetKey string, actorID int64) error {
	p, ok := checkpoint.PresetByKey(presetKey)
	if !ok {
		return ValidationError("choose one of the levels")
	}
	if _, err := s.Project(ctx, projectID); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, mode := range p.Modes {
		if err := validateCheckpointMode(key, mode); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO project_checkpoint_overrides (project_id, checkpoint_key, mode, actor_id) VALUES (?, ?, ?, ?)
			ON CONFLICT (project_id, checkpoint_key) DO UPDATE SET mode = excluded.mode, actor_id = excluded.actor_id,
			    updated_at = `+isoNow+`
			WHERE project_checkpoint_overrides.mode IS NOT excluded.mode`, projectID, key, mode, actorID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProjectPreset names the preset the project's checkpoints match, or "".
func (s *Store) ProjectPreset(ctx context.Context, projectID int64) (string, error) {
	cps, err := s.ProjectCheckpoints(ctx, projectID)
	if err != nil {
		return "", err
	}
	mode := map[string]string{}
	for _, c := range cps {
		mode[c.Key] = c.Mode
	}
next:
	for _, p := range checkpoint.Presets {
		for key, m := range p.Modes {
			if mode[key] != m {
				continue next
			}
		}
		return p.Key, nil
	}
	return "", nil
}
