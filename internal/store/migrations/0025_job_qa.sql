-- shipwerk:foreign-keys-off
-- Jobs get a qa stage between ci and merge: the job's head is deployed to
-- the test server and tested by a person or the QA agent, as the
-- manual_testing checkpoint says. jobs is rebuilt for its stage CHECK, and
-- job_feedback for its source CHECK; other tables reference jobs, so the
-- migration runs with foreign keys off (see Store.apply).
CREATE TABLE jobs_new (
    id            INTEGER PRIMARY KEY,
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    spec_id       INTEGER NOT NULL REFERENCES specs(id),
    module_key    TEXT    NOT NULL,
    repository_id INTEGER REFERENCES repositories(id) ON DELETE SET NULL,
    run_id        INTEGER REFERENCES agent_runs(id), -- latest agent run
    status        TEXT    NOT NULL DEFAULT 'queued'
                  CHECK (status IN ('queued', 'running', 'waiting', 'done', 'failed', 'cancelled')),
    stage         TEXT    NOT NULL DEFAULT 'implement'
                  CHECK (stage IN ('implement', 'review', 'publish', 'ci', 'qa', 'merge', 'done')),
    reason        TEXT    NOT NULL DEFAULT '', -- why it waits, or what it waits for
    next_check_at TEXT,                        -- a queued job is due then (NULL: now)
    attempts      INTEGER NOT NULL DEFAULT 0,  -- transient failures in the current stage
    spec_title    TEXT    NOT NULL DEFAULT '', -- snapshot taken when the job was created
    spec_body     TEXT    NOT NULL DEFAULT '',
    spec_test     TEXT    NOT NULL DEFAULT '', -- the spec's manual testing section, also a snapshot
    branch        TEXT    NOT NULL DEFAULT '',
    worktree      TEXT    NOT NULL DEFAULT '',
    base_commit   TEXT    NOT NULL DEFAULT '',
    head_commit   TEXT    NOT NULL DEFAULT '',
    commits       INTEGER NOT NULL DEFAULT 0,
    diffstat      TEXT    NOT NULL DEFAULT '',
    summary       TEXT    NOT NULL DEFAULT '', -- the coding agent's latest final message
    log           TEXT    NOT NULL DEFAULT '', -- readable progress, appended while running
    error         TEXT    NOT NULL DEFAULT '',
    cost_usd      REAL    NOT NULL DEFAULT 0,  -- all agent runs of the job
    review_rounds INTEGER NOT NULL DEFAULT 0,  -- reviews that sent the work back
    reviewed_head TEXT    NOT NULL DEFAULT '', -- head commit the review accepted
    publish_confirmed INTEGER NOT NULL DEFAULT 0,
    pr_number     INTEGER NOT NULL DEFAULT 0,
    pr_url        TEXT    NOT NULL DEFAULT '',
    pr_state      TEXT    NOT NULL DEFAULT '',
    ci_head       TEXT    NOT NULL DEFAULT '', -- commit the CI result is about
    ci_status     TEXT    NOT NULL DEFAULT '', -- pending, passed, failed, skipped
    ci_details    TEXT    NOT NULL DEFAULT '',
    ci_since      TEXT,                        -- when CI started waiting for ci_head
    fix_attempts  INTEGER NOT NULL DEFAULT 0,  -- automatic CI fix rounds
    fix_limit     INTEGER NOT NULL DEFAULT 3,
    qa_deployment INTEGER REFERENCES deployments(id), -- the deployment of the head being tested
    qa_deploy_head TEXT   NOT NULL DEFAULT '', -- head a person asked to deploy for testing
    qa_run        INTEGER REFERENCES agent_runs(id),  -- the QA agent's run on the head
    qa_rounds     INTEGER NOT NULL DEFAULT 0,  -- QA agent failures that sent the work back
    tested_head   TEXT    NOT NULL DEFAULT '', -- head the testing accepted
    test_status   TEXT    NOT NULL DEFAULT '', -- passed, or skipped (no testing)
    merge_confirmed_head TEXT NOT NULL DEFAULT '', -- head a person confirmed for merging
    merge_commit  TEXT    NOT NULL DEFAULT '',
    created_by    INTEGER NOT NULL REFERENCES actors(id),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    started_at    TEXT,
    finished_at   TEXT
);

