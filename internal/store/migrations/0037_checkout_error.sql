-- Shipwerk makes every repository's agent checkout (local_path) itself;
-- checkout_error is why the last attempt failed, empty after a success.
ALTER TABLE repositories ADD COLUMN checkout_error TEXT NOT NULL DEFAULT '';
