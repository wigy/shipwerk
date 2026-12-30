# Shipwerk with what its agents need: Git, the GitHub CLI, the Claude Code
# CLI, SSH for deployments, and the languages they can build and test
# projects in: Go, Node.js (npm, pnpm, yarn), Java (Maven, Gradle), .NET and
# Python (pip, venv, uv). Chromium and the libraries Playwright's browsers
# need are there for UI tests.
#
#   docker build -t shipwerk .
#   docker run -p 8940:8940 -v $PWD/data:/data \
#     -e CLAUDE_CODE_OAUTH_TOKEN=... -e GH_TOKEN=... shipwerk
#
# State is in /data (HOME): the database, the agent checkouts
# (~/.local/share/shipwerk/repos), the worktrees and local deployments.
# CLAUDE_CODE_OAUTH_TOKEN (from `claude setup-token`) signs the Claude Code
# CLI in; GH_TOKEN signs in gh, which Git also uses for github.com. Set
# SHIPWERK_GOOGLE_CLIENT_ID and the other SHIPWERK_* variables (see
# cmd/shipwerk) for Google sign-in: without them the server has no login.
# Shipwerk reports its own telemetry into its project named "Shipwerk", if
# it has one, as environment production: set SHIPWERK_SELF_TELEMETRY empty
# to turn that off, or OTEL_EXPORTER_OTLP_ENDPOINT and the other OTEL_*
# variables to send it elsewhere.
ARG GO_VERSION=1.26.8
ARG NODE_VERSION=26
ARG JAVA_VERSION=25
ARG DOTNET_VERSION=10.0
ARG PYTHON_VERSION=3.14
ARG PLAYWRIGHT_MCP_VERSION=0.0.87

FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -buildvcs=true -o /out/shipwerk ./cmd/shipwerk

# The other languages' official images, which the last stage copies from.
FROM node:${NODE_VERSION}-bookworm-slim AS node
FROM eclipse-temurin:${JAVA_VERSION}-jdk AS java
FROM maven:3-eclipse-temurin-${JAVA_VERSION} AS maven
FROM gradle:9-jdk${JAVA_VERSION} AS gradle
FROM mcr.microsoft.com/dotnet/sdk:${DOTNET_VERSION} AS dotnet
FROM ghcr.io/astral-sh/uv:latest AS uv

FROM golang:${GO_VERSION}-bookworm
ARG PYTHON_VERSION
ARG PLAYWRIGHT_MCP_VERSION
# libicu is for .NET.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git jq libicu72 openssh-client tini unzip \
 && install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg \
 && echo "deb [signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" > /etc/apt/sources.list.d/github-cli.list \
 && apt-get update && apt-get install -y --no-install-recommends gh \
 && rm -rf /var/lib/apt/lists/*
# Every tool is on the PATH through /usr/local/bin, also in login shells,
# which reset PATH.
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
COPY --from=java /opt/java/openjdk /opt/java
COPY --from=maven /usr/share/maven /opt/maven
COPY --from=gradle /opt/gradle /opt/gradle
COPY --from=dotnet /usr/share/dotnet /opt/dotnet
COPY --from=uv /uv /uvx /usr/local/bin/
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
 && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
 && npm install -g --cache /tmp/npm pnpm yarn && rm -rf /tmp/npm \
 && ln -s /usr/local/go/bin/* /opt/java/bin/* /opt/maven/bin/mvn /opt/gradle/bin/gradle /opt/dotnet/dotnet /usr/local/bin/ \
 && UV_PYTHON_INSTALL_DIR=/opt/python uv python install --no-cache --no-bin ${PYTHON_VERSION} \
 && py=$(UV_PYTHON_INSTALL_DIR=/opt/python uv python find --managed-python ${PYTHON_VERSION}) \
 && ln -s "$py" /usr/local/bin/python3 && ln -s "$py" /usr/local/bin/python \
 && printf '#!/bin/sh\nexec python3 -m pip "$@"\n' > /usr/local/bin/pip && chmod 0755 /usr/local/bin/pip
# For UI tests: Chromium with its driver (Selenium, Puppeteer), and the
# system libraries and fonts of Playwright's browsers, which need root to
# install. Playwright's browsers themselves must match a project's Playwright
# version: "npx playwright install" puts them in /data, shared by all jobs.
# playwright-mcp gives the QA agent Chromium as its browser.
# Chromium's own sandbox doesn't work in an unprivileged container.
RUN apt-get update \
 && apt-get install -y --no-install-recommends chromium chromium-driver \
 && npx --yes --cache /tmp/npm playwright@latest install-deps \
 && npm install -g --cache /tmp/npm @playwright/mcp@${PLAYWRIGHT_MCP_VERSION} \
 && rm -rf /tmp/npm /var/lib/apt/lists/* \
 && echo 'export CHROMIUM_FLAGS="$CHROMIUM_FLAGS --no-sandbox --disable-dev-shm-usage"' > /etc/chromium.d/container
# Claude Code's native build, outside HOME so the /data volume doesn't hide
# it; updates come with a new image.
RUN curl -fsSL https://claude.ai/install.sh | HOME=/opt/claude bash \
 && ln -s /opt/claude/.local/bin/claude /usr/local/bin/claude \
 && chmod -R a+rX /opt/claude \
 && claude --version
# GitHub is reached with gh's login, over HTTPS, also where a repository's
# address is an SSH one: the container has no SSH key for GitHub.
RUN git config --system credential.https://github.com.helper '!gh auth git-credential' \
 && git config --system --add url.https://github.com/.insteadOf git@github.com: \
 && git config --system --add url.https://github.com/.insteadOf ssh://git@github.com/ \
 && useradd --uid 1000 --home-dir /data --no-create-home shipwerk \
 && install -d -o 1000 -g 1000 /data
COPY --from=build /out/shipwerk /usr/local/bin/shipwerk
USER shipwerk
# Build servers that outlive their build are off: a test command must end
# when its tests do.
ENV JAVA_HOME=/opt/java DOTNET_ROOT=/opt/dotnet \
    DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1 \
    MSBUILDDISABLENODEREUSE=1 UseSharedCompilation=false \
    GRADLE_OPTS=-Dorg.gradle.daemon=false
ENV CHROME_BIN=/usr/bin/chromium \
    PUPPETEER_EXECUTABLE_PATH=/usr/bin/chromium PUPPETEER_SKIP_DOWNLOAD=1
ENV HOME=/data GOPATH=/data/go DISABLE_AUTOUPDATER=1 \
    SHIPWERK_SELF_TELEMETRY=Shipwerk SHIPWERK_SELF_TELEMETRY_ENV=production
WORKDIR /data
EXPOSE 8940
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD curl -fsS http://127.0.0.1:8940/healthz || exit 1
# tini reaps what agents' processes leave behind, such as Chromium's.
ENTRYPOINT ["tini", "--"]
CMD ["shipwerk", "-addr", ":8940", "-db", "/data/shipwerk.db", "-worktrees", "/data/worktrees"]
