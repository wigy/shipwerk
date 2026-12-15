-- Merge conflicts and comments on pull requests go to the coding agent as
-- feedback (sources 'conflict' and 'pr'); job_feedback is rebuilt for its
-- source CHECK.
CREATE TABLE job_feedback_new (
    id          INTEGER PRIMARY KEY,
    job_id      INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    source      TEXT    NOT NULL CHECK (source IN ('review', 'tests', 'ci', 'qa', 'conflict', 'pr', 'human')),
    body        TEXT    NOT NULL,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    consumed_at TEXT
);
INSERT INTO job_feedback_new SELECT id, job_id, source, body, created_at, consumed_at FROM job_feedback;
DROP TABLE job_feedback;
ALTER TABLE job_feedback_new RENAME TO job_feedback;
CREATE INDEX job_feedback_job ON job_feedback (job_id, id);

-- Conflicts given to the coding agent since a person last retried the merge.
ALTER TABLE jobs ADD COLUMN conflict_rounds INTEGER NOT NULL DEFAULT 0;

-- The comments on a job's pull request that were handled already: given to
-- the coding agent, or ignored as their author can't write to the
-- repository. kind tells GitHub's separate id sequences apart.
CREATE TABLE job_pr_comments (
    job_id     INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    kind       TEXT    NOT NULL CHECK (kind IN ('issue', 'review', 'line')),
    comment_id INTEGER NOT NULL,
    author     TEXT    NOT NULL,
    accepted   INTEGER NOT NULL,
    seen_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (job_id, kind, comment_id)
);
