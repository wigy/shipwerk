// Package github is Shipwerk's narrow view of GitHub: pull requests, Actions
// results and merging. Client is an interface so tests use a fake; CLI
// implements it with the GitHub CLI ("gh api"), which keeps credentials out
// of Shipwerk: they stay in gh's own login.
package github

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Repo names a GitHub repository.
type Repo struct{ Owner, Name string }

func (r Repo) String() string { return r.Owner + "/" + r.Name }

var remotePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^https?://(?:[^@/]+@)?github\.com/([^/]+)/([^/]+?)(?:\.git)?/?$`),
	regexp.MustCompile(`^(?:ssh://)?git@github\.com[:/]([^/]+)/([^/]+?)(?:\.git)?/?$`),
}

// ParseRepo finds the repository of a GitHub remote URL.
func ParseRepo(remote string) (Repo, bool) {
	for _, re := range remotePatterns {
		if m := re.FindStringSubmatch(strings.TrimSpace(remote)); m != nil {
			return Repo{m[1], m[2]}, true
		}
	}
	return Repo{}, false
}

// PR is a pull request.
type PR struct {
	Number         int
	URL            string
	State          string // open, closed
	Merged         bool
	Mergeable      *bool  // nil while GitHub is still computing it
	MergeableState string // e.g. clean, behind, dirty, blocked, unstable
	HeadSHA        string
	HeadRef        string
	BaseRef        string
	MergeCommitSHA string
}

// WorkflowRun is one GitHub Actions workflow run.
type WorkflowRun struct {
	ID         int64
	Name       string
	Status     string // queued, in_progress, completed, waiting, action_required, ...
	Conclusion string // success, failure, cancelled, skipped, timed_out, ... (when completed)
	HeadSHA    string
	URL        string
}

// JobLog is the end of a failed Actions job's log.
type JobLog struct {
	Name string
	URL  string
	Tail string
}

// Comment kinds: GitHub numbers each separately.
const (
	CommentIssue  = "issue"  // in the pull request's conversation
	CommentReview = "review" // the text of a submitted review
	CommentLine   = "line"   // on a line of the diff
)

// Comment is a comment on a pull request.
type Comment struct {
	Kind   string
	ID     int64
	Author string
	Bot    bool
	Body   string
	Path   string // line comments: the file
	Line   int    // and line, 0 if the line is gone
}

// Client is what Shipwerk needs from GitHub.
type Client interface {
	// FindPR returns the open pull request from head into base, if any.
	FindPR(ctx context.Context, r Repo, head, base string) (PR, bool, error)
	CreatePR(ctx context.Context, r Repo, head, base, title, body string) (PR, error)
	GetPR(ctx context.Context, r Repo, number int) (PR, error)
	// WorkflowRuns lists the Actions runs for exactly this commit.
	WorkflowRuns(ctx context.Context, r Repo, sha string) ([]WorkflowRun, error)
	// FailedJobLogs returns the ends of the logs of a run's failed jobs,
	// each at most maxBytes long.
	FailedJobLogs(ctx context.Context, r Repo, runID int64, maxBytes int) ([]JobLog, error)
	// RerunFailedJobs runs a finished run's failed jobs again.
	RerunFailedJobs(ctx context.Context, r Repo, runID int64) error
	// Merge squash-merges a pull request if its head is still sha.
	Merge(ctx context.Context, r Repo, number int, sha, title string) (string, error)
	// UpdateBranch merges the base into the pull request's branch.
	UpdateBranch(ctx context.Context, r Repo, number int, expectedHead string) error
	DeleteBranch(ctx context.Context, r Repo, branch string) error
	// Comments lists a pull request's comments of every kind. Approving
	// reviews' texts are left out: they ask for nothing.
	Comments(ctx context.Context, r Repo, number int) ([]Comment, error)
	// CanWrite reports whether a user may push to the repository.
	CanWrite(ctx context.Context, r Repo, login string) (bool, error)
}

// Error is an HTTP error from the GitHub API.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("GitHub API: %s (HTTP %d)", e.Message, e.Status) }

// Transient reports whether retrying later may help: rate limits and server
// errors.
func (e *Error) Transient() bool {
	if e.Status == 429 || e.Status >= 500 {
		return true
	}
	return e.Status == 403 && strings.Contains(strings.ToLower(e.Message), "rate limit")
}

