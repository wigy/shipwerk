-- One execution of an agent on a project, kept for debugging and audit.
CREATE TABLE agent_runs (
    id            INTEGER PRIMARY KEY,
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    agent_id      INTEGER NOT NULL REFERENCES agents(id),
    started_by    INTEGER NOT NULL REFERENCES actors(id),
    status        TEXT    NOT NULL CHECK (status IN ('running', 'done', 'failed')),
    provider      TEXT    NOT NULL,
    model         TEXT    NOT NULL,
    request       TEXT    NOT NULL DEFAULT '', -- prompt sent (user message)
    response      TEXT    NOT NULL DEFAULT '', -- raw model reply
    error         TEXT    NOT NULL DEFAULT '',
    input_tokens  INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    started_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    finished_at   TEXT
);
CREATE INDEX agent_runs_project ON agent_runs(project_id, id);

-- Parts of the system being planned. key is a stable slug chosen by the agent.
CREATE TABLE modules (
    id          INTEGER PRIMARY KEY,
    project_id  INTEGER NOT NULL REFERENCES projects(id),
    key         TEXT    NOT NULL,
    title       TEXT    NOT NULL,
    summary     TEXT    NOT NULL DEFAULT '',
    body_md     TEXT    NOT NULL DEFAULT '',
    position    INTEGER NOT NULL DEFAULT 0,
    created_by  INTEGER NOT NULL REFERENCES actors(id),
    updated_by  INTEGER NOT NULL REFERENCES actors(id),
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (project_id, key)
);

CREATE TABLE module_relations (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects(id),
    from_module_id INTEGER NOT NULL REFERENCES modules(id) ON DELETE CASCADE,
    to_module_id   INTEGER NOT NULL REFERENCES modules(id) ON DELETE CASCADE,
    kind           TEXT    NOT NULL CHECK (kind IN ('uses', 'depends_on', 'contains', 'extends')),
    label          TEXT    NOT NULL DEFAULT '',
    created_by     INTEGER NOT NULL REFERENCES actors(id)
);

-- Questions an agent needs answered to continue planning.
CREATE TABLE planning_questions (
    id          INTEGER PRIMARY KEY,
    project_id  INTEGER NOT NULL REFERENCES projects(id),
    run_id      INTEGER NOT NULL REFERENCES agent_runs(id),
    asked_by    INTEGER NOT NULL REFERENCES actors(id),
    question    TEXT    NOT NULL,
    reason      TEXT    NOT NULL DEFAULT '',
    answer      TEXT    NOT NULL DEFAULT '',
    answered_by INTEGER REFERENCES actors(id),
    answered_at TEXT,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX planning_questions_project ON planning_questions(project_id, id);

-- The plan's output format is now fixed in code (internal/planner); the
-- editable prompt only describes how to plan. Update it unless already edited.
UPDATE agents
SET description = 'Turns a project''s vision into modules and their relations, asking questions where the vision is unclear',
    system_prompt = 'You are a software architect planning a new system. You receive the project''s vision document, the plan so far and answers to questions you asked earlier.

Break the system into modules: cohesive parts with a clear responsibility. For each module give a short title, a one-sentence summary and a full Markdown description covering its responsibilities, main interfaces, the data it owns and open points.

Describe how modules relate: which uses or depends on which, which contains which, which extends which.

Stay within what the vision says and do not invent features. When an answer from the user would change the plan, ask a question instead of guessing. Ask few, specific questions.'
WHERE key = 'vision_to_plan' AND updated_by IS NULL;
