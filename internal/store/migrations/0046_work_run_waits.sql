-- What an active run of a work item's stage waits for: '' (it is at work),
-- 'turn' (other work comes first) or 'person' (someone must act).
ALTER TABLE work_item_runs ADD COLUMN waits TEXT NOT NULL DEFAULT '';