// StatusOf returns err's HTTP status, or 0 if it isn't an API error.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// IsTransient reports whether err may go away when retried: rate limits,
// server errors and failures to reach GitHub at all, but not API refusals or
// a missing gh command.
func IsTransient(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Transient()
	}
	var ee *exec.Error
	return !errors.As(err, &ee) && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission)
}

var tokenPattern = regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})\b`)

// Redact removes anything that looks like a GitHub token.
func Redact(s string) string { return tokenPattern.ReplaceAllString(s, "[redacted]") }

// CLI talks to the GitHub API through the gh command.
type CLI struct {
	Bin     string        // default "gh"
	Timeout time.Duration // per call; default 2 minutes
}

// api calls one REST endpoint. body, if not nil, is sent as JSON; flags are
// more flags for gh api.
func (c CLI) api(ctx context.Context, method, path string, body any, flags ...string) ([]byte, error) {
	bin := c.Bin
	if bin == "" {
		bin = "gh"
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := append([]string{"api", "--include", "--method", method, path}, flags...)
	cmd := exec.CommandContext(ctx, bin, args...)
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		cmd.Args = append(cmd.Args, "--input", "-")
		cmd.Stdin = bytes.NewReader(b)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	status, respBody, perr := parseIncluded(stdout.Bytes())
	if perr != nil {
		msg := strings.TrimSpace(stderr.String())
		if runErr == nil {
			runErr = perr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("gh api %s %s: %w: %s", method, path, runErr, Redact(msg))
	}
	if status >= 300 {
		var e struct {
			Message string `json:"message"`
			Errors  []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		json.Unmarshal(respBody, &e)
		msg := e.Message
		for _, x := range e.Errors {
			if x.Message != "" {
				msg += ": " + x.Message
			}
		}
		if msg == "" {
			msg = strings.TrimSpace(string(respBody))
		}
		return nil, &Error{Status: status, Message: Redact(msg)}
	}
	if runErr != nil { // GitHub answered, but gh didn't pass it (all) on
		return nil, fmt.Errorf("gh api %s %s: %w: %s", method, path, runErr, Redact(strings.TrimSpace(stderr.String())))
	}
	return respBody, nil
}

// parseIncluded splits "gh api --include" output into the final response's
// status and body (redirects print several header blocks).
func parseIncluded(out []byte) (int, []byte, error) {
	r := bufio.NewReader(bytes.NewReader(out))
	status := 0
	for {
		line, err := r.ReadString('\n')
		if err != nil && line == "" {
			if status == 0 {
				return 0, nil, errors.New("no HTTP response")
			}
			return status, nil, nil
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "HTTP/") {
			f := strings.Fields(line)
			if len(f) < 2 {
				return 0, nil, errors.New("bad status line")
			}
			status, err = strconv.Atoi(f[1])
			if err != nil {
				return 0, nil, err
			}
			continue
		}
		if line == "" && status != 0 {
			// End of headers. Another block follows after a redirect.
			rest, _ := io.ReadAll(r)
			if bytes.HasPrefix(rest, []byte("HTTP/")) {
				r = bufio.NewReader(bytes.NewReader(rest))
				continue
			}
			return status, rest, nil
		}
	}
}

type prJSON struct {
	Number         int    `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Head           struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (p prJSON) pr() PR {
	return PR{Number: p.Number, URL: p.HTMLURL, State: p.State, Merged: p.Merged, Mergeable: p.Mergeable,
		MergeableState: p.MergeableState, HeadSHA: p.Head.SHA, HeadRef: p.Head.Ref, BaseRef: p.Base.Ref,
		MergeCommitSHA: p.MergeCommitSHA}
}

func repoPath(r Repo) string {
	return "repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name)
}

func (c CLI) FindPR(ctx context.Context, r Repo, head, base string) (PR, bool, error) {
	q := url.Values{"head": {r.Owner + ":" + head}, "base": {base}, "state": {"open"}}
	b, err := c.api(ctx, "GET", repoPath(r)+"/pulls?"+q.Encode(), nil)
	if err != nil {
		return PR{}, false, err
	}
	var prs []prJSON
	if err := json.Unmarshal(b, &prs); err != nil {
		return PR{}, false, err
	}
	if len(prs) == 0 {
		return PR{}, false, nil
	}
	return prs[0].pr(), true, nil
}

