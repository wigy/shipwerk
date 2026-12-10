-- A run can be about one module (e.g. writing its specs).
ALTER TABLE agent_runs ADD COLUMN module_id INTEGER REFERENCES modules(id) ON DELETE SET NULL;

-- Implementation plans for a module, written by the spec agent and approved
-- or rejected by a human. module_key/module_title keep the link readable if
-- re-planning removes the module.
CREATE TABLE specs (
    id            INTEGER PRIMARY KEY,
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    module_id     INTEGER REFERENCES modules(id) ON DELETE SET NULL,
    module_key    TEXT    NOT NULL,
    module_title  TEXT    NOT NULL,
    run_id        INTEGER REFERENCES agent_runs(id),
    position      INTEGER NOT NULL DEFAULT 0, -- order within the run that wrote it
    title         TEXT    NOT NULL,
    summary       TEXT    NOT NULL DEFAULT '',
    body_md       TEXT    NOT NULL DEFAULT '',
    status        TEXT    NOT NULL DEFAULT 'waiting_approval'
                  CHECK (status IN ('waiting_approval', 'approved', 'rejected')),
    decision_note TEXT    NOT NULL DEFAULT '',
    decided_by    INTEGER REFERENCES actors(id),
    decided_at    TEXT,
    created_by    INTEGER NOT NULL REFERENCES actors(id),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX specs_project_status ON specs(project_id, status, id);
CREATE INDEX specs_module ON specs(module_id);

INSERT INTO actors (name, kind) VALUES ('spec-writer', 'agent');

INSERT INTO agents (key, name, description, actor_id, provider, model, system_prompt)
SELECT 'module_to_specs',
       'Spec writer',
       'Writes one or more implementation specs for a module; they wait for human approval',
       id,
       'local-dev',
       'claude-sonnet-5-5',
       'You are a senior software engineer writing implementation specs. You receive a project''s vision, its decisions and milestones, its Git repositories, one module of its plan with the modules around it, and the specs that module already has.

Write one or more specs that together implement the module. Each spec is a separate unit of work that one pull request can deliver and a reviewer can approve on its own. Order them so that no spec depends on a later one.

Each spec covers: goal; scope (what is in and out); approach and design; affected components and data or schema changes; implementation steps; acceptance criteria that can be checked; tests.

Follow the decisions. Stay within the module and do not invent features. Do not repeat specs that already exist; learn from the notes on rejected ones. Put anything unclear under "Open questions" in the spec it affects.'
FROM actors WHERE name = 'spec-writer';
