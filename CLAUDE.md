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
- `internal/web`: `net/http` (Go 1.22+ method/path patterns) + `html/template`. Each page is parsed together with `layout.html`, which defines the `title`/`content` blocks. Markdown is rendered server-side with goldmark (GFM; raw HTML is escaped). There is no save button: `static/app.js` autosaves after a pause in typing by sending the raw Markdown with `PUT /projects/{id}/docs/{context}`, and the response is the rendered preview. Saves are serialized client-side so an older save can't overwrite a newer one.

Pages: projects → project → document editor/history, and `/settings` (global, all projects) for agent configuration with a "Test connection" button that calls the saved provider/model. A `sameOrigin` middleware refuses non-GET requests whose `Origin` doesn't match the host.

### Data model

- `actors`: who produced input, with `kind` `human` or `agent`. There is no login: the server runs as one actor (`-actor`, default the seeded `wigy`), and every write is attributed to it. Agents will get their own actor rows.
- `projects`
- `document_contexts`: what a document is for. Documents have no title; they are identified by (project, context). Currently only `vision`: the single document giving the overall view of a project, so each project has exactly one.
- `documents`: current Markdown body, one per (project, context), with `created_by`/`updated_by`.
- `agents`: global agent configuration (key, provider, model, system prompt, `updated_by`). Each agent has its own actor row (kind `agent`) to attribute its output. The seeded agent `vision_to_plan` turns a vision into a plan of milestones and/or modules.
- `document_revisions`: full snapshots with the actor. Because of autosave, consecutive saves by the same actor update the latest revision while it is younger than `RevisionWindow` (10 minutes); a different actor or an expired window starts a new one. `SaveDocument` skips saves that don't change the content and normalizes CRLF line endings to LF.

## Notes

- `.internal/` is gitignored and holds private design references. Use them for planning, but never copy them or link to them from committed files, commit messages or PRs (the repo is public).
