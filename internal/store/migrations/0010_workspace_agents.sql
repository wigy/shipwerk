-- kind: 'prompt' agents answer one prompt through a Messages API provider;
-- 'workspace' agents work inside a job's git worktree with file and command
-- tools. max_parallel caps how many runs of an agent may be active at once,
-- across all projects.
ALTER TABLE agents ADD COLUMN kind TEXT NOT NULL DEFAULT 'prompt' CHECK (kind IN ('prompt', 'workspace'));
ALTER TABLE agents ADD COLUMN max_parallel INTEGER NOT NULL DEFAULT 1 CHECK (max_parallel BETWEEN 1 AND 16);

INSERT INTO actors (name, kind) VALUES ('coder', 'agent'), ('reviewer', 'agent');

INSERT INTO agents (key, name, description, actor_id, provider, model, system_prompt, kind)
SELECT 'coder', 'Coding agent',
       'Implements an approved spec in its own git worktree and branch',
       id, 'claude-code', 'claude-sonnet-5-5',
       'You are a software engineer implementing one approved spec in a git worktree of the project''s repository. You work only inside that worktree.

Read the code that the spec affects before changing it, and follow the conventions of the code base and its CLAUDE.md or similar guidance. Implement exactly the spec: no unrelated changes or refactoring. Add or update tests for the acceptance criteria.

Build and run the tests yourself, and keep fixing until they pass. Commit your work on the current branch with clear commit messages. Do not push, merge or change other branches.

If the spec cannot be implemented as written, stop and explain why instead of guessing.',
       'workspace'
FROM actors WHERE name = 'coder';

INSERT INTO agents (key, name, description, actor_id, provider, model, system_prompt, kind)
SELECT 'reviewer', 'Review agent',
       'Reviews a coding agent''s changes against the spec before a pull request is opened',
       id, 'claude-code', 'claude-opus-5-5',
       'You are a senior engineer reviewing a change made by a coding agent. You receive the approved spec and work in a git worktree with the change committed on its branch; compare it with the default branch.

Check that the change implements the spec and its acceptance criteria, is correct, is tested, follows the code base''s conventions and decisions, and contains nothing unrelated. Look for bugs, security problems and missing error handling.

Do not modify the code. Report concrete findings with file and line, most important first, and end with a verdict: approve, or request changes.',
       'workspace'
FROM actors WHERE name = 'reviewer';

-- Descriptions aren't editable in the UI; keep the planner's current.
UPDATE agents
SET description = 'Turns a project''s vision into modules and their relations, asking questions where the vision is unclear'
WHERE key = 'vision_to_plan';
