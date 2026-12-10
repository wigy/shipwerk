-- Work items: features and bugs that a workflow carries from specs to
-- release. Their stage and state change only through the workflow's
-- transitions, each recorded in work_item_transitions; every write bumps
-- version, and writers pass the version they saw.
CREATE TABLE work_items (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects(id),
    type           TEXT    NOT NULL CHECK (type IN ('feature', 'bug')),
    title          TEXT    NOT NULL,
    description_md TEXT    NOT NULL DEFAULT '',
    module_id      INTEGER REFERENCES modules(id) ON DELETE SET NULL,
    stage          TEXT    NOT NULL,
    state          TEXT    NOT NULL DEFAULT 'new'
                   CHECK (state IN ('new', 'ready', 'running', 'waiting_approval', 'failed', 'done', 'cancelled')),
    paused         INTEGER NOT NULL DEFAULT 0,
    message        TEXT    NOT NULL DEFAULT '', -- the latest word from the current stage
    version        INTEGER NOT NULL DEFAULT 1,
    created_by     INTEGER NOT NULL REFERENCES actors(id),
    created_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX work_items_project ON work_items (project_id, state);

-- Append-only history of a work item's transitions.
CREATE TABLE work_item_transitions (
    id           INTEGER PRIMARY KEY,
    work_item_id INTEGER NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    event        TEXT    NOT NULL,
    from_stage   TEXT    NOT NULL,
    from_state   TEXT    NOT NULL,
    to_stage     TEXT    NOT NULL,
    to_state     TEXT    NOT NULL,
    actor_id     INTEGER NOT NULL REFERENCES actors(id),
    comment      TEXT    NOT NULL DEFAULT '',
    created_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX work_item_transitions_item ON work_item_transitions (work_item_id, id);

-- One execution of a stage for a work item. external_ref is the stage
-- handler's handle on its work (e.g. an agent run id).
CREATE TABLE work_item_runs (
    id           INTEGER PRIMARY KEY,
    work_item_id INTEGER NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    stage        TEXT    NOT NULL,
    attempt      INTEGER NOT NULL,
    status       TEXT    NOT NULL DEFAULT 'active'
                 CHECK (status IN ('active', 'succeeded', 'failed', 'returned', 'cancelled')),
    external_ref TEXT    NOT NULL DEFAULT '',
    message      TEXT    NOT NULL DEFAULT '',
    started_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    finished_at  TEXT
);
CREATE UNIQUE INDEX work_item_runs_one_active ON work_item_runs (work_item_id) WHERE status = 'active';

-- Specs written for a work item.
ALTER TABLE specs ADD COLUMN work_item_id INTEGER REFERENCES work_items(id);
CREATE INDEX specs_work_item ON specs (work_item_id);

-- The coding job a coding-stage run started for each spec.
CREATE TABLE work_item_coding_jobs (
    run_id  INTEGER NOT NULL REFERENCES work_item_runs(id) ON DELETE CASCADE,
    spec_id INTEGER NOT NULL REFERENCES specs(id),
    job_id  INTEGER NOT NULL REFERENCES jobs(id),
    PRIMARY KEY (run_id, spec_id)
);
