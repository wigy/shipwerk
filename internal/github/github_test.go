package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGH writes a gh stand-in that records its arguments and stdin and
// prints the given --include output.
func fakeGH(t *testing.T, output string, exit int) (CLI, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "out"), []byte(output), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + dir + "/args\"\ncat > \"" + dir + "/stdin\"\ncat \"" + dir + "/out\"\necho 'gh: failed ghp_abcdefghijklmnopqrstuvwxyz' >&2\nexit " + string(rune('0'+exit)) + "\n"
	bin := filepath.Join(dir, "gh")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return CLI{Bin: bin}, dir
}

func read(t *testing.T, path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

var repo = Repo{"example", "shipwerk"}

func TestCreatePR(t *testing.T) {
	c, dir := fakeGH(t, "HTTP/2.0 201 Created\r\nContent-Type: application/json\r\n\r\n"+
		`{"number":5,"html_url":"https://github.com/example/shipwerk/pull/5","state":"open","head":{"ref":"b","sha":"abc"},"base":{"ref":"main"}}`, 0)
	pr, err := c.CreatePR(context.Background(), repo, "b", "main", "Title", "Body")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 5 || pr.HeadSHA != "abc" || pr.BaseRef != "main" || !strings.HasSuffix(pr.URL, "/pull/5") {
		t.Fatalf("%+v", pr)
	}
	args := read(t, filepath.Join(dir, "args"))
	if !strings.Contains(args, "--include\n--method\nPOST\nrepos/example/shipwerk/pulls\n--input\n-") {
		t.Errorf("args:\n%s", args)
	}
	if in := read(t, filepath.Join(dir, "stdin")); !strings.Contains(in, `"title":"Title"`) || !strings.Contains(in, `"head":"b"`) {
		t.Errorf("stdin: %s", in)
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		out       string
		status    int
		transient bool
		msg       string
	}{
		{"HTTP/2.0 403 Forbidden\r\n\r\n" + `{"message":"API rate limit exceeded for user"}`, 403, true, "rate limit"},
		{"HTTP/2.0 403 Forbidden\r\n\r\n" + `{"message":"Resource not accessible by integration"}`, 403, false, "not accessible"},
		{"HTTP/2.0 422 Unprocessable Entity\r\n\r\n" + `{"message":"Validation Failed","errors":[{"message":"A pull request already exists"}]}`, 422, false, "Validation Failed: A pull request already exists"},
		{"HTTP/2.0 502 Bad Gateway\r\n\r\n<html>bad gateway</html>", 502, true, "bad gateway"},
		{"HTTP/2.0 409 Conflict\r\n\r\n" + `{"message":"token ghp_abcdefghijklmnopqrstuvwxyz leaked"}`, 409, false, "[redacted]"},
	}
	for _, c := range cases {
		cli, _ := fakeGH(t, c.out, 1)
		_, err := cli.GetPR(context.Background(), repo, 1)
		if StatusOf(err) != c.status || IsTransient(err) != c.transient || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%d: %v (transient %v)", c.status, err, IsTransient(err))
		}
		if strings.Contains(err.Error(), "ghp_") {
			t.Error("token not redacted")
		}
	}
}

func TestNoResponse(t *testing.T) {
	cli, _ := fakeGH(t, "", 1)
	_, err := cli.GetPR(context.Background(), repo, 1)
	if err == nil || StatusOf(err) != 0 || !IsTransient(err) || strings.Contains(err.Error(), "ghp_") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("%v", err)
	}
	missing := CLI{Bin: filepath.Join(t.TempDir(), "nope")}
	_, err = missing.GetPR(context.Background(), repo, 1)
	if err == nil || IsTransient(err) {
		t.Fatalf("missing gh counted as transient: %v", err)
	}
}

func TestParseIncluded(t *testing.T) {
	out := "HTTP/1.1 307 Temporary Redirect\r\nLocation: x\r\n\r\nHTTP/2.0 200 OK\r\nA: b\r\n\r\nbody\nmore"
	status, body, err := parseIncluded([]byte(out))
	if err != nil || status != 200 || string(body) != "body\nmore" {
		t.Fatalf("%d %q %v", status, body, err)
	}
	status, body, err = parseIncluded([]byte("HTTP/2.0 204 No Content\r\n\r\n"))
	if err != nil || status != 204 || len(body) != 0 {
		t.Fatalf("204: %d %q %v", status, body, err)
	}
	if _, _, err := parseIncluded([]byte("garbage")); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestParseRepo(t *testing.T) {
	good := map[string]Repo{
		"https://github.com/wigy/shipwerk.git":    {"wigy", "shipwerk"},
		"https://github.com/wigy/shipwerk":        {"wigy", "shipwerk"},
		"https://user@github.com/wigy/ship.werk/": {"wigy", "ship.werk"},
		"git@github.com:wigy/shipwerk.git":        {"wigy", "shipwerk"},
		"ssh://git@github.com/wigy/shipwerk.git":  {"wigy", "shipwerk"},
	}
	for in, want := range good {
		if got, ok := ParseRepo(in); !ok || got != want {
			t.Errorf("%s: %v %v", in, got, ok)
		}
	}
	for _, in := range []string{"https://gitlab.com/a/b.git", "https://github.com/a", "/srv/git/a.git"} {
		if _, ok := ParseRepo(in); ok {
			t.Errorf("%s accepted", in)
		}
	}
}

func TestTail(t *testing.T) {
	if got := Tail("short", 100); got != "short" {
		t.Error(got)
	}
	got := Tail("line one\nline two\nline three", 14)
	if got != "…\nline three" {
		t.Errorf("%q", got)
	}
}
