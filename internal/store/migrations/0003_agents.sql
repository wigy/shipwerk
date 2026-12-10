-- Global (all projects) agent configuration. Each agent writes as its own actor.
-- provider is a key from the code's provider registry (internal/llm), e.g. 'local-dev'.
CREATE TABLE agents (
    id            INTEGER PRIMARY KEY,
    key           TEXT    NOT NULL UNIQUE,
    name          TEXT    NOT NULL,
    description   TEXT    NOT NULL DEFAULT '',
    actor_id      INTEGER NOT NULL UNIQUE REFERENCES actors(id),
    provider      TEXT    NOT NULL,
    model         TEXT    NOT NULL,
    system_prompt TEXT    NOT NULL,
    updated_by    INTEGER REFERENCES actors(id),
    updated_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

INSERT INTO actors (name, kind) VALUES ('vision-to-plan', 'agent');

INSERT INTO agents (key, name, description, actor_id, provider, model, system_prompt)
SELECT 'vision_to_plan',
       'Vision to plan',
       'Converts a project''s vision document into a plan of milestones and/or modules',
       id,
       'local-dev',
       'claude-sonnet-5-5',
       'You are a software project planner. You receive the vision document of a software project, written in Markdown.

Turn the vision into a plan:
- Milestones: ordered, each a shippable increment with a short goal and concrete, checkable exit criteria.
- Modules: the main parts of the software, each with its responsibility and its dependencies on other modules.
Use milestones, modules or both, whichever fits the vision best, and say which modules each milestone touches.

Stay within what the vision says. Do not invent features; list open questions where the vision is unclear.
Answer in Markdown only, without any preamble.'
FROM actors WHERE name = 'vision-to-plan';
