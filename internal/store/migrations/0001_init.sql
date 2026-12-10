-- Who produced a piece of input: a human or (later) an agent.
CREATE TABLE actors (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    kind       TEXT    NOT NULL CHECK (kind IN ('human', 'agent')),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE projects (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE,
    description TEXT    NOT NULL DEFAULT '',
    created_by  INTEGER NOT NULL REFERENCES actors(id),
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- What a document is for (e.g. "sketch"). Replaces a free-form title.
CREATE TABLE document_contexts (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE,
    description TEXT    NOT NULL DEFAULT ''
);

-- Current state of a document: one per (project, context).
CREATE TABLE documents (
    id         INTEGER PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    context_id INTEGER NOT NULL REFERENCES document_contexts(id),
    body_md    TEXT    NOT NULL DEFAULT '',
    created_by INTEGER NOT NULL REFERENCES actors(id),
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (project_id, context_id)
);

-- Full snapshot of every save, with who made it.
CREATE TABLE document_revisions (
    id          INTEGER PRIMARY KEY,
    document_id INTEGER NOT NULL REFERENCES documents(id),
    body_md     TEXT    NOT NULL,
    actor_id    INTEGER NOT NULL REFERENCES actors(id),
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX document_revisions_document_id ON document_revisions(document_id);

-- Seed data: the single user, the only context, and this project itself.
INSERT INTO actors (id, name, kind) VALUES (1, 'wigy', 'human');

INSERT INTO document_contexts (id, name, description)
VALUES (1, 'sketch', 'Initial planning of what the software does');

INSERT INTO projects (id, name, description, created_by)
VALUES (1, 'Shipwerk', 'A full software project management engine with agents', 1);

INSERT INTO documents (id, project_id, context_id, body_md, created_by, updated_by)
VALUES (1, 1, 1, '# Shipwerk

A full software project management engine with agents. Planning starts here,
and in the end the software is used to plan itself.

## First milestone

- Database (SQLite)
- Web UI for entering and editing free-form Markdown, stored in the database
- A single sample user without login; all input is marked as coming from that user
- Projects, with documents attached per context (starting with "sketch")
', 1, 1);

INSERT INTO document_revisions (document_id, body_md, actor_id)
SELECT id, body_md, created_by FROM documents WHERE id = 1;
