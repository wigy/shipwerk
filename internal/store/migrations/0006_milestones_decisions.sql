-- The vision document is for humans. Milestones and decisions are structured
-- data of their own, so agents and the UI can work with them directly.
CREATE TABLE milestones (
    id         INTEGER PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    position   INTEGER NOT NULL DEFAULT 0,
    title      TEXT    NOT NULL,
    status     TEXT    NOT NULL DEFAULT 'planned' CHECK (status IN ('planned', 'in_progress', 'done')),
    body_md    TEXT    NOT NULL DEFAULT '',
    created_by INTEGER NOT NULL REFERENCES actors(id),
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX milestones_project ON milestones(project_id, position);

CREATE TABLE decisions (
    id         INTEGER PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    position   INTEGER NOT NULL DEFAULT 0,
    title      TEXT    NOT NULL,
    status     TEXT    NOT NULL DEFAULT 'accepted' CHECK (status IN ('proposed', 'accepted', 'superseded')),
    body_md    TEXT    NOT NULL DEFAULT '', -- context and rationale
    created_by INTEGER NOT NULL REFERENCES actors(id),
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX decisions_project ON decisions(project_id, position);

-- Shipwerk's own milestones and decisions so far, made by its human user.
INSERT INTO milestones (project_id, position, title, status, body_md, created_by, updated_by)
SELECT p.id, 1, 'Markdown planning foundation', 'done',
'- Database (SQLite)
- Web UI for entering and editing free-form Markdown, stored in the database, with autosave and revision history
- A single sample user without login; all input is marked as coming from that user
- Projects, with documents attached per context (starting with "vision")', a.id, a.id
FROM projects p, actors a WHERE p.name = 'Shipwerk' AND a.name = 'wigy';

INSERT INTO milestones (project_id, position, title, status, body_md, created_by, updated_by)
SELECT p.id, 2, 'Agents and planning', 'in_progress',
'- Settings screen for configuring agents for all projects
- Planner agent that turns the vision into modules and their relations, shown as a UML-like diagram
- The agent asks questions, answered in the planning page
- Milestones are not planned by the agent yet', a.id, a.id
FROM projects p, actors a WHERE p.name = 'Shipwerk' AND a.name = 'wigy';

INSERT INTO decisions (project_id, position, title, body_md, created_by, updated_by)
SELECT p.id, d.position, d.title, d.body, a.id, a.id
FROM projects p, actors a, (
    SELECT 1 AS position, 'Written in Go' AS title,
           'A single self-contained binary with a server-rendered web UI. Chosen over TypeScript and Python.' AS body
    UNION ALL SELECT 2, 'SQLite database',
           'No separate database server. Pure Go driver, so no cgo.'
    UNION ALL SELECT 3, 'Agents use the Anthropic Messages API',
           'The provider is configurable per agent. The first provider is "Local development", which serves the same API locally by running the Claude CLI in an isolated directory, so real APIs can be swapped in without changing agents.'
    UNION ALL SELECT 4, 'Every input is attributed to an actor',
           'An actor is a human or an agent. There is no login yet: a single user, and everything they enter is marked as theirs.'
    UNION ALL SELECT 5, 'The vision is a human document',
           'Each project has exactly one vision document: the overall view of the project, written by a human. Milestones, decisions, modules and questions are stored as structured data instead.'
    UNION ALL SELECT 6, 'Questions are shared across kinds of work',
           'Agents'' questions live in one table with a topic (planning now; maintenance and other work later).'
) d
WHERE p.name = 'Shipwerk' AND a.name = 'wigy';
