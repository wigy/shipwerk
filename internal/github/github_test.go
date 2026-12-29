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

func TestCanWrite(t *testing.T) {
	for out, want := range map[string]bool{
		"HTTP/2.0 200 OK\r\n\r\n" + `{"permission":"admin"}`:         true,
		"HTTP/2.0 200 OK\r\n\r\n" + `{"permission":"write"}`:         true,
		"HTTP/2.0 200 OK\r\n\r\n" + `{"permission":"read"}`:          false,
		"HTTP/2.0 404 Not Found\r\n\r\n" + `{"message":"Not Found"}`: false,
	} {
		c, dir := fakeGH(t, out, 0)
		got, err := c.CanWrite(context.Background(), repo, "octocat")
		if err != nil || got != want {
			t.Errorf("%q: %v %v", out, got, err)
		}
		if a := read(t, filepath.Join(dir, "args")); !strings.Contains(a, "repos/example/shipwerk/collaborators/octocat/permission") {
			t.Errorf("args: %s", a)
		}
	}
	c, _ := fakeGH(t, "HTTP/2.0 403 Forbidden\r\n\r\n"+`{"message":"Must have push access"}`, 1)
	if ok, err := c.CanWrite(context.Background(), repo, "octocat"); ok || err == nil {
		t.Error("a refusal must be an error, not an answer")
	}
}

func TestComments(t *testing.T) {
	// The same reply serves all three lists: only submitted, non-approving
	// reviews count, so the state matters for that kind alone.
	c, _ := fakeGH(t, "HTTP/2.0 200 OK\r\n\r\n"+`[
		{"id":1,"body":"Fix it","user":{"login":"a","type":"User"},"state":"CHANGES_REQUESTED","path":"x.go","line":3},
		{"id":2,"body":"LGTM","user":{"login":"b","type":"Bot"},"state":"APPROVED","line":null},
		{"id":3,"body":"draft","user":{"login":"a","type":"User"},"state":"PENDING"},
		{"id":4,"body":" ","user":{"login":"a","type":"User"},"state":"COMMENTED"},
		{"id":5,"body":"gone","user":null,"state":"COMMENTED"}]`, 0)
	list, err := c.Comments(context.Background(), repo, 5)
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, x := range list {
		n[x.Kind]++
	}
	if n[CommentReview] != 1 || n[CommentIssue] != 3 || n[CommentLine] != 3 {
		t.Fatalf("%v", n)
	}
	if list[0].Line != 3 || list[0].Path != "x.go" || list[0].Bot || !list[1].Bot {
		t.Errorf("%+v", list[:2])
	}
}

// Logs with colours are read with new and old versions of gh, and a log that
// can't be read is never passed on as an empty one.
func TestFailedJobLogs(t *testing.T) {
	const ok = "printf 'HTTP/1.1 200 OK\\r\\nContent-Type: text/plain\\r\\n\\r\\n'\n"
	const log = ok + "printf '\\033[31m--- FAIL: TestX\\033[0m\\n\\033]0;t\\007exit 1\\n'\n"
	const refuse = ok + "echo 'the response contains terminal escape sequences' >&2; exit 1\n"
	for name, tc := range map[string]struct{ with, without, want string }{
		"new gh":     {log, refuse, "--- FAIL: TestX\nexit 1\n"},
		"old gh":     {"echo 'unknown flag: --allow-escape-sequences' >&2; exit 1\n", log, "--- FAIL: TestX\nexit 1\n"},
		"unreadable": {refuse, refuse, "(log not available: "},
		"empty":      {ok, ok, "(GitHub returned an empty log)"},
	} {
		bin := filepath.Join(t.TempDir(), "gh")
		script := "#!/bin/sh\ncase \"$*\" in\n*/runs/*) " + strings.Replace(ok, "text/plain", "application/json", 1) +
			`echo '{"jobs":[{"id":7,"name":"test","conclusion":"failure"},{"id":8,"name":"lint","conclusion":"success"}]}'` + "\n;;\n" +
			"*--allow-escape-sequences*)\n" + tc.with + ";;\n*)\n" + tc.without + ";;\nesac\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		logs, err := CLI{Bin: bin}.FailedJobLogs(context.Background(), repo, 3, 1000)
		if err != nil || len(logs) != 1 || !strings.HasPrefix(logs[0].Tail, tc.want) {
			t.Errorf("%s: %+v %v", name, logs, err)
		}
	}
}

func TestCreateRepo(t *testing.T) {
	for _, tc := range []struct {
		owner, path string
		private     bool
	}{
		{"Me", "user/repos", true},
		{"acme", "orgs/acme/repos", false},
	} {
		dir := t.TempDir()
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"" + dir + "/args\"\n" +
			"case \"$5\" in\n" +
			"user) printf 'HTTP/2.0 200 OK\\r\\n\\r\\n{\"login\":\"me\"}' ;;\n" +
			"*) cat > \"" + dir + "/stdin\"; printf 'HTTP/2.0 201 Created\\r\\n\\r\\n{}' ;;\n" +
			"esac\n"
		bin := filepath.Join(dir, "gh")
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := (CLI{Bin: bin}).CreateRepo(context.Background(), Repo{tc.owner, "app"}, tc.private); err != nil {
			t.Fatal(err)
		}
		if args := read(t, filepath.Join(dir, "args")); !strings.Contains(args, "POST\n"+tc.path+"\n") {
			t.Errorf("%s: args:\n%s", tc.owner, args)
		}
		want := `{"name":"app","private":false}`
		if tc.private {
			want = `{"name":"app","private":true}`
		}
		if in := read(t, filepath.Join(dir, "stdin")); in != want {
			t.Errorf("%s: stdin %s", tc.owner, in)
		}
	}
}

// GitHub's search by commit may miss a run that its latest runs have.
func TestWorkflowRuns(t *testing.T) {
	const reply = "printf 'HTTP/2.0 200 OK\\r\\n\\r\\n'; echo '"
	const none = `{"workflow_runs":[]}`
	const other = `{"workflow_runs":[{"id":1,"name":"CI","status":"completed","conclusion":"failure","head_sha":"bbb"}]}`
	const both = `{"workflow_runs":[{"id":1,"head_sha":"bbb"},{"id":2,"name":"CI","status":"completed","conclusion":"success","head_sha":"aaa"}]}`
	for name, tc := range map[string]struct {
		search, latest string
		want           CIResult
		calls          int
	}{
		"found":           {both, none, CIPassed, 1},
		"missed":          {none, both, CIPassed, 2},
		"none":            {none, none, CINone, 2},
		"only for others": {none, other, CINone, 2},
	} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "gh")
		script := "#!/bin/sh\necho x >> " + dir + "/calls\ncase \"$*\" in\n*head_sha=aaa*) " + reply + tc.search + "';;\n*) " + reply + tc.latest + "';;\nesac\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		runs, err := CLI{Bin: bin}.WorkflowRuns(context.Background(), repo, "aaa")
		if err != nil || Aggregate(runs) != tc.want {
			t.Errorf("%s: %+v %v", name, runs, err)
		}
		if n := strings.Count(read(t, filepath.Join(dir, "calls")), "x"); n != tc.calls {
			t.Errorf("%s: %d calls", name, n)
		}
	}
}
