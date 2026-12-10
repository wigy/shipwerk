# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

Shipwerk: a software project management engine with agents. Development starts from planning, and the goal is for Shipwerk to be used to plan itself. The project's own planning lives in its database (project "Shipwerk", context "vision"), not in repo files.

## Commands

```sh
go build -o shipwerk ./cmd/shipwerk          # build
./shipwerk                                   # serve on http://127.0.0.1:8080 using ./shipwerk.db
./shipwerk -addr :9000 -db /path/x.db -actor wigy
go test ./...                                # all tests
go test ./internal/store -run TestSaveDocument   # single test
go vet ./... && gofmt -l .                   # lint
```

Pure Go (SQLite via `modernc.org/sqlite`, no cgo). Templates, static files and migrations are embedded with `go:embed`, so the binary is self-contained.

## Architecture

- `cmd/shipwerk`: flags and wiring only.
- `internal/store`: owns the database. `migrations/NNNN_*.sql` are embedded and applied in filename order on startup. The count of applied migrations is tracked in `PRAGMA user_version`. Never edit an applied migration; add a new file. Seed data (the single actor, the context and the Shipwerk project with its document) lives in `0001_init.sql`; `0002` renamed the context from "sketch" to "vision".
- `internal/llm`: Anthropic Messages API types and client, plus the provider registry (`Providers`). Agents always speak the Messages API; a provider only decides base URL and credentials (`web.Server.client`).
- `internal/llm/localdev`: the "Local development" provider. It serves `POST /v1/messages` (mounted at `/local-llm/v1/messages` on the same server) by running `claude -p --output-format json` in a fresh temp directory with tools, MCP servers and settings disabled, then translating the CLI result into a Messages API response or error. It always passes `--system-prompt`, because the CLI's default prompt adds about 3,800 tokens. It only accepts loopback callers with a JSON body and an `anthropic-version` header, so browsers can't trigger it cross-site, and at most 2 CLI processes run at once. Tests use a fake `claude` shell script (`fakeCLI`), so they need no Claude account.
- `internal/planner`: the `vision_to_plan` agent run. `Prompt` sends the vision, the current plan (as JSON) and the questions with their answers. `System` appends a fixed JSON output contract (`outputContract`) to the editable system prompt from settings, so editing the prompt can't break parsing. `Parse` validates the reply: module keys are converted to slugs, and relations to unknown modules, self-relations and duplicates are dropped. `Run` asks the model once to correct a reply that doesn't parse, then `store.ApplyPlan` replaces the plan in one transaction.
- `internal/agentkit`: what agents share. `CallJSON` sends one prompt, parses the JSON reply and asks the model once to correct an unusable reply. `Finish` applies the result or marks the run failed.
- `internal/specwriter`: the `module_to_specs` agent ("Spec writer"). For one module it writes one or more specs, each sized for one pull request. It receives the vision, decisions, milestones, repositories, the module and its related modules, and the module's existing specs with notes on rejected ones. It knows only the plan, not the code.
- `internal/web`: `net/http` (Go 1.22+ method/path patterns) + `html/template`. Each page is parsed together with `layout.html`, which defines the `title`/`content` blocks. Markdown is rendered server-side with goldmark (GFM; raw HTML is escaped). There is no save button: `static/app.js` autosaves after a pause in typing by sending the raw Markdown with `PUT /projects/{id}/docs/{context}`, and the response is the rendered preview. Saves are serialized client-side so an older save can't overwrite a newer one.

Pages: projects → project → document editor/history and planning, and `/settings` (global, all projects) for agent configuration with a "Test connection" button that calls the saved provider/model. "Launch planning" (`POST /projects/{id}/planning/runs`) records a run and executes it in a goroutine (not tied to the request). The planning page polls `/planning/status` and reloads when the run ends. `diagram.go` lays out the module diagram server-side as SVG: modules are placed in layers, long edges get dummy waypoints so they pass between boxes, connection points are spread along box edges, and relations use UML notation (`uses` solid arrow, `depends_on` dashed, `contains` diamond, `extends` hollow triangle). Clicking a box opens its details through `:target` CSS (`#m-<key>`). `static/app.js` autosaves any `textarea[data-autosave-url]` (sent as the raw body) or `form[data-autosave-url]` (sent form-encoded). It's used by the document editor, question answers, the milestone and decision pages and the repository forms. A 4xx reply to an autosave is shown as a message and isn't retried until the next edit. A `sameOrigin` middleware refuses non-GET requests whose `Origin` doesn't match the host.

