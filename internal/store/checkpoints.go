package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/wigy/shipwerk/internal/checkpoint"
)

// CheckpointSetting is a checkpoint with its effective mode.
type CheckpointSetting struct {
	checkpoint.Checkpoint
	Mode      string
	UpdatedBy string // empty while the default applies
	UpdatedAt string
}

// IsAuto reports whether work continues automatically at the checkpoint.
func (c CheckpointSetting) IsAuto() bool { return c.Mode == checkpoint.Auto }

// Checkpoint returns a checkpoint's effective setting.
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

// Checkpoints returns every checkpoint with its effective mode, in pipeline order.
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
	if _, ok := checkpoint.ByKey(key); !ok {
		return ErrNotFound
	}
	if mode != checkpoint.Human && mode != checkpoint.Auto {
		return ValidationError("mode must be human or auto")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO checkpoint_modes (key, mode, updated_by) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET mode = excluded.mode, updated_by = excluded.updated_by,
		    updated_at = `+isoNow+`
		WHERE checkpoint_modes.mode IS NOT excluded.mode`, key, mode, actorID)
	return err
}
