-- The checkpoint "module_complete": a module turns complete when its last
-- spec is implemented. Whoever chose that people alone (or Shipwerk) set the
-- in progress status gets the same choice here.
INSERT INTO checkpoint_modes (key, mode, updated_by, updated_at)
SELECT 'module_complete', mode, updated_by, updated_at FROM checkpoint_modes WHERE key = 'module_in_progress';
INSERT INTO project_checkpoint_overrides (project_id, checkpoint_key, mode, actor_id, updated_at)
SELECT project_id, 'module_complete', mode, actor_id, updated_at FROM project_checkpoint_overrides WHERE checkpoint_key = 'module_in_progress';

-- Modules that already qualify (the rule of completeModule in modules.go).
UPDATE modules SET status = 'complete', updated_by = (SELECT id FROM actors WHERE name = 'shipwerk'),
       updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
WHERE status != 'complete'
  AND COALESCE((SELECT mode FROM project_checkpoint_overrides o WHERE o.project_id = modules.project_id AND o.checkpoint_key = 'module_complete'),
               (SELECT mode FROM checkpoint_modes WHERE key = 'module_complete'), 'auto') = 'auto'
  AND EXISTS (SELECT 1 FROM specs s WHERE s.project_id = modules.project_id AND s.module_key = modules.key
              AND s.work_item_id IS NULL AND s.implemented_at IS NOT NULL)
  AND NOT EXISTS (SELECT 1 FROM specs s WHERE s.project_id = modules.project_id AND s.module_key = modules.key
                  AND s.status != 'rejected' AND s.implemented_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM questions q WHERE q.project_id = modules.project_id AND q.source_kind = 'module'
                  AND q.source_ref = modules.key AND trim(q.answer) = '');
