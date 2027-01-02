-- A QA Runner runs several deployments side by side: one is tested, and one
-- is kept for a person to whom the QA agent left a change. for_person says
-- which this is: 0 tested, 1 kept by Shipwerk, 2 a person pressed Deploy.
ALTER TABLE deployments ADD COLUMN for_person INTEGER NOT NULL DEFAULT 0;
-- Since when the head waits for a person (qa_person_head).
ALTER TABLE jobs ADD COLUMN qa_person_since TEXT NOT NULL DEFAULT '';

-- A deployment that ended wrote over what the QA agent had found: take it
-- back from the history.
UPDATE jobs SET reason = COALESCE((SELECT e.message FROM job_events e
        WHERE e.job_id = jobs.id AND e.stage = 'qa' AND e.kind = 'wait' ORDER BY e.id DESC LIMIT 1), reason)
    WHERE status = 'waiting' AND stage = 'qa' AND asks = 0 AND reason LIKE 'The test deployment runs no more%';
UPDATE deployments SET for_person = 1 WHERE runner_api != '' AND ended = '' AND status = 'done'
    AND EXISTS (SELECT 1 FROM jobs j WHERE j.qa_deployment = deployments.id AND j.status = 'waiting' AND j.stage = 'qa'
        AND j.qa_person_head != '' AND j.qa_person_head = j.head_commit);