func (c CLI) CreatePR(ctx context.Context, r Repo, head, base, title, body string) (PR, error) {
	b, err := c.api(ctx, "POST", repoPath(r)+"/pulls", map[string]any{"title": title, "head": head, "base": base, "body": body})
	if err != nil {
		return PR{}, err
	}
	var p prJSON
	err = json.Unmarshal(b, &p)
	return p.pr(), err
}

func (c CLI) GetPR(ctx context.Context, r Repo, number int) (PR, error) {
	b, err := c.api(ctx, "GET", fmt.Sprintf("%s/pulls/%d", repoPath(r), number), nil)
	if err != nil {
		return PR{}, err
	}
	var p prJSON
	err = json.Unmarshal(b, &p)
	return p.pr(), err
}

// WorkflowRuns asks for the commit's runs. GitHub's search by commit now and
// then finds nothing for a run that exists, so an empty answer counts only
// when the repository's latest runs have none for the commit either.
func (c CLI) WorkflowRuns(ctx context.Context, r Repo, sha string) ([]WorkflowRun, error) {
	runs, err := c.workflowRuns(ctx, r, sha, "&head_sha="+url.QueryEscape(sha))
	if err != nil || len(runs) > 0 {
		return runs, err
	}
	return c.workflowRuns(ctx, r, sha, "")
}

// workflowRuns lists the commit's runs among the latest 100 that match filter.
func (c CLI) workflowRuns(ctx context.Context, r Repo, sha, filter string) ([]WorkflowRun, error) {
	b, err := c.api(ctx, "GET", repoPath(r)+"/actions/runs?per_page=100"+filter, nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Runs []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HeadSHA    string `json:"head_sha"`
			HTMLURL    string `json:"html_url"`
		} `json:"workflow_runs"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		return nil, err
	}
	var out []WorkflowRun
	for _, x := range resp.Runs {
		if x.HeadSHA != sha {
			continue // results for other commits are ignored
		}
		out = append(out, WorkflowRun{ID: x.ID, Name: x.Name, Status: x.Status, Conclusion: x.Conclusion, HeadSHA: x.HeadSHA, URL: x.HTMLURL})
	}
	return out, nil
}

func (c CLI) FailedJobLogs(ctx context.Context, r Repo, runID int64, maxBytes int) ([]JobLog, error) {
	b, err := c.api(ctx, "GET", fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100", repoPath(r), runID), nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Jobs []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		return nil, err
	}
	var out []JobLog
	for _, j := range resp.Jobs {
		if j.Conclusion != "failure" && j.Conclusion != "timed_out" && j.Conclusion != "cancelled" {
			continue
		}
		l := JobLog{Name: j.Name, URL: j.HTMLURL}
		text, err := c.jobLog(ctx, r, j.ID)
		switch {
		case err != nil:
			l.Tail = "(log not available: " + err.Error() + ")"
		case strings.TrimSpace(text) == "":
			l.Tail = "(GitHub returned an empty log)"
		default:
			l.Tail = Tail(text, maxBytes)
		}
		out = append(out, l)
	}
	return out, nil
}

// Tail returns at most max bytes from the end of s, starting at a line.
func Tail(s string, max int) string {
	s = Redact(s)
	if len(s) <= max {
		return s
	}
	s = s[len(s)-max:]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < len(s)-1 {
		s = s[i+1:]
	}
	return "…\n" + s
}

// jobLog is a job's log without terminal escape sequences. Newer versions
// of gh refuse to print those without a flag that older ones don't know.
func (c CLI) jobLog(ctx context.Context, r Repo, jobID int64) (string, error) {
	path := fmt.Sprintf("%s/actions/jobs/%d/logs", repoPath(r), jobID)
	b, err := c.api(ctx, "GET", path, nil, "--allow-escape-sequences")
	if err != nil && strings.Contains(err.Error(), "unknown flag") {
		b, err = c.api(ctx, "GET", path, nil)
	}
	return escapes.ReplaceAllString(string(b), ""), err
}

// escapes are terminal escape sequences: colours and other CSI sequences,
// OSC sequences (titles, links), and a stray escape character.
var escapes = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b\n]*(?:\x07|\x1b\\\\)|\x1b")

func (c CLI) RerunFailedJobs(ctx context.Context, r Repo, runID int64) error {
	_, err := c.api(ctx, "POST", fmt.Sprintf("%s/actions/runs/%d/rerun-failed-jobs", repoPath(r), runID), nil)
	return err
}

func (c CLI) Merge(ctx context.Context, r Repo, number int, sha, title string) (string, error) {
	b, err := c.api(ctx, "PUT", fmt.Sprintf("%s/pulls/%d/merge", repoPath(r), number),
		map[string]any{"merge_method": "squash", "sha": sha, "commit_title": title})
	if err != nil {
		return "", err
	}
	var resp struct {
		SHA string `json:"sha"`
	}
	err = json.Unmarshal(b, &resp)
	return resp.SHA, err
}

func (c CLI) UpdateBranch(ctx context.Context, r Repo, number int, expectedHead string) error {
	_, err := c.api(ctx, "PUT", fmt.Sprintf("%s/pulls/%d/update-branch", repoPath(r), number),
		map[string]any{"expected_head_sha": expectedHead})
	return err
}

func (c CLI) DeleteBranch(ctx context.Context, r Repo, branch string) error {
	_, err := c.api(ctx, "DELETE", repoPath(r)+"/git/refs/heads/"+branch, nil)
	return err
}

type commentJSON struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User *struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"` // null for deleted accounts
	State string `json:"state"` // reviews
	Path  string `json:"path"`  // line comments
	Line  int    `json:"line"`
}

