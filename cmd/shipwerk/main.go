// Command shipwerk runs the Shipwerk web server.
package main

import (
	"context"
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

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/llm/localdev"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/qa"
	"github.com/wigy/shipwerk/internal/release"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/web"
	"github.com/wigy/shipwerk/internal/workflow"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	dbPath := flag.String("db", "shipwerk.db", "SQLite database file")
	actorName := flag.String("actor", "wigy", "actor all input is attributed to (no login yet)")
	worktrees := flag.String("worktrees", "~/.local/share/shipwerk/worktrees", "directory for coding jobs' git worktrees")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()

	if err := st.FailStaleRuns(ctx); err != nil {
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
	orch := orchestrator.New(st, runs, root)
	work := workflow.New(st)
	deployer := &deploy.Deployer{Store: st}
	releaser := &release.Releaser{Store: st, Deploy: deployer}
	deployer.Version = releaser.BuildVersion // builds are named vX.Y.Z or vX.Y.Z-rc.N+commit
	tester := &qa.Tester{Store: st, Runs: runs, Runner: orch}
	orch.QA = qa.JobQA{Tester: tester, Deployer: deployer} // jobs are tested before they merge
	actor, err := st.ActorByName(ctx, *actorName)
	if err != nil {
		log.Fatalf("actor %q: %v", *actorName, err)
	}

	localBase, err := selfURL(*addr)
	if err != nil {
		log.Fatal(err)
	}
	srv, err := web.New(st, actor, web.Options{
		LocalLLM:        localdev.New(2),
		LocalLLMBaseURL: localBase + "/local-llm",
		Orchestrator:    orch,
		Runs:            runs,
		Work:            work,
		Deployer:        deployer,
		Releaser:        releaser,
	})
	if err != nil {
		log.Fatal(err)
	}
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
		work.Shutdown(shutdown)
		orch.Shutdown(shutdown)
		deployer.Shutdown()
	}()
	orch.Start(ctx, 5*time.Second) // also resumes jobs of the previous process
	work.Start(ctx, 5*time.Second) // and work items' active runs
	log.Printf("shipwerk on http://%s (acting as %s, db %s)", *addr, actor.Name, *dbPath)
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
