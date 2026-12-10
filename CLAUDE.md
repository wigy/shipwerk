# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

Shipwerk: a software project management engine with agents. Development starts from planning, and the goal is for Shipwerk to be used to plan itself. The project's own planning lives in its database (project "Shipwerk", context "sketch"), not in repo files.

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
- `internal/store`: owns the database. `migrations/NNNN_*.sql` are embedded and applied in filename order on startup. The count of applied migrations is tracked in `PRAGMA user_version`. Never edit an applied migration; add a new file. Seed data (the single actor, the "sketch" context and the Shipwerk project with its sketch document) lives in `0001_init.sql`.
- `internal/web`: `net/http` (Go 1.22+ method/path patterns) + `html/template`. Each page is parsed together with `layout.html`, which defines the `title`/`content` blocks. Markdown is rendered server-side with goldmark (GFM; raw HTML is escaped). `/preview` serves live preview to `static/app.js`.

### Data model

- `actors`: who produced input, with `kind` `human` or `agent`. There is no login: the server runs as one actor (`-actor`, default the seeded `wigy`), and every write is attributed to it. Agents will get their own actor rows.
- `projects`
- `document_contexts`: what a document is for. Documents have no title; they are identified by (project, context). Currently only `sketch`.
- `documents`: current Markdown body, one per (project, context), with `created_by`/`updated_by`.
- `document_revisions`: full snapshot of every save and its actor. `SaveDocument` skips saves that don't change the content and normalizes CRLF line endings to LF.

## Notes

- `.internal/` is gitignored and holds private design references. Use them for planning, but never copy them or link to them from committed files, commit messages or PRs (the repo is public).
