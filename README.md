# Shipwerk

Shipwerk is a software project management engine that works with AI agents. A project starts as a written vision. Agents turn it into a plan of modules, write specs for each module, implement them as pull requests, review and test the changes, and release them. People decide at each checkpoint whether to approve the work themselves or let it go on automatically.

Shipwerk is planned with Shipwerk: its own vision, modules, milestones and decisions live in its database.

![Planning: the module diagram the planner agent made from Shipwerk's own vision](docs/planning.png)

## What it does

- **Vision and planning.** You write the vision in Markdown. The planner agent turns it into modules with relations, shown as a diagram, and asks questions where the vision is unclear. After each planning run the vision is committed to the repository as `VISION.md` and pushed, with `shipwerk.yml`: the project's name, description, icon, test command, changelog and how to build and run it. The planner draws the icon when the project has none; edit it in the file to change it.
- **Specs.** The spec writer reads the code and writes specs for a module, each sized for one pull request. People approve, edit or reject them.
- **Jobs.** Each approved spec goes through a pipeline: implement, test, review, publish a pull request, wait for CI, QA, merge. Coding and review agents run the Claude Code CLI in their own git worktree. The coding agent also resolves merge conflicts and implements pull request comments by people with write access.
- **Work items.** Features and bugs move through specs, coding, QA and release, with approval points you can set for each project.
- **Deployments and releases.** Shipwerk deploys to QA and production servers, over SSH with Docker or on the same machine, or has a [QA Runner](https://github.com/wigy/qa-runner) launch each change for testing at its own address, and tags releases with semver versions.
- **Telemetry.** Deployed apps send OpenTelemetry data to Shipwerk. It keeps per-minute rollups of requests, queries and business events, and the agents read a summary of them.
- **Checkpoints.** For each step you choose whether a person or an agent does it, or whether it is skipped. You set this globally and can override it per project. The new project wizard offers presets: hands-on, balanced and autonomous.
- **Import.** For code that already exists, the import agent reads the repository and drafts the vision, the modules and their status.

## Running

Shipwerk is a single Go binary (pure Go, SQLite, no cgo) with its templates, static files and migrations embedded.

```sh
go build -o shipwerk ./cmd/shipwerk
./shipwerk                       # http://127.0.0.1:8080, data in ./shipwerk.db
./shipwerk -addr :9000 -db /path/x.db -actor yourname
```

The agents need the [Claude Code CLI](https://claude.com/claude-code) (`claude`), `git`, and `gh` for GitHub. The Docker image contains all of them, and what agents need to build and test projects in Go, Node.js (npm, pnpm, yarn), Java (Maven, Gradle), .NET and Python (pip, uv), with Chromium and Playwright's system libraries for UI tests. The QA agent tests in a browser when Chromium and [Playwright's MCP server](https://github.com/microsoft/playwright-mcp) (`playwright-mcp`) are installed, as they are in the image, and over HTTP only without them:

```sh
docker build -t shipwerk .
docker run -p 8940:8940 -v shipwerk-data:/data \
  -e CLAUDE_CODE_OAUTH_TOKEN=... -e GH_TOKEN=... shipwerk
```

Without sign-in configured, everyone acts as one admin user. To use Google sign-in, set `SHIPWERK_GOOGLE_CLIENT_ID`, `SHIPWERK_GOOGLE_CLIENT_SECRET`, `SHIPWERK_PUBLIC_URL` and `SHIPWERK_ADMIN_EMAILS`, and optionally `SHIPWERK_ALLOWED_EMAILS`.

## Development

```sh
go test ./...
go vet ./... && gofmt -l .
```

[CLAUDE.md](CLAUDE.md) describes the architecture and the data model in detail.

## License

Copyright (C) 2026 Tommi Ronkainen

Shipwerk is free software: you can redistribute it and/or modify it under the terms of the GNU Affero General Public License, version 3 or (at your option) any later version. It comes with no warranty. See [LICENSE](LICENSE).
