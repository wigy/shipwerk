-- The example project "Shipwerk" as migrations 0001-0026 seeded it, for tests
-- (Store.SeedExample); timestamps are left to their defaults. Migration 0027
-- removes it from databases that never used it.
INSERT INTO projects (id, name, description, created_by) VALUES (1, 'Shipwerk', 'A full software project management engine with agents', 1);
INSERT INTO documents (id, project_id, context_id, body_md, created_by, updated_by) VALUES (1, 1, 1, '# Shipwerk

A full software project management engine with agents. Planning starts here,
and in the end the software is used to plan itself.

## First milestone

- Database (SQLite)
- Web UI for entering and editing free-form Markdown, stored in the database
- A single sample user without login; all input is marked as coming from that user
- Projects, with documents attached per context (starting with "sketch")
', 1, 1);
INSERT INTO document_revisions (id, document_id, body_md, actor_id) VALUES (1, 1, '# Shipwerk

A full software project management engine with agents. Planning starts here,
and in the end the software is used to plan itself.

## First milestone

- Database (SQLite)
- Web UI for entering and editing free-form Markdown, stored in the database
- A single sample user without login; all input is marked as coming from that user
- Projects, with documents attached per context (starting with "sketch")
', 1);
INSERT INTO milestones (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (1, 1, 1, 'Markdown planning foundation', 'done', '- Database (SQLite)
- Web UI for entering and editing free-form Markdown, stored in the database, with autosave and revision history
- A single sample user without login; all input is marked as coming from that user
- Projects, with documents attached per context (starting with "vision")', 1, 1);
INSERT INTO milestones (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (2, 1, 2, 'Agents and planning', 'in_progress', '- Settings screen for configuring agents for all projects
- Planner agent that turns the vision into modules and their relations, shown as a UML-like diagram
- The agent asks questions, answered in the planning page
- Milestones are not planned by the agent yet', 1, 1);
INSERT INTO decisions (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (1, 1, 1, 'Written in Go', 'accepted', 'A single self-contained binary with a server-rendered web UI. Chosen over TypeScript and Python.', 1, 1);
INSERT INTO decisions (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (2, 1, 2, 'SQLite database', 'accepted', 'No separate database server. Pure Go driver, so no cgo.', 1, 1);
INSERT INTO decisions (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (3, 1, 3, 'Agents use the Anthropic Messages API', 'accepted', 'The provider is configurable per agent. The first provider is "Local development", which serves the same API locally by running the Claude CLI in an isolated directory, so real APIs can be swapped in without changing agents.', 1, 1);
INSERT INTO decisions (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (4, 1, 4, 'Every input is attributed to an actor', 'accepted', 'An actor is a human or an agent. There is no login yet: a single user, and everything they enter is marked as theirs.', 1, 1);
INSERT INTO decisions (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (5, 1, 5, 'The vision is a human document', 'accepted', 'Each project has exactly one vision document: the overall view of the project, written by a human. Milestones, decisions, modules and questions are stored as structured data instead.', 1, 1);
INSERT INTO decisions (id, project_id, position, title, status, body_md, created_by, updated_by) VALUES (6, 1, 6, 'Questions are shared across kinds of work', 'accepted', 'Agents'' questions live in one table with a topic (planning now; maintenance and other work later).', 1, 1);
INSERT INTO repositories (id, project_id, position, name, url, default_branch, local_path, created_by, updated_by) VALUES (1, 1, 1, 'shipwerk', 'https://github.com/wigy/shipwerk', 'main', '', 1, 1);