func (c CLI) Comments(ctx context.Context, r Repo, number int) ([]Comment, error) {
	var out []Comment
	for _, k := range []struct{ kind, path string }{
		{CommentIssue, fmt.Sprintf("%s/issues/%d/comments", repoPath(r), number)},
		{CommentReview, fmt.Sprintf("%s/pulls/%d/reviews", repoPath(r), number)},
		{CommentLine, fmt.Sprintf("%s/pulls/%d/comments", repoPath(r), number)},
	} {
		for page := 1; ; page++ {
			b, err := c.api(ctx, "GET", fmt.Sprintf("%s?per_page=100&page=%d", k.path, page), nil)
			if err != nil {
				return nil, err
			}
			var list []commentJSON
			if err := json.Unmarshal(b, &list); err != nil {
				return nil, err
			}
			for _, x := range list {
				if strings.TrimSpace(x.Body) == "" || x.User == nil ||
					k.kind == CommentReview && x.State != "COMMENTED" && x.State != "CHANGES_REQUESTED" {
					continue
				}
				out = append(out, Comment{Kind: k.kind, ID: x.ID, Author: x.User.Login, Bot: x.User.Type == "Bot",
					Body: x.Body, Path: x.Path, Line: x.Line})
			}
			if len(list) < 100 {
				break
			}
		}
	}
	return out, nil
}

func (c CLI) CanWrite(ctx context.Context, r Repo, login string) (bool, error) {
	b, err := c.api(ctx, "GET", repoPath(r)+"/collaborators/"+url.PathEscape(login)+"/permission", nil)
	if StatusOf(err) == 404 {
		return false, nil // no such user
	}
	if err != nil {
		return false, err
	}
	var resp struct {
		Permission string `json:"permission"` // admin, write (also maintain), read (also triage) or none
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		return false, err
	}
	return resp.Permission == "admin" || resp.Permission == "write", nil
}

// CreateRepo creates an empty repository, private or public: under the
// signed-in user's account when the owner is that user, else in the owner
// organization.
func (c CLI) CreateRepo(ctx context.Context, r Repo, private bool) error {
	b, err := c.api(ctx, "GET", "user", nil)
	if err != nil {
		return err
	}
	var me struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(b, &me); err != nil {
		return err
	}
	path := "orgs/" + url.PathEscape(r.Owner) + "/repos"
	if strings.EqualFold(me.Login, r.Owner) {
		path = "user/repos"
	}
	_, err = c.api(ctx, "POST", path, map[string]any{"name": r.Name, "private": private})
	return err
}