### Data model

- `actors`: who produced input, with `kind` `human` or `agent`. There is no login: the server runs as one actor (`-actor`, default the seeded `wigy`), and every write is attributed to it. Agents will get their own actor rows.
- `projects`
- `document_contexts`: what a document is for. Documents have no title; they are identified by (project, context). Currently only `vision`: the single document giving the overall view of a project, so each project has exactly one. The vision is written by humans; don't put generated or status content in it.
- `documents`: current Markdown body, one per (project, context), with `created_by`/`updated_by`.
- `agents`: global agent configuration (key, provider, model, system prompt, `updated_by`). Each agent has its own actor row (kind `agent`) to attribute its output. The seeded agent `vision_to_plan` turns a vision into a plan of milestones and/or modules.
- `agent_runs`: every agent execution with its prompt, raw reply, error, tokens, provider and model, plus an optional `module_id` for runs about one module. An agent runs at most once at a time per (project, module), so writing specs doesn't block planning. The planning page polls `/planning/status` while any of the project's runs is active. `FailStaleRuns` at startup fails runs that were interrupted by a restart.
- `modules` / `module_relations`: the plan. Modules have a stable `key` per project, a title, a one-line `summary` and a full Markdown `body_md`. Each planning run replaces the whole plan, upserting modules by key, so a module keeps its id and `status` across runs. `status` (`planned`/`in_progress`/`complete`, `store.ModuleStatuses`) is set by humans in the module panel, and the diagram colours boxes by it. The planner sees it in its prompt but never sets it. The one automatic change: when the spec writer stores specs for a `planned` module, `ApplySpecs` moves it to `in_progress`, attributed to the spec writer. It never moves a module backwards.
- `milestones` / `decisions`: per-project ordered items with a title, status and Markdown body, kept out of the vision so that it stays a human document. `store.ItemKind` (`items.go`) describes both (table, allowed statuses), and `web/items.go` registers the same create/edit/delete routes for each. The edit page is a `form[data-autosave-url]` that autosaves form-encoded. An unchanged save doesn't change `updated_by`. The planner prompt includes both.
- `repositories`: a project's Git repositories (name unique per project, remote URL, default branch, and `local_path`). `local_path` is the agent checkout: Shipwerk's own clone, by convention `~/.local/share/shipwerk/repos/<name>`. Agents will work in per-job git worktrees made from it, never in a developer's working copy. A leading `~/` is expanded, and the settings page shows whether the folder is a Git checkout. Edited on the project settings page (`/projects/{id}/settings`). `Repository.Validate` normalizes and checks the fields, and its `ValidationError`s are shown to the user rather than logged as failures. Local paths are machine-specific: don't seed them in migrations.
- `specs`: implementation plans for a module, written by the spec writer, with status `waiting_approval` → `approved`/`rejected` (`DecideSpec`; a decision can be changed later). They keep `module_key`/`module_title`, so they stay readable if re-planning removes the module (`module_id` becomes NULL). Started by **Implement** in the planning page's module panel (`POST /projects/{id}/modules/{module}/implement`) and reviewed at `/projects/{id}/specs`.
- `questions`: questions agents ask and their answers, for any kind of work. `topic` says which (`planning` for now, `store.TopicPlanning`; e.g. maintenance later). Each question is attributed to the agent that asked it and each answer to whoever wrote it. Answers autosave via `PUT /projects/{id}/questions/{qid}`.
- `document_revisions`: full snapshots with the actor. Because of autosave, consecutive saves by the same actor update the latest revision while it is younger than `RevisionWindow` (10 minutes); a different actor or an expired window starts a new one. `SaveDocument` skips saves that don't change the content and normalizes CRLF line endings to LF.

## Notes

- `.internal/` is gitignored and holds private design references. Use them for planning, but never copy them or link to them from committed files, commit messages or PRs (the repo is public).
