package orchestrator

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/browser"
)

// The coding agent gets the browser, with a folder for screenshots outside
// the worktree; the review agent doesn't.
func TestCoderBrowser(t *testing.T) {
	for _, with := range []bool{true, false} {
		e := setup(t)
		if with {
			e.o.Browser = &browser.Browser{Server: "/bin/mcp", Chromium: "/bin/chromium"}
		}
		sp := e.approvedSpec(t, "pages", "Show a page")
		e.agentModes(t, "coder", "commit")
		e.agentModes(t, "reviewer", "approve")
		e.settle(t, e.createJob(t, sp), time.Minute)
		args := func(role string) string {
			b, err := os.ReadFile(filepath.Join(e.dir, "args-"+role))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		coder, prompt := args("coder"), e.prompt("coder")
		if got := strings.Contains(coder, "mcp__browser__browser_take_screenshot") && strings.Contains(coder, "--mcp-config"); got != with {
			t.Errorf("browser %v: args %s", with, coder)
		}
		if strings.Contains(coder, "browser2") || strings.Contains(coder, "file_upload") {
			t.Error("the coding agent got the tester's tools")
		}
		if strings.Contains(args("reviewer"), "mcp__browser") {
			t.Error("the review agent got the browser")
		}
		if !strings.Contains(prompt, "# Pages people see") || strings.Contains(prompt, "You have no browser here") == with {
			t.Errorf("browser %v: prompt %s", with, prompt)
		}
		if !with {
			continue
		}
		m := regexp.MustCompile("only under `([^`]+)`").FindStringSubmatch(prompt)
		if m == nil || !strings.Contains(coder, m[1]) || strings.HasPrefix(m[1], e.dir) {
			t.Fatalf("screenshot folder %v", m)
		}
		if _, err := os.Stat(m[1]); !os.IsNotExist(err) {
			t.Errorf("the folder is still there: %v", err)
		}
	}
}
