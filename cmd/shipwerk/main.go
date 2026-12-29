// Command shipwerk runs the Shipwerk web server.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // release times in any zone, also where the system has no zone files

	"github.com/wigy/shipwerk/internal/browser"
	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/cron"
	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/instrument"
	"github.com/wigy/shipwerk/internal/llm/localdev"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/qa"
	"github.com/wigy/shipwerk/internal/release"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
	"github.com/wigy/shipwerk/internal/visionfile"
	"github.com/wigy/shipwerk/internal/web"
	"github.com/wigy/shipwerk/internal/workflow"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	dbPath := flag.String("db", "shipwerk.db", "SQLite database file")
	actorName := flag.String("actor", "wigy", "actor input is attributed to without Google sign-in; the first admin to sign in takes it over")
	worktrees := flag.String("worktrees", "~/.local/share/shipwerk/worktrees", "directory for coding jobs' git worktrees")
	telemetryPath := flag.String("telemetry-db", "", "SQLite file for apps' telemetry (default: next to -db, named <db>-telemetry.db)")
	flag.Parse()
	if *telemetryPath == "" {
		*telemetryPath = strings.TrimSuffix(*dbPath, ".db") + "-telemetry.db"
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()
	tdb, err := telemetry.Open(ctx, *telemetryPath)
	if err != nil {
		log.Fatal(err)
	}
	defer tdb.Close()

	if err := st.FailStaleRuns(ctx); err != nil {
		log.Fatal(err)
	}
	if err := st.FailStaleCronRuns(ctx); err != nil {
		log.Fatal(err)
	}
	if err := st.FailStaleDeployments(ctx); err != nil {
		log.Fatal(err)
	}
	engine, err := st.ActorByName(ctx, "shipwerk")
	if err != nil {
		log.Fatal(err)
	}
	if err := st.RequeueRunningJobs(ctx, engine.ID); err != nil {
		log.Fatal(err)
	}
	root := *worktrees
	if rest, ok := strings.CutPrefix(root, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			log.Fatal(err)
		}
		root = filepath.Join(home, rest)
	}
	runs := runctl.New(st)
	checkouts := &checkout.Checkouts{Store: st}
	orch := orchestrator.New(st, runs, root)
	orch.Checkouts = checkouts
	work := workflow.New(st)
	deployer := &deploy.Deployer{Store: st, Checkouts: checkouts}
	releaser := &release.Releaser{Store: st, Deploy: deployer, Checkouts: checkouts, CI: github.CLI{}}
	deployer.Version = releaser.BuildVersion // builds are named vX.Y.Z or vX.Y.Z-rc.N+commit
	orch.Browser = browser.Find()
	tester := &qa.Tester{Store: st, Runs: runs, Runner: orch, Telemetry: tdb, Browser: orch.Browser}
	if tester.Browser == nil {
		log.Print("no browser for the agents (it needs playwright-mcp and Chromium): the QA agent tests over HTTP only, and the coding agent doesn't see its pages")
	}
	orch.QA = qa.JobQA{Tester: tester, Deployer: deployer} // jobs are tested before they merge
	actor, err := st.ActorByName(ctx, *actorName)
	if err != nil {
		log.Fatalf("actor %q: %v", *actorName, err)
	}

	localBase, err := selfURL(*addr)
	if err != nil {
		log.Fatal(err)
	}
	auth, err := authFromEnv(*actorName)
	if err != nil {
		log.Fatal(err)
	}
	// Deployed apps send telemetry to Shipwerk; those on this machine reach
	// it at its listen address.
	deployer.TelemetryURL = os.Getenv("SHIPWERK_TELEMETRY_URL")
	if deployer.TelemetryURL == "" {
		deployer.TelemetryURL = os.Getenv("SHIPWERK_PUBLIC_URL")
	}
	deployer.LocalTelemetryURL = localBase
	stopInstrument, err := selfTelemetry(ctx, st, localBase, engine.ID)
	if err != nil {
		log.Fatal(err)
	}
	collector := telemetry.NewCollector(tdb, 1000)
	collectorCtx, stopCollector := context.WithCancel(context.Background())
	collected := make(chan struct{})
	go func() { collector.Run(collectorCtx); close(collected) }()
	otlp := &telemetry.Receiver{Collector: collector, Project: web.TelemetrySource(st)}
	jobs := &cron.Runner{Store: st}
	srv, err := web.New(st, actor, web.Options{
		Cron:            jobs,
		Auth:            auth,
		LocalLLM:        localdev.New(2),
		LocalLLMBaseURL: localBase + "/local-llm",
		Orchestrator:    orch,
		Runs:            runs,
		Checkouts:       checkouts,
		Repos:           github.CLI{},
		Work:            work,
		Deployer:        deployer,
		Releaser:        releaser,
		Telemetry:       tdb,
		OTLP:            otlp,
	})
	if err != nil {
		log.Fatal(err)
	}
	jobs.Tasks = srv.SpecLauncher()
	work.Register(workflow.StageSpecs, workflow.SpecsStage{Store: st, Writer: srv.SpecLauncher()})
	work.Register(workflow.StageCoding, workflow.CodingStage{Store: st, Coding: workflow.Jobs{Store: st, Orchestrator: orch}})
	work.Register(workflow.StageQA, workflow.QAStage{Store: st, Deploy: deployer, Tester: tester})
	work.Register(workflow.StageRelease, workflow.ReleaseStage{Store: st, Releaser: releaser})
	hs := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(shutdown)
		stopCollector() // writes what it holds
		<-collected
		work.Shutdown(shutdown)
		orch.Shutdown(shutdown)
		deployer.Shutdown()
		jobs.Shutdown()
		stopInstrument(shutdown) // sends what Shipwerk recorded about itself
	}()
	orch.Start(ctx, 5*time.Second) // also resumes jobs of the previous process
	work.Start(ctx, 5*time.Second) // and work items' active runs
	// Deployments on QA Runners that a restart interrupted.
	if err := deployer.Resume(ctx); err != nil {
		log.Printf("resuming deployments: %v", err)
	}
	deployer.Tend(ctx, 30*time.Second)                                             // deployments on QA Runners
	releaser.Start(ctx, time.Minute, engine.ID)                                    // automatic releases, at each project's release times
	(&visionfile.Syncer{Store: st, ActorID: engine.ID}).Start(ctx, 10*time.Minute) // icons from shipwerk.yml
	jobs.Start(ctx, 15*time.Second, engine.ID)                                     // the projects' cron jobs
	log.Printf("shipwerk on http://%s (acting as %s, db %s, telemetry %s)", *addr, actor.Name, *dbPath, *telemetryPath)
	if err := hs.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
	<-stopped // let running steps record where they stopped
}

