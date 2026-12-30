package qa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/browser"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

var png = []byte("\x89PNG\r\n\x1a\nrest")

// shooter is a fake QA agent that takes screenshots.
type shooter struct {
	reply                string
	err                  error
	system, tools, mcpCo string
}

func (a *shooter) RunAgentMCP(ctx context.Context, agent store.Agent, dir, system, tools, mcpConfig, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error) {
	a.system, a.tools, a.mcpCo = system, tools, mcpConfig
	now := time.Now()
	for i, f := range []struct {
		name string
		data []byte
	}{{"b-first.png", png}, {"a-second.png", png}, {"fake.png", []byte("<script>")}, {"page.yml", png}, {"big.png", append(bytes.Clone(png), make([]byte, maxShotBytes)...)}} {
		p := filepath.Join(dir, f.name)
		os.WriteFile(p, f.data, 0o600)
		os.Chtimes(p, now, now.Add(time.Duration(i)*time.Second))
	}
	os.Symlink(filepath.Join(dir, "b-first.png"), filepath.Join(dir, "link.png"))
	var res orchestrator.AgentResult
	res.Result = a.reply
	return res, a.err
}

func TestBrowserRun(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	a := &shooter{reply: `{"results":[{"spec":3,"passed":true,"notes":"ok"}],"summary":"Fine."}`}
	tester := &Tester{Store: st, Runs: runctl.New(st), Runner: a, Browser: &browser.Browser{Server: "/bin/mcp", Chromium: "/bin/chromium"}}
	test := func() store.Run {
		t.Helper()
		id, err := tester.TestJob(ctx, store.Job{ID: 1, ProjectID: 1, SpecID: 3, SpecTitle: "A", SpecTest: "1. Look"}, store.Deployment{Env: store.EnvQA, URL: "http://qa"}, 1)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 500; i++ {
			if r, _ := st.Run(ctx, id); r.Status != "running" {
				time.Sleep(20 * time.Millisecond) // until the controller lets the agent go
				return r
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the run didn't end")
		return store.Run{}
	}
	names := func(run int64) string {
		var out []string
		for id := int64(1); id < 20; id++ {
			if p, err := st.Screenshot(ctx, 1, id); err == nil && p.RunID == run {
				out = append(out, p.Name+" "+p.MediaType)
			}
		}
		return strings.Join(out, ", ")
	}
	const want = "b-first.png image/png, a-second.png image/png"
	r := test()
	if got := names(r.ID); r.Status != "done" || got != want {
		t.Errorf("run %s, screenshots %q", r.Status, got)
	}
	if _, err := st.Screenshot(ctx, 99, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("another project's screenshot: %v", err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err := json.Unmarshal([]byte(a.mcpCo), &cfg); err != nil || cfg.MCPServers["browser"].Command != "/bin/mcp" {
		t.Errorf("config %s: %v", a.mcpCo, err)
	}
	if !strings.Contains(a.tools, "mcp__browser__browser_click,") || strings.Contains(a.tools, "run_code") ||
		!strings.Contains(a.tools, "mcp__browser2__browser_file_upload") || cfg.MCPServers["browser2"].Command != "/bin/mcp" {
		t.Errorf("tools %s", a.tools)
	}
	if !strings.Contains(a.system, "## Browser") || !strings.Contains(a.system, "390x844") || !strings.HasSuffix(a.system, outputContract) {
		t.Error("the system prompt lacks the browser guide or doesn't end with the contract")
	}

	// A failed run keeps its screenshots; without a browser there is none to offer.
	a.err, tester.Browser = errors.New("boom"), nil
	if r = test(); r.Status != "failed" || names(r.ID) != want {
		t.Errorf("failed run: %s %q", r.Status, names(r.ID))
	}
	if a.tools != Tools || a.mcpCo != "" || strings.Contains(a.system, "## Browser") {
		t.Errorf("without a browser: %s %s", a.tools, a.mcpCo)
	}
}
