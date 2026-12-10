package localdev

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/llm"
)

// fakeCLI writes a stand-in for the claude binary that records its arguments,
// working directory and stdin, then prints the given JSON.
func fakeCLI(t *testing.T, output string) (bin, logDir string) {
	t.Helper()
	logDir = t.TempDir()
	bin = filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > " + logDir + "/args\n" +
		"pwd > " + logDir + "/pwd\n" +
		"cat > " + logDir + "/stdin\n" +
		"cat <<'EOF'\n" + output + "\nEOF\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, logDir
}

func server(t *testing.T, bin string) *llm.Client {
	h := New(1)
	h.Binary = bin
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &llm.Client{BaseURL: srv.URL}
}

func read(t *testing.T, path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMessages(t *testing.T) {
	bin, logs := fakeCLI(t, `{"type":"result","subtype":"success","is_error":false,"result":"# Plan","stop_reason":"end_turn","session_id":"ab-cd","usage":{"input_tokens":3,"cache_creation_input_tokens":10,"output_tokens":5}}`)
	c := server(t, bin)

	res, err := c.Messages(context.Background(), llm.Request{
		Model: "claude-x", MaxTokens: 100, System: "be a planner",
		Messages: []llm.Message{{Role: "user", Content: "the vision"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "# Plan" || res.Type != "message" || res.Role != "assistant" ||
		res.ID != "msg_local_abcd" || res.Usage.InputTokens != 13 || res.Usage.OutputTokens != 5 {
		t.Fatalf("response: %+v", res)
	}
	args := read(t, logs+"/args")
	for _, want := range []string{"-p\n", "--model\nclaude-x\n", "--system-prompt\nbe a planner\n", "--tools\n\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("args missing %q:\n%s", want, args)
		}
	}
	if got := read(t, logs+"/stdin"); got != "the vision" {
		t.Errorf("stdin = %q", got)
	}
	dir := strings.TrimSpace(read(t, logs+"/pwd"))
	if !strings.Contains(filepath.Base(dir), "shipwerk-localdev-") {
		t.Errorf("not run in an isolated dir: %s", dir)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("temp dir not removed: %s", dir)
	}
}

func TestConversationIsFlattened(t *testing.T) {
	bin, logs := fakeCLI(t, `{"type":"result","subtype":"success","result":"ok"}`)
	c := server(t, bin)
	_, err := c.Messages(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{
		{Role: "user", Content: "q1"}, {Role: "assistant", Content: "a1"}, {Role: "user", Content: "q2"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if args := read(t, logs+"/args"); !strings.Contains(args, "--system-prompt\n"+defaultSystem+"\n") {
		t.Errorf("no default system prompt:\n%s", args)
	}
	if in := read(t, logs+"/stdin"); !strings.Contains(in, "<assistant>\na1\n</assistant>") ||
		!strings.HasSuffix(strings.TrimSpace(in), "Output only the reply.") {
		t.Errorf("stdin = %q", in)
	}
}

func TestCLIErrorBecomesAPIError(t *testing.T) {
	bin, _ := fakeCLI(t, `{"type":"result","subtype":"success","is_error":true,"result":"unknown model"}`)
	c := server(t, bin)
	_, err := c.Messages(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Content: "x"}}})
	var apiErr llm.APIError
	if !errors.As(err, &apiErr) || apiErr.Type != "api_error" || !strings.Contains(apiErr.Message, "unknown model") {
		t.Fatalf("err = %v", err)
	}
}

func TestRejectsBrowserStyleRequests(t *testing.T) {
	h := New(1)
	h.Binary = "/nonexistent"
	for name, hdr := range map[string]map[string]string{
		"text/plain":     {"Content-Type": "text/plain", "anthropic-version": llm.APIVersion},
		"no api version": {"Content-Type": "application/json"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{}`))
		r.RemoteAddr = "127.0.0.1:1234"
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{}`))
	r.RemoteAddr = "192.0.2.1:1234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("remote caller: status %d", w.Code)
	}
}