// selfURL is how the server reaches itself, e.g. for the local LLM API.
func selfURL(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// authFromEnv turns on Google sign-in when SHIPWERK_GOOGLE_CLIENT_ID is
// set. Without it the server has no login: run it only where nobody else
// reaches it.
func authFromEnv(claim string) (*web.Auth, error) {
	id := os.Getenv("SHIPWERK_GOOGLE_CLIENT_ID")
	if id == "" {
		return nil, nil
	}
	a := &web.Auth{GoogleClientID: id, GoogleClientSecret: os.Getenv("SHIPWERK_GOOGLE_CLIENT_SECRET"),
		PublicURL: os.Getenv("SHIPWERK_PUBLIC_URL"), Admins: web.SplitEmails(os.Getenv("SHIPWERK_ADMIN_EMAILS")),
		Allowed: web.SplitEmails(os.Getenv("SHIPWERK_ALLOWED_EMAILS")), ClaimActor: claim}
	switch {
	case a.GoogleClientSecret == "":
		return nil, errors.New("SHIPWERK_GOOGLE_CLIENT_SECRET is not set")
	case !strings.HasPrefix(a.PublicURL, "http"):
		return nil, errors.New("SHIPWERK_PUBLIC_URL must be the server's URL, e.g. https://shipwerk.example.com")
	case len(a.Admins) == 0:
		return nil, errors.New("SHIPWERK_ADMIN_EMAILS names nobody")
	}
	log.Printf("Google sign-in: %d admin(s), %d other user(s) allowed", len(a.Admins), len(a.Allowed))
	return a, nil
}

// selfTelemetry starts reporting Shipwerk's own requests, queries and
// business events (internal/instrument). The standard OTEL_* variables say
// where, as for any app Shipwerk deploys. Without them,
// SHIPWERK_SELF_TELEMETRY=<project name> reports to this server itself,
// into that project, with its token, as environment
// SHIPWERK_SELF_TELEMETRY_ENV (default "self"); a server without that
// project goes on without. Neither: nothing is recorded.
func selfTelemetry(ctx context.Context, st *store.Store, self string, actorID int64) (func(context.Context) error, error) {
	off := func(context.Context) error { return nil }
	cfg, on, err := instrument.FromEnv("")
	if err != nil {
		return nil, err
	}
	if !on {
		name := os.Getenv("SHIPWERK_SELF_TELEMETRY")
		if name == "" {
			return off, nil
		}
		ps, err := st.Projects(ctx)
		if err != nil {
			return nil, err
		}
		var id int64
		for _, p := range ps {
			if strings.EqualFold(p.Name, name) {
				id = p.ID
			}
		}
		if id == 0 {
			log.Printf("SHIPWERK_SELF_TELEMETRY: no project named %q; Shipwerk's own telemetry is off", name)
			return off, nil
		}
		token, err := st.EnsureTelemetryToken(ctx, id, actorID)
		if err != nil {
			return nil, err
		}
		cfg.TracesURL, cfg.LogsURL = self+"/otlp/v1/traces", self+"/otlp/v1/logs"
		cfg.Headers = map[string]string{"Authorization": "Bearer " + token}
		env := os.Getenv("SHIPWERK_SELF_TELEMETRY_ENV")
		if env == "" {
			env = "self"
		}
		cfg.Resource = map[string]string{"service.name": "shipwerk", "deployment.environment.name": env}
		if v, ok := web.BuildVersion(); ok {
			cfg.Resource["service.version"] = v
		}
		log.Printf("reporting Shipwerk's own telemetry to project %q (environment %s)", name, env)
	} else {
		log.Printf("reporting Shipwerk's own telemetry to %s", strings.TrimSuffix(cfg.TracesURL+cfg.LogsURL, "/v1/traces"))
	}
	return instrument.Start(cfg), nil
}
