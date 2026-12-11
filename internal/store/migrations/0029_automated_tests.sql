-- shipwerk:foreign-keys-off
-- Automated tests. Jobs get a test stage between implement and review: the
-- repository's test command (repositories.test_cmd) runs in the job's
-- worktree, as the automated_tests checkpoint says, and failures go back to
-- the coding agent (job_feedback source 'tests'). jobs is rebuilt for its
-- stage CHECK and job_feedback for its source CHECK; other tables
-- reference jobs, so the migration runs with foreign keys off (see
-- Store.apply).
ALTER TABLE repositories ADD COLUMN test_cmd TEXT NOT NULL DEFAULT ''; -- runs all automated tests, e.g. go test ./...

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
                  CHECK (stage IN ('implement', 'test', 'review', 'publish', 'ci', 'qa', 'merge', 'done')),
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
    fix_attempts  INTEGER NOT NULL DEFAULT 0,  -- automatic fix rounds after failed tests or CI
    fix_limit     INTEGER NOT NULL DEFAULT 3,
    qa_deployment INTEGER REFERENCES deployments(id), -- the deployment of the head being tested
    qa_deploy_head TEXT   NOT NULL DEFAULT '', -- head a person asked to deploy for testing
    qa_run        INTEGER REFERENCES agent_runs(id),  -- the QA agent's run on the head
    qa_rounds     INTEGER NOT NULL DEFAULT 0,  -- QA agent failures that sent the work back
    tested_head   TEXT    NOT NULL DEFAULT '', -- head the testing accepted
    test_status   TEXT    NOT NULL DEFAULT '', -- passed, or skipped (no testing)
    autotest_head TEXT    NOT NULL DEFAULT '', -- head the test step ran the test command on
    autotest_status TEXT  NOT NULL DEFAULT '', -- passed, failed, or skipped (no automated tests)
    merge_confirmed_head TEXT NOT NULL DEFAULT '', -- head a person confirmed for merging
    merge_commit  TEXT    NOT NULL DEFAULT '',
    created_by    INTEGER NOT NULL REFERENCES actors(id),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    started_at    TEXT,
    finished_at   TEXT
);

INSERT INTO jobs_new (id, project_id, spec_id, module_key, repository_id, run_id, status, stage, reason, next_check_at, attempts, spec_title, spec_body, spec_test, branch, worktree, base_commit, head_commit, commits, diffstat, summary, log, error, cost_usd, review_rounds, reviewed_head, publish_confirmed, pr_number, pr_url, pr_state, ci_head, ci_status, ci_details, ci_since, fix_attempts, fix_limit, qa_deployment, qa_deploy_head, qa_run, qa_rounds, tested_head, test_status, merge_confirmed_head, merge_commit, created_by, created_at, started_at, finished_at, autotest_head, autotest_status)
SELECT id, project_id, spec_id, module_key, repository_id, run_id, status, stage, reason, next_check_at, attempts, spec_title, spec_body, spec_test, branch, worktree, base_commit, head_commit, commits, diffstat, summary, log, error, cost_usd, review_rounds, reviewed_head, publish_confirmed, pr_number, pr_url, pr_state, ci_head, ci_status, ci_details, ci_since, fix_attempts, fix_limit, qa_deployment, qa_deploy_head, qa_run, qa_rounds, tested_head, test_status, merge_confirmed_head, merge_commit, created_by, created_at, started_at, finished_at,
    -- Jobs past implement predate automated tests.
    CASE WHEN stage NOT IN ('implement') THEN head_commit ELSE '' END,
    CASE WHEN stage NOT IN ('implement') THEN 'skipped' ELSE '' END
FROM jobs;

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
    source      TEXT    NOT NULL CHECK (source IN ('review', 'tests', 'ci', 'qa', 'human')),
    body        TEXT    NOT NULL,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    consumed_at TEXT
);
INSERT INTO job_feedback_new SELECT id, job_id, source, body, created_at, consumed_at FROM job_feedback;
DROP TABLE job_feedback;
ALTER TABLE job_feedback_new RENAME TO job_feedback;
CREATE INDEX job_feedback_job ON job_feedback (job_id, id);
