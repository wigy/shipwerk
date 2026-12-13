# Shipwerk with what its agents need: Git, the GitHub CLI, the Claude Code
# CLI, SSH for deployments, and Go for building and testing Go projects.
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

FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -buildvcs=true -o /out/shipwerk ./cmd/shipwerk

FROM golang:${GO_VERSION}-bookworm
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git openssh-client \
 && install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg \
 && echo "deb [signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" > /etc/apt/sources.list.d/github-cli.list \
 && apt-get update && apt-get install -y --no-install-recommends gh \
 && rm -rf /var/lib/apt/lists/*
# Claude Code's native build, outside HOME so the /data volume doesn't hide
# it; updates come with a new image.
RUN curl -fsSL https://claude.ai/install.sh | HOME=/opt/claude bash \
 && ln -s /opt/claude/.local/bin/claude /usr/local/bin/claude \
 && chmod -R a+rX /opt/claude \
 && claude --version
RUN git config --system credential.https://github.com.helper '!gh auth git-credential' \
 && useradd --uid 1000 --home-dir /data --no-create-home shipwerk \
 && install -d -o 1000 -g 1000 /data
COPY --from=build /out/shipwerk /usr/local/bin/shipwerk
USER shipwerk
ENV HOME=/data GOPATH=/data/go DISABLE_AUTOUPDATER=1 \
    SHIPWERK_SELF_TELEMETRY=Shipwerk SHIPWERK_SELF_TELEMETRY_ENV=production
WORKDIR /data
EXPOSE 8940
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD curl -fsS http://127.0.0.1:8940/healthz || exit 1
CMD ["shipwerk", "-addr", ":8940", "-db", "/data/shipwerk.db", "-worktrees", "/data/worktrees"]
