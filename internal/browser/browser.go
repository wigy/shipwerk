// Package browser gives workspace agents a web browser: Playwright's MCP
// server driving a headless Chromium. The QA agent tests with it, and the
// coding agent looks at the pages it changes.
package browser

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
)

// Browser names the browser's programs. A nil *Browser is no browser.
type Browser struct {
	Server   string // the playwright-mcp program
	Chromium string
}

// Find finds the browser's programs on this machine (Chromium also through
// CHROME_BIN). It is nil when one is missing.
func Find() *Browser {
	server, err := exec.LookPath("playwright-mcp")
	if err != nil {
		return nil
	}
	for _, name := range []string{os.Getenv("CHROME_BIN"), "chromium", "chromium-browser", "google-chrome"} {
		if name == "" {
			continue
		}
		if path, err := exec.LookPath(name); err == nil {
			return &Browser{Server: server, Chromium: path}
		}
	}
	return nil
}

// allowed are the browser tools an agent may use. Left out are the ones
// that run the agent's own code outside the page or read local files
// (browser_run_code_unsafe, browser_file_upload, browser_drop).
var allowed = []string{"click", "close", "console_messages", "drag", "emulate_media", "evaluate", "fill_form",
	"find", "handle_dialog", "hover", "navigate", "navigate_back", "network_request", "network_requests", "press_key",
	"resize", "select_option", "snapshot", "tabs", "take_screenshot", "type", "wait_for"}

// Tools is the allowed-tools list base with the browser's added.
func (b *Browser) Tools(base string) string {
	if b == nil {
		return base
	}
	return base + ",mcp__browser__browser_" + strings.Join(allowed, ",mcp__browser__browser_")
}

// Config is the MCP configuration that gives a run the browser, with its
// screenshots in dir; empty without one. The profile is kept in memory, so
// each run starts signed out.
func (b *Browser) Config(dir string) string {
	if b == nil {
		return ""
	}
	c, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"browser": map[string]any{
		"command": b.Server,
		"args": []string{"--headless", "--isolated", "--executable-path", b.Chromium,
			"--viewport-size", "1280x800", "--output-dir", dir},
	}}})
	return string(c)
}
