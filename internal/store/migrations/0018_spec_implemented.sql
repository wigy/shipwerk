-- A spec is implemented once a job carrying it merged, or a person marks
-- it so (then implemented_job is NULL). Its status stays approved.
ALTER TABLE specs ADD COLUMN implemented_at TEXT;
ALTER TABLE specs ADD COLUMN implemented_by INTEGER REFERENCES actors(id);
ALTER TABLE specs ADD COLUMN implemented_job INTEGER REFERENCES jobs(id);

UPDATE specs SET implemented_job = (
    SELECT MAX(j.id) FROM jobs j WHERE j.spec_id = specs.id AND j.status = 'done' AND j.merge_commit != '')
WHERE status = 'approved';
UPDATE specs SET
    implemented_at = (SELECT COALESCE(j.finished_at, j.created_at) FROM jobs j WHERE j.id = specs.implemented_job),
    implemented_by = (SELECT id FROM actors WHERE name = 'shipwerk')
WHERE implemented_job IS NOT NULL;