INSERT INTO jobs_new (id, project_id, spec_id, module_key, repository_id, run_id, status, stage, reason,
    next_check_at, attempts, spec_title, spec_body, spec_test, branch, worktree, base_commit, head_commit,
    commits, diffstat, summary, log, error, cost_usd, review_rounds, reviewed_head, publish_confirmed,
    pr_number, pr_url, pr_state, ci_head, ci_status, ci_details, ci_since, fix_attempts, fix_limit,
    tested_head, test_status, merge_confirmed_head, merge_commit, created_by, created_at, started_at, finished_at)
SELECT j.id, j.project_id, j.spec_id, j.module_key, j.repository_id, j.run_id, j.status, j.stage, j.reason,
    j.next_check_at, j.attempts, j.spec_title, j.spec_body, COALESCE(s.test_md, ''), j.branch, j.worktree,
    j.base_commit, j.head_commit, j.commits, j.diffstat, j.summary, j.log, j.error, j.cost_usd, j.review_rounds,
    j.reviewed_head, j.publish_confirmed, j.pr_number, j.pr_url, j.pr_state, j.ci_head, j.ci_status, j.ci_details,
    j.ci_since, j.fix_attempts, j.fix_limit,
    -- Jobs already past CI (merging or merged) predate testing in jobs.
    CASE WHEN j.stage IN ('merge', 'done') THEN j.head_commit ELSE '' END,
    CASE WHEN j.stage IN ('merge', 'done') THEN 'skipped' ELSE '' END,
    j.merge_confirmed_head, j.merge_commit, j.created_by, j.created_at, j.started_at, j.finished_at
FROM jobs j LEFT JOIN specs s ON s.id = j.spec_id;

DROP TABLE jobs;
ALTER TABLE jobs_new RENAME TO jobs;
CREATE UNIQUE INDEX jobs_one_active_per_module ON jobs (project_id, module_key)
    WHERE status IN ('queued', 'running', 'waiting');
CREATE INDEX jobs_spec ON jobs (spec_id);
CREATE INDEX jobs_due ON jobs (status, next_check_at);
CREATE INDEX jobs_stage ON jobs (project_id, stage);

CREATE TABLE job_feedback_new (
    id          INTEGER PRIMARY KEY,
    job_id      INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    source      TEXT    NOT NULL CHECK (source IN ('review', 'ci', 'qa', 'human')),
    body        TEXT    NOT NULL,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    consumed_at TEXT
);
INSERT INTO job_feedback_new SELECT id, job_id, source, body, created_at, consumed_at FROM job_feedback;
DROP TABLE job_feedback;
ALTER TABLE job_feedback_new RENAME TO job_feedback;
CREATE INDEX job_feedback_job ON job_feedback (job_id, id);

-- Test results of a job's heads: a person's accept or decline (with a
-- comment) or the QA agent's verdict. Append-only.
CREATE TABLE job_tests (
    id            INTEGER PRIMARY KEY,
    job_id        INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    head          TEXT    NOT NULL,
    passed        INTEGER NOT NULL,
    comment       TEXT    NOT NULL DEFAULT '',
    deployment_id INTEGER REFERENCES deployments(id),
    run_id        INTEGER REFERENCES agent_runs(id), -- the QA agent's run, if it tested
    actor_id      INTEGER NOT NULL REFERENCES actors(id),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX job_tests_job ON job_tests (job_id, id);

-- A deployment made to test a job.
ALTER TABLE deployments ADD COLUMN job_id INTEGER REFERENCES jobs(id);
