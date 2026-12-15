package orchestrator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// testCmdLine is how the coding agent reports the test command of a
// repository that has none set (testsSection asks for it). The backticks are
// required, so prose is never run as a command.
var testCmdLine = regexp.MustCompile("(?mi)^[ \\t>*_-]*test command[*_]*:[*_]*[ \\t]*`([^`\\r\\n]+)`")

// reportedTestCmd is the test command in the coding agent's reply, the last
// one if it gives several; empty if it gives none.
func reportedTestCmd(reply string) string {
	m := testCmdLine.FindAllStringSubmatch(reply, -1)
	if len(m) == 0 {
		return ""
	}
	cmd := strings.TrimSpace(m[len(m)-1][1])
	if strings.EqualFold(cmd, "none") {
		return ""
	}
	return cmd
}

var makeTestTarget = regexp.MustCompile(`(?m)^test[ \t]*:([^=]|$)`)

// detectTestCmd works out the test command from the files in the root of
// dir: a Makefile's test target, else the one toolchain found there. It is
// empty when nothing is found or several toolchains leave it ambiguous.
func detectTestCmd(dir string) string {
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil && makeTestTarget.Match(b) {
			return "make test"
		}
	}
	var found []string
	if has("go.mod") {
		found = append(found, "go test ./...")
	}
	if has("Cargo.toml") {
		found = append(found, "cargo test")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		// npm init's placeholder script only prints "no test specified".
		if json.Unmarshal(b, &pkg) == nil && pkg.Scripts["test"] != "" && !strings.Contains(pkg.Scripts["test"], "no test specified") {
			switch {
			case has("pnpm-lock.yaml"):
				found = append(found, "pnpm install --frozen-lockfile && pnpm test")
			case has("yarn.lock"):
				found = append(found, "yarn install && yarn test")
			case has("package-lock.json"):
				found = append(found, "npm ci && npm test")
			default:
				found = append(found, "npm install && npm test")
			}
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}
