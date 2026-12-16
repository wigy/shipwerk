-- Releases also ship specs built without a work item: the jobs that merged
-- them. Jobs merged before an earlier release went out with it.
CREATE TABLE release_jobs (
    release_id INTEGER NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    job_id     INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    PRIMARY KEY (release_id, job_id)
);
CREATE INDEX release_jobs_job ON release_jobs (job_id);

INSERT INTO release_jobs (release_id, job_id)
SELECT (SELECT MIN(r.id) FROM releases r WHERE r.project_id = j.project_id AND r.created_at >= j.finished_at), j.id
FROM jobs j JOIN specs s ON s.id = j.spec_id
WHERE j.status = 'done' AND j.merge_commit != '' AND s.work_item_id IS NULL
  AND EXISTS (SELECT 1 FROM releases r WHERE r.project_id = j.project_id AND r.created_at >= j.finished_at);
