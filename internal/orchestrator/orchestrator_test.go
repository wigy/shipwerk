package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// fakeClaude stands in for the Claude Code CLI. It records its arguments and
// prompt, then takes its next behaviour from the first line of
// $FAKE_DIR/coder or $FAKE_DIR/reviewer (the review agent is recognized by
// its read-only tools):
//   - coder: commit (a new file), dirty (leave a file uncommitted), nothing, sleep,
//     merge (main, resolving conflicts), halfmerge (leaving them)
//     (its reply is $FAKE_DIR/coder-result, JSON-escaped, if that exists)
//   - reviewer: approve, changes, garbage, modify (change a file)
const fakeClaude = `#!/bin/sh
case "$*" in *"Bash(git diff"*) role=reviewer ;; *) role=coder ;; esac
printf '%s\n' "$@" > "$FAKE_DIR/args-$role"
cat > "$FAKE_DIR/prompt-$role"
pwd > "$FAKE_DIR/cwd"
mode=$(head -n 1 "$FAKE_DIR/$role" 2>/dev/null)
[ -n "$mode" ] && sed -i 1d "$FAKE_DIR/$role"
echo '{"type":"system","subtype":"init"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"Working on it"},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}'
echo '{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"boom"}]}}'
result="Added the feature."
[ "$role" = coder ] && [ -f "$FAKE_DIR/coder-result" ] && result=$(cat "$FAKE_DIR/coder-result")
case "$mode" in
commit) n=$(date +%s%N); echo "$n" > "f-$n.txt" && git add . && git commit -q -m "Change $n" ;;
dirty) echo hi > left.txt ;;
huge) head -c 500000 /dev/zero | tr '\0' 'x' | fold -w 80 > huge.txt; git add . && git commit -q -m Huge ;;
locks) head -c 500000 /dev/zero | tr '\0' 'x' | fold -w 80 > package-lock.json; echo y > y.txt; git add . && git commit -q -m Locks ;;
shrink) git rm -q huge.txt && echo y > y.txt && git add . && git commit -q -m Smaller ;;
attached) d=$(sed -n 's/.*They are in .\(\/[^ ]*request\).,.*/\1/p' "$FAKE_DIR/prompt-coder"); grep -q '"seq":10' "$d/state-10.json" && result="read 10"; echo x > x.txt && git add . && git commit -q -m x ;;
merge) git merge -q origin/main; for f in $(git diff --name-only --diff-filter=U); do echo merged > "$f"; done; git add -A; git commit -q -m Merged ;;
halfmerge) git merge -q origin/main ;;
sleep) sleep 30 ;;
approve) result='Looks right.\n{\"verdict\":\"approve\",\"summary\":\"Implements the spec.\",\"findings\":[]}' ;;
changes) result='Two problems.\n{\"verdict\":\"changes_requested\",\"summary\":\"Missing test.\",\"findings\":[{\"file\":\"a.go\",\"line\":3,\"text\":\"no test\"}]}' ;;
garbage) result='I think it is fine.' ;;
modify) echo x > reviewer.txt; result='{\"verdict\":\"approve\",\"summary\":\"ok\",\"findings\":[]}' ;;
esac
printf '{"type":"result","subtype":"success","is_error":false,"result":"%s","num_turns":3,"total_cost_usd":0.25,"usage":{"input_tokens":10,"output_tokens":20}}\n' "$result"
`

// fakeGitHub records calls and answers from its fields.
type fakeGitHub struct {
	mu        sync.Mutex
	calls     []string
	prs       map[int]*github.PR
	next      int
	runs      map[string][]github.WorkflowRun // by head sha
	createErr error
	mergeErr  error // returned once
	comments  []github.Comment
	writers   map[string]bool
}

func (f *fakeGitHub) call(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fakeGitHub) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeGitHub) FindPR(ctx context.Context, r github.Repo, head, base string) (github.PR, bool, error) {
	f.call("find %s %s", head, base)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, pr := range f.prs {
		if pr.HeadRef == head && pr.State == "open" {
			return *pr, true, nil
		}
	}
	return github.PR{}, false, nil
}

func (f *fakeGitHub) CreatePR(ctx context.Context, r github.Repo, head, base, title, body string) (github.PR, error) {
	f.call("create %s %s %s", head, base, title)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return github.PR{}, f.createErr
	}
	f.next++
	yes := true
	pr := &github.PR{Number: f.next, URL: fmt.Sprintf("https://github.com/%s/pull/%d", r, f.next), State: "open",
		HeadRef: head, BaseRef: base, Mergeable: &yes, MergeableState: "clean"}
	f.prs[f.next] = pr
	return *pr, nil
}

// GetPR reports the head the branch has in the bare origin repository,
// unless the test set one.
func (f *fakeGitHub) GetPR(ctx context.Context, r github.Repo, number int) (github.PR, error) {
	f.call("get %d", number)
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[number]
	if !ok {
		return github.PR{}, &github.Error{Status: 404, Message: "Not Found"}
	}
	cp := *pr
	if cp.HeadSHA == "" {
		out, _ := exec.Command("git", "-C", os.Getenv("FAKE_ORIGIN"), "rev-parse", "refs/heads/"+pr.HeadRef).Output()
		cp.HeadSHA = strings.TrimSpace(string(out))
	}
	return cp, nil
}

func (f *fakeGitHub) WorkflowRuns(ctx context.Context, r github.Repo, sha string) ([]github.WorkflowRun, error) {
	f.call("runs %s", sha)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[sha], nil
}

func (f *fakeGitHub) FailedJobLogs(ctx context.Context, r github.Repo, runID int64, max int) ([]github.JobLog, error) {
	f.call("logs %d", runID)
	return []github.JobLog{{Name: "test", Tail: "--- FAIL: TestThing\nexpected 1, got 2"}}, nil
}

func (f *fakeGitHub) RerunFailedJobs(ctx context.Context, r github.Repo, runID int64) error {
	f.call("rerun %d", runID)
	return nil
}

func (f *fakeGitHub) Merge(ctx context.Context, r github.Repo, number int, sha, title string) (string, error) {
	f.call("merge %d %s", number, sha)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.mergeErr; err != nil {
		f.mergeErr = nil
		return "", err
	}
	f.prs[number].Merged = true
	return "m" + sha[:7], nil
}

func (f *fakeGitHub) UpdateBranch(ctx context.Context, r github.Repo, number int, expectedHead string) error {
	f.call("update %d %s", number, expectedHead)
	return nil
}

func (f *fakeGitHub) DeleteBranch(ctx context.Context, r github.Repo, branch string) error {
	f.call("delete %s", branch)
	return nil
}

func (f *fakeGitHub) Comments(ctx context.Context, r github.Repo, number int) ([]github.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]github.Comment(nil), f.comments...), nil
}

func (f *fakeGitHub) CanWrite(ctx context.Context, r github.Repo, login string) (bool, error) {
	f.call("permission %s", login)
	return f.writers[login], nil
}

func (f *fakeGitHub) setPR(number int, change func(pr *github.PR)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.prs[number])
}

func (f *fakeGitHub) setRuns(sha string, runs ...github.WorkflowRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[sha] = runs
}

type env struct {
	st       *store.Store
	o        *Orchestrator
	gh       *fakeGitHub
	runs     *runctl.Controller
	dir      string
	origin   string
	checkout string
	wigy     store.Actor
	clock    *time.Time
}

func setup(t *testing.T) env {
	t.Helper()
	ctx := context.Background()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_GLOBAL": "/dev/null"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	origin := filepath.Join(dir, "origin.git")
	checkout := filepath.Join(dir, "checkout")
	seed := filepath.Join(dir, "seed")
	// The repository has a CI workflow, so the ci stage waits for GitHub.
	for i, args := range [][]string{{"init", "-q", "--bare", "-b", "main", origin},
		{"init", "-q", "-b", "main", seed},
		{"-C", seed, "add", "."},
		{"-C", seed, "commit", "-q", "-m", "init"},
		{"-C", seed, "push", "-q", origin, "main"},
		{"clone", "-q", origin, checkout}} {
		if i == 2 {
			os.MkdirAll(filepath.Join(seed, ".github", "workflows"), 0o755)
			os.WriteFile(filepath.Join(seed, ".github", "workflows", "ci.yml"), []byte("on: push\n"), 0o644)
		}
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	fake := filepath.Join(dir, "claude")
	if err := os.WriteFile(fake, []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("FAKE_ORIGIN", origin)

	st, err := store.Open(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	wigy, _ := st.ActorByName(ctx, "wigy")
	repos, _ := st.Repositories(ctx, 1)
	r := repos[0]
	if err := st.SetCheckout(ctx, r.ID, checkout, ""); err != nil {
		t.Fatal(err)
	}
	r.URL = "https://github.com/example/shipwerk.git" // the checkout's origin is the bare repository
	// The tests pass unless a test creates $FAKE_DIR/tests-fail.
	r.TestCmd = `test ! -e "$FAKE_DIR/tests-fail" || { echo "FAIL: TestThing"; exit 1; }`
	if err := st.UpdateRepository(ctx, r, wigy.ID); err != nil {
		t.Fatal(err)
	}
	runs := runctl.New(st)
	o := New(st, runs, filepath.Join(dir, "worktrees"))
	o.Claude = fake
	gh := &fakeGitHub{prs: map[int]*github.PR{}, runs: map[string][]github.WorkflowRun{}}
	o.GitHub = gh
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	o.Now = func() time.Time { return clock }
	e := env{st: st, o: o, gh: gh, runs: runs, dir: dir, origin: origin, checkout: checkout, wigy: wigy, clock: &clock}
	o.Now = func() time.Time { return *e.clock }
	return e
}

// agentModes queues the fake agents' next behaviours.
func (e env) agentModes(t *testing.T, role string, modes ...string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(e.dir, role), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, m := range modes {
		fmt.Fprintln(f, m)
	}
}

func (e env) prompt(role string) string {
	b, _ := os.ReadFile(filepath.Join(e.dir, "prompt-"+role))
	return string(b)
}

func (e env) setCheckpoint(t *testing.T, key, mode string) {
	t.Helper()
	if err := e.st.SetCheckpoint(context.Background(), key, mode, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
}

func (e env) overrideCheckpoint(t *testing.T, key, mode string) {
	t.Helper()
	if err := e.st.SetProjectCheckpoint(context.Background(), 1, key, mode, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
}

func (e env) approvedSpec(t *testing.T, key, title string) store.Spec {
	t.Helper()
	return e.testedSpec(t, key, title, "")
}

// testedSpec is an approved spec with a manual testing section.
func (e env) testedSpec(t *testing.T, key, title, test string) store.Spec {
	t.Helper()
	ctx := context.Background()
	writer, _ := e.st.Agent(ctx, "module_to_specs")
	planner, _ := e.st.Agent(ctx, "vision_to_plan")
	mods, _ := e.st.Modules(ctx, 1)
	var m store.Module
	for _, x := range mods {
		if x.Key == key {
			m = x
		}
	}
	if m.ID == 0 {
		mods = append(mods, store.Module{Key: key, Title: key})
		pr, err := e.st.StartRun(ctx, 1, planner, 0, e.wigy.ID, "p")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.st.ApplyPlan(ctx, 1, pr, planner.ActorID, store.Plan{Modules: mods}, "", 0, 0); err != nil {
			t.Fatal(err)
		}
		mods, _ = e.st.Modules(ctx, 1)
		for _, x := range mods {
			if x.Key == key {
				m = x
			}
		}
	}
	run, err := e.st.StartRun(ctx, 1, writer, m.ID, e.wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplySpecs(ctx, 1, run, writer.ActorID, m, []store.Spec{{Title: title, BodyMD: "Do it.", TestMD: test}}, nil, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	specs, _ := e.st.ModuleSpecs(ctx, 1, key)
	sp := specs[len(specs)-1]
	if err := e.st.DecideSpec(ctx, 1, sp.ID, store.SpecApprove, "", 0, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	return sp
}

func (e env) createJob(t *testing.T, sp store.Spec) int64 {
	t.Helper()
	id, err := e.st.CreateJob(context.Background(), 1, sp.ID, 1, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// settle runs steps until the job stops moving on its own: it waits for a
// person, ends, or waits for a check later than maxAdvance from now (the
// clock is advanced to make earlier checks due).
func (e env) settle(t *testing.T, id int64, maxAdvance time.Duration) store.Job {
	t.Helper()
	ctx := context.Background()
	start := *e.clock
	for range 300 {
		e.o.Dispatch(ctx)
		e.o.Wait()
		j := e.job(t, id)
		if j.Status != store.JobQueued {
			return j
		}
		next, ok := parseTime(j.NextCheckAt)
		if !ok {
			continue
		}
		if next.Sub(start) > maxAdvance {
			return j
		}
		if next.After(*e.clock) {
			*e.clock = next
		}
	}
	t.Fatal("job did not settle")
	return store.Job{}
}

func (e env) job(t *testing.T, id int64) store.Job {
	t.Helper()
	j, err := e.st.Job(context.Background(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// passCI makes CI succeed for the job's current head.
func (e env) passCI(t *testing.T, id int64) {
	j := e.job(t, id)
	e.gh.setRuns(j.HeadCommit, github.WorkflowRun{ID: 1, Name: "test", Status: "completed", Conclusion: "success", HeadSHA: j.HeadCommit})
}

func (e env) act(t *testing.T, id int64, action, note string) {
	t.Helper()
	if err := e.o.Act(context.Background(), 1, id, e.wigy.ID, action, note); err != nil {
		t.Fatalf("%s: %v", action, err)
	}
}

func (e env) events(id int64) string {
	evs, _ := e.st.JobEvents(context.Background(), id)
	var b strings.Builder
	for _, ev := range evs {
		fmt.Fprintf(&b, "%s/%s/%s: %s\n", ev.Stage, ev.Kind, ev.Actor, ev.Message)
	}
	return b.String()
}

func TestPipelineToMerge(t *testing.T) {
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "Add feature")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)

	// Implement, review, publish; then CI hasn't started yet.
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageCI || j.Status != store.JobQueued || j.PRNumber != 1 || j.ReviewedHead != j.HeadCommit {
		t.Fatalf("before CI: %s %s pr %d %s\n%s", j.Stage, j.Status, j.PRNumber, j.Reason, e.events(id))
	}
	if !strings.Contains(e.prompt("coder"), "# Spec to implement: Add feature") {
		t.Error("coder prompt lacks the spec")
	}
	if !strings.Contains(e.prompt("reviewer"), "git diff "+j.BaseCommit) {
		t.Error("reviewer prompt lacks the base")
	}
	args, _ := os.ReadFile(filepath.Join(e.dir, "args-reviewer"))
	if !strings.Contains(string(args), "Do not modify any file") || strings.Contains(string(args), "Edit") {
		t.Errorf("reviewer must be read-only:\n%s", args)
	}
	out, _ := exec.Command("git", "-C", e.origin, "rev-parse", "refs/heads/"+j.Branch).Output()
	if strings.TrimSpace(string(out)) != j.HeadCommit {
		t.Fatal("branch not pushed")
	}

	e.passCI(t, id)
	j = e.settle(t, id, time.Minute)
	if j.Status != store.JobDone || j.Stage != store.StageDone || j.MergeCommit == "" || j.PRState != "merged" {
		t.Fatalf("after CI: %s %s %s\n%s", j.Status, j.Stage, j.Reason, e.events(id))
	}
	if e.gh.called("delete "+j.Branch) != 1 {
		t.Error("remote branch not deleted")
	}
	if _, err := os.Stat(j.Worktree); !os.IsNotExist(err) {
		t.Error("worktree not removed")
	}
	ev := e.events(id)
	for _, want := range []string{"implement/advance/coder", "review/advance/reviewer", "ci/advance/shipwerk", "merge/done/shipwerk: Merged pull request #1"} {
		if !strings.Contains(ev, want) {
			t.Errorf("events lack %q:\n%s", want, ev)
		}
	}
	if j.CostUSD != 0.5 {
		t.Errorf("cost %v", j.CostUSD)
	}
	if done, _ := e.st.Spec(context.Background(), 1, sp.ID); !done.Implemented() || done.ImplementedJob != id || done.ImplementedBy != "shipwerk" {
		t.Errorf("merged spec not implemented: %+v", done)
	}
}

func TestNoChangesWaitsAndSendBack(t *testing.T) {
	e := setup(t)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "nothing", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StageImplement || !strings.Contains(j.Reason, "made no changes") || j.Summary != "Added the feature." {
		t.Fatalf("no changes: %s %s %q", j.Status, j.Stage, j.Reason)
	}
	if err := e.o.Act(context.Background(), 1, id, e.wigy.ID, ActSendBack, ""); err == nil {
		t.Fatal("send back without a note")
	}
	e.act(t, id, ActSendBack, "Use the existing table.")
	j = e.settle(t, id, time.Minute)
	if !strings.Contains(e.prompt("coder"), "Use the existing table.") {
		t.Error("note not in the next prompt")
	}
	if j.Stage != store.StageCI {
		t.Fatalf("after send back: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	if fb, _ := e.st.JobFeedback(context.Background(), id, true); len(fb) != 0 {
		t.Error("used feedback still pending")
	}
}

func TestReviewRoundsAndLimit(t *testing.T) {
	e := setup(t)
	if a, _ := e.st.Agent(context.Background(), "reviewer"); a.ReviewRounds != 10 {
		t.Errorf("default review rounds %d", a.ReviewRounds)
	}
	if err := e.st.SetReviewRounds(context.Background(), "reviewer", 2, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit", "commit", "commit")
	e.agentModes(t, "reviewer", "changes", "changes", "changes")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StageReview || j.ReviewRounds != 2 {
		t.Fatalf("after review rounds: %s %s rounds %d\n%s", j.Stage, j.Status, j.ReviewRounds, e.events(id))
	}
	if !strings.Contains(e.prompt("coder"), "a.go:3: no test") {
		t.Error("findings not given to the coder")
	}
	reviews, _ := e.st.JobReviews(context.Background(), id)
	if len(reviews) != 3 {
		t.Fatalf("%d reviews", len(reviews))
	}
	// Retry and Send back each give the coding agent its rounds again.
	for i, act := range []string{ActRetry, ActSendBack} {
		e.agentModes(t, "coder", "commit", "commit", "commit")
		e.agentModes(t, "reviewer", "changes", "changes", "changes")
		e.act(t, id, act, "")
		j = e.settle(t, id, time.Minute)
		if j.Status != store.JobWaiting || j.Stage != store.StageReview || j.ReviewRounds != 2 {
			t.Fatalf("%s: %s %s rounds %d\n%s", act, j.Stage, j.Status, j.ReviewRounds, e.events(id))
		}
		// Retry applies the verdict there is; the same head isn't reviewed
		// again. Send back codes first, so it takes one review more.
		if reviews, _ = e.st.JobReviews(context.Background(), id); len(reviews) != []int{5, 8}[i] {
			t.Fatalf("%s: %d reviews", act, len(reviews))
		}
	}
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	e.act(t, id, ActRetry, "")
	if j = e.settle(t, id, time.Minute); j.Stage != store.StageCI || j.ReviewRounds != 0 {
		t.Fatalf("approved: %s %s rounds %d", j.Stage, j.Status, j.ReviewRounds)
	}
}

// A change too large for the review agent goes back to the coding agent once;
// lock files don't count.
func TestTooLargeToReview(t *testing.T) {
	e := setup(t)
	e.agentModes(t, "coder", "huge", "shrink")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, e.approvedSpec(t, "store", "One"))
	if j := e.settle(t, id, time.Minute); j.Stage != store.StageCI {
		t.Fatalf("made smaller: %s %s %s\n%s", j.Stage, j.Status, j.Reason, e.events(id))
	}
	if !strings.Contains(e.prompt("coder"), tooLargeNote) {
		t.Error("the coding agent wasn't told")
	}

	for _, second := range []string{"commit", "nothing"} {
		e = setup(t)
		e.agentModes(t, "coder", "huge", second)
		id = e.createJob(t, e.approvedSpec(t, "store", "One"))
		if j := e.settle(t, id, time.Minute); j.Stage != store.StageReview || j.Status != store.JobWaiting || !strings.Contains(j.Reason, "also after the coding agent was asked") {
			t.Errorf("then %s: %s %s %s\n%s", second, j.Stage, j.Status, j.Reason, e.events(id))
		}
	}

	e = setup(t)
	e.agentModes(t, "coder", "locks")
	e.agentModes(t, "reviewer", "approve")
	id = e.createJob(t, e.approvedSpec(t, "store", "One"))
	if j := e.settle(t, id, time.Minute); j.Stage != store.StageCI {
		t.Errorf("lock files: %s %s %s", j.Stage, j.Status, j.Reason)
	}
}

func TestAcceptDespiteFindings(t *testing.T) {
	e := setup(t)
	if err := e.st.SetReviewRounds(context.Background(), "reviewer", 1, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit", "commit")
	e.agentModes(t, "reviewer", "changes", "changes")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	e.act(t, id, ActAcceptReview, "")
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageCI || j.ReviewedHead != j.HeadCommit {
		t.Fatalf("accept: %s %s", j.Stage, j.Status)
	}
	if !strings.Contains(e.events(id), "publish/action/wigy: Accepted the change despite the review's findings.") {
		t.Errorf("accept not recorded:\n%s", e.events(id))
	}
}

// No review: the change goes to the pull request without the agent. A
// review agent with no rounds leaves requested changes to a person.
func TestReviewModes(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.setCheckpoint(t, "review", checkpoint.ReviewNone)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "changes")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageCI || j.ReviewedHead != j.HeadCommit || e.gh.called("create") != 1 {
		t.Fatalf("no review: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	if reviews, _ := e.st.JobReviews(ctx, id); len(reviews) != 0 || !strings.Contains(e.events(id), "No review") {
		t.Errorf("no review mode ran a review:\n%s", e.events(id))
	}

	e2 := setup(t)
	if err := e2.st.SetReviewRounds(ctx, "reviewer", 0, e2.wigy.ID); err != nil {
		t.Fatal(err)
	}
	sp2 := e2.approvedSpec(t, "store", "One")
	e2.agentModes(t, "coder", "commit")
	e2.agentModes(t, "reviewer", "changes")
	id2 := e2.createJob(t, sp2)
	if j := e2.settle(t, id2, time.Minute); j.Stage != store.StageReview || j.Status != store.JobWaiting || j.ReviewRounds != 0 {
		t.Fatalf("zero rounds: %s %s rounds %d %s", j.Stage, j.Status, j.ReviewRounds, j.Reason)
	}
	if err := e2.st.SetReviewRounds(ctx, "reviewer", 101, e2.wigy.ID); err == nil {
		t.Error("101 review rounds accepted")
	}
}

func TestInvalidReviewNeverApproves(t *testing.T) {
	for _, mode := range []string{"garbage", "modify"} {
		t.Run(mode, func(t *testing.T) {
			e := setup(t)
			sp := e.approvedSpec(t, "store", "One")
			e.agentModes(t, "coder", "commit")
			e.agentModes(t, "reviewer", mode)
			id := e.createJob(t, sp)
			j := e.settle(t, id, time.Minute)
			if j.Status != store.JobWaiting || j.Stage != store.StageReview || j.ReviewedHead != "" {
				t.Fatalf("%s: %s %s %s", mode, j.Stage, j.Status, j.Reason)
			}
			if _, err := os.Stat(filepath.Join(j.Worktree, "reviewer.txt")); err == nil {
				t.Error("reviewer's change kept")
			}
		})
	}
}

func TestHumanCheckpoints(t *testing.T) {
	e := setup(t)
	e.setCheckpoint(t, "review", checkpoint.ReviewHuman)
	e.setCheckpoint(t, "open_pr", checkpoint.Human)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageReview || j.Status != store.JobWaiting || !strings.Contains(j.Reason, "Waiting for a person to review") {
		t.Fatalf("review checkpoint: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	// A person reviews: the agent doesn't run, and the change is shown.
	if reviews, _ := e.st.JobReviews(context.Background(), id); len(reviews) != 0 {
		t.Error("the review agent ran in human review mode")
	}
	if diff, cut, err := Diff(context.Background(), j); err != nil || cut || !strings.Contains(diff, "+++ b/f-") {
		t.Errorf("diff for the person: %v %v %q", err, cut, diff)
	}
	e.act(t, id, ActAcceptReview, "")
	if j := e.settle(t, id, time.Minute); j.Stage != store.StagePublish || j.Status != store.JobWaiting || e.gh.called("create") != 0 {
		t.Fatalf("publish checkpoint: %s %s", j.Stage, j.Status)
	}
	if !strings.Contains(e.events(id), "Reviewed and accepted the change.") {
		t.Errorf("person's review not recorded:\n%s", e.events(id))
	}
	e.act(t, id, ActConfirmPublish, "")
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageMerge || j.Status != store.JobWaiting || e.gh.called("merge") != 0 {
		t.Fatalf("merge checkpoint (default human): %s %s %s", j.Stage, j.Status, j.Reason)
	}
	e.act(t, id, ActConfirmMerge, "")
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone {
		t.Fatalf("after confirming: %s %s", j.Status, j.Reason)
	}
	if !strings.Contains(e.events(id), "merge/action/wigy: Confirmed the merge.") {
		t.Error("confirmation not recorded")
	}
}

func TestProjectOverridesCheckpoints(t *testing.T) {
	e := setup(t)
	// The project's overrides win over opposite global modes.
	for _, key := range []string{"open_pr", "merge_pr"} {
		e.setCheckpoint(t, key, checkpoint.Auto)
		e.overrideCheckpoint(t, key, checkpoint.Human)
	}
	e.setCheckpoint(t, "review", checkpoint.ReviewAgent)
	e.overrideCheckpoint(t, "review", checkpoint.ReviewHuman)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	if j := e.settle(t, id, time.Minute); j.Stage != store.StageReview || j.Status != store.JobWaiting {
		t.Fatalf("review checkpoint: %s %s", j.Stage, j.Status)
	}
	e.act(t, id, ActAcceptReview, "")
	if j := e.settle(t, id, time.Minute); j.Stage != store.StagePublish || j.Status != store.JobWaiting {
		t.Fatalf("publish checkpoint: %s %s", j.Stage, j.Status)
	}
	e.act(t, id, ActConfirmPublish, "")
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	if j := e.settle(t, id, time.Minute); j.Stage != store.StageMerge || j.Status != store.JobWaiting || e.gh.called("merge") != 0 {
		t.Fatalf("merge checkpoint: %s %s %s", j.Stage, j.Status, j.Reason)
	}
}

func TestCIFailureFixLoop(t *testing.T) {
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit", "commit")
	e.agentModes(t, "reviewer", "approve", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	first := j.HeadCommit
	e.gh.setRuns(first, github.WorkflowRun{ID: 9, Name: "test", Status: "completed", Conclusion: "failure", HeadSHA: first})
	j = e.settle(t, id, time.Minute)
	if j.HeadCommit == first || j.FixAttempts != 1 || j.Stage != store.StageCI || j.PRNumber != 1 || e.gh.called("create") != 1 {
		t.Fatalf("fix loop: attempts %d %s %s\n%s", j.FixAttempts, j.Stage, j.Status, e.events(id))
	}
	if !strings.Contains(e.prompt("coder"), "expected 1, got 2") {
		t.Error("CI log not given to the coder")
	}
	e.passCI(t, id)
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone {
		t.Fatalf("after fix: %s %s", j.Status, j.Reason)
	}
}

func TestCIFixLimit(t *testing.T) {
	e := setup(t)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	e.st.UpdateJob(context.Background(), id, store.JobFields{"fix_attempts": 3})
	e.gh.setRuns(j.HeadCommit, github.WorkflowRun{ID: 9, Status: "completed", Conclusion: "failure", HeadSHA: j.HeadCommit})
	j = e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || !strings.Contains(j.Reason, "Retry allows one more") {
		t.Fatalf("limit: %s %s", j.Status, j.Reason)
	}
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	e.act(t, id, ActRetry, "")
	j = e.settle(t, id, time.Minute)
	if j.FixAttempts != 4 || j.FixLimit != 4 || j.Stage != store.StageCI {
		t.Fatalf("one more fix: attempts %d limit %d %s", j.FixAttempts, j.FixLimit, j.Stage)
	}
}

func TestNoCIThenSkip(t *testing.T) {
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, 10*time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StageCI || !strings.Contains(j.Reason, "No CI run appeared") {
		t.Fatalf("no CI: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	e.act(t, id, ActSkipCI, "")
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone {
		t.Fatalf("skip CI: %s %s", j.Status, j.Reason)
	}
	if !strings.Contains(e.events(id), "/action/wigy: Continue without CI.") {
		t.Error("skip not recorded")
	}
}

func TestCITimeout(t *testing.T) {
	e := setup(t)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	e.gh.setRuns(j.HeadCommit, github.WorkflowRun{ID: 1, Status: "in_progress", HeadSHA: j.HeadCommit})
	if j = e.settle(t, id, 2*time.Hour); j.Status != store.JobWaiting || !strings.Contains(j.Reason, "still running") {
		t.Fatalf("timeout: %s %s", j.Status, j.Reason)
	}
}

func TestMergeAfterBranchChangedOnGitHub(t *testing.T) {
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	e.passCI(t, id)
	// Someone pushes to the branch on GitHub before the merge.
	other := filepath.Join(e.dir, "other")
	for _, args := range [][]string{{"clone", "-q", "-b", j.Branch, e.origin, other},
		{"-C", other, "commit", "-q", "--allow-empty", "-m", "by someone else"},
		{"-C", other, "push", "-q", "origin", j.Branch}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	j = e.settle(t, id, time.Minute)
	if j.Status != store.JobQueued || j.Stage != store.StageCI || e.gh.called("merge") != 0 {
		t.Fatalf("changed head: %s %s\n%s", j.Stage, j.Status, e.events(id))
	}
	if reviews, _ := e.st.JobReviews(context.Background(), id); len(reviews) != 2 || reviews[1].Head != j.HeadCommit {
		t.Fatal("new head not reviewed")
	}
	e.passCI(t, id)
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone || e.gh.called("merge 1 "+j.HeadCommit) != 1 {
		t.Fatalf("merge: %s %s", j.Status, j.Reason)
	}
}

func TestMergeRefusals(t *testing.T) {
	no := false
	cases := []struct {
		state string
		want  string
	}{
		{"dirty", "conflicts with main"},
		{"blocked", "Branch protection"},
		{"behind", "Updating the branch"},
	}
	for _, c := range cases {
		t.Run(c.state, func(t *testing.T) {
			e := setup(t)
			e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
			sp := e.approvedSpec(t, "store", "One")
			e.agentModes(t, "coder", "commit")
			e.agentModes(t, "reviewer", "approve")
			id := e.createJob(t, sp)
			e.settle(t, id, time.Minute)
			e.passCI(t, id)
			e.gh.setPR(1, func(pr *github.PR) { pr.MergeableState, pr.Mergeable = c.state, &no })
			j := e.settle(t, id, time.Minute)
			if !strings.Contains(j.Reason, c.want) || e.gh.called("merge") != 0 {
				t.Fatalf("%s: %s %s", c.state, j.Status, j.Reason)
			}
			if c.state == "behind" && e.gh.called("update 1 "+j.HeadCommit) == 0 {
				t.Error("branch not updated")
			}
		})
	}
}

func TestAlreadyMergedOrClosed(t *testing.T) {
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	e.passCI(t, id)
	e.gh.setPR(1, func(pr *github.PR) { pr.State = "closed" })
	if j = e.settle(t, id, time.Minute); j.Status != store.JobWaiting || !strings.Contains(j.Reason, "closed without merging") {
		t.Fatalf("closed: %s %s", j.Status, j.Reason)
	}
	e.gh.setPR(1, func(pr *github.PR) { pr.Merged, pr.MergeCommitSHA = true, "abc" })
	e.act(t, id, ActRetry, "")
	if j = e.settle(t, id, 0); j.Status != store.JobDone || j.MergeCommit != "abc" || e.gh.called("merge") != 0 {
		t.Fatalf("merged on GitHub: %s %s", j.Status, j.Reason)
	}
}

func TestPublishFailures(t *testing.T) {
	e := setup(t)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	e.gh.createErr = &github.Error{Status: 422, Message: "Validation Failed"}
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StagePublish || !strings.Contains(j.Reason, "Validation Failed") {
		t.Fatalf("422: %s %s", j.Status, j.Reason)
	}
	e.gh.mu.Lock()
	e.gh.createErr = &github.Error{Status: 502, Message: "Bad Gateway"}
	e.gh.mu.Unlock()
	e.act(t, id, ActRetry, "")
	j = e.settle(t, id, 0)
	if j.Status != store.JobQueued || j.Attempts != 1 || !strings.Contains(j.Reason, "retrying") {
		t.Fatalf("502: %s %d %s", j.Status, j.Attempts, j.Reason)
	}
	e.gh.mu.Lock()
	e.gh.createErr = nil
	e.gh.mu.Unlock()
	if j = e.settle(t, id, time.Minute); j.Stage != store.StageCI || e.gh.called("create") != 3 {
		t.Fatalf("after recovery: %s %d creates", j.Stage, e.gh.called("create"))
	}
}

func TestNotGitHub(t *testing.T) {
	e := setup(t)
	repos, _ := e.st.Repositories(context.Background(), 1)
	r := repos[0]
	r.URL = "https://gitlab.com/x/y.git"
	e.st.UpdateRepository(context.Background(), r, e.wigy.ID)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	if j := e.settle(t, id, time.Minute); j.Status != store.JobWaiting || !strings.Contains(j.Reason, "only GitHub") {
		t.Fatalf("not GitHub: %s %s", j.Status, j.Reason)
	}
}

func TestLeftoversAreCommitted(t *testing.T) {
	e := setup(t)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "dirty")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Commits != 1 || !strings.Contains(j.Diffstat, "left.txt") {
		t.Fatalf("leftovers: %d %q", j.Commits, j.Diffstat)
	}
}

func TestOneJobPerModule(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.approvedSpec(t, "store", "One")
	b := e.approvedSpec(t, "store", "Two")
	c := e.approvedSpec(t, "web", "Three")
	e.agentModes(t, "coder", "nothing")
	ja := e.createJob(t, a)
	if _, err := e.st.CreateJob(ctx, 1, b.ID, 1, e.wigy.ID); !errors.Is(err, store.ErrModuleBusy) {
		t.Fatalf("second job of a module: %v", err)
	}
	if j := e.settle(t, ja, time.Minute); j.Status != store.JobWaiting {
		t.Fatalf("job a: %s", j.Status)
	}
	// A waiting job still holds its module.
	if _, err := e.st.CreateJob(ctx, 1, b.ID, 1, e.wigy.ID); !errors.Is(err, store.ErrModuleBusy) {
		t.Fatalf("waiting job doesn't hold the module: %v", err)
	}
	e.createJob(t, c)
	if ok, err := e.o.Cancel(ctx, 1, ja, e.wigy.ID); !ok || err != nil {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	e.createJob(t, b)
	// Retrying the cancelled job is refused while b holds the module.
	if err := e.o.Act(ctx, 1, ja, e.wigy.ID, ActRetry, ""); !errors.Is(err, store.ErrModuleBusy) {
		t.Fatalf("retry while module busy: %v", err)
	}
}

func TestCreateJobRequiresApproval(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sp := e.approvedSpec(t, "store", "One")
	e.st.DecideSpec(ctx, 1, sp.ID, store.SpecReopen, "", 0, e.wigy.ID)
	if _, err := e.st.CreateJob(ctx, 1, sp.ID, 1, e.wigy.ID); err == nil {
		t.Fatal("job for an unapproved spec")
	}
}

func TestSpecSnapshot(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sp := e.approvedSpec(t, "store", "One")
	id := e.createJob(t, sp)
	cur, _ := e.st.Spec(ctx, 1, sp.ID)
	if _, err := e.st.EditSpec(ctx, 1, sp.ID, "Changed", "", "Other plan", "", cur.Version, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	if j := e.job(t, id); j.SpecTitle != "One" || j.SpecBody != "Do it." {
		t.Fatalf("snapshot changed: %q %q", j.SpecTitle, j.SpecBody)
	}
}

func TestStoppedAgentWaits(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	coder, _ := e.st.Agent(ctx, AgentKey)
	e.runs.StopAgent(ctx, coder, e.wigy.ID)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, 0)
	if j.Status != store.JobQueued || !strings.Contains(j.Reason, "is stopped") {
		t.Fatalf("stopped coder: %s %s", j.Status, j.Reason)
	}
	e.runs.StartAgent(ctx, coder, e.wigy.ID)
	if j = e.settle(t, id, time.Minute); j.Commits != 1 {
		t.Fatalf("after start: %s %s", j.Status, j.Reason)
	}
}

// waitForAgent waits until the fake agent has started for the job.
func (e env) waitForAgent(t *testing.T, id int64) store.Job {
	t.Helper()
	for range 500 {
		j := e.job(t, id)
		if _, err := os.Stat(filepath.Join(e.dir, "prompt-coder")); err == nil && j.RunID != 0 {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("agent did not start")
	return store.Job{}
}

func TestCancelAndStopRun(t *testing.T) {
	for _, how := range []string{"cancel", "stop-run"} {
		t.Run(how, func(t *testing.T) {
			e := setup(t)
			ctx := context.Background()
			sp := e.approvedSpec(t, "store", "One")
			e.agentModes(t, "coder", "sleep")
			id := e.createJob(t, sp)
			e.o.Dispatch(ctx)
			j := e.waitForAgent(t, id)
			start := time.Now()
			if how == "cancel" {
				e.o.Cancel(ctx, 1, id, e.wigy.ID)
			} else {
				e.runs.StopRun(ctx, j.RunID, e.wigy.ID)
			}
			e.o.Wait()
			if time.Since(start) > 15*time.Second {
				t.Fatal("cancel did not kill the agent")
			}
			j = e.job(t, id)
			if j.Status != store.JobCancelled || !j.CanRetry() {
				t.Fatalf("%s: %s %s", how, j.Status, j.Reason)
			}
		})
	}
}

func TestShutdownRequeues(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "sleep")
	id := e.createJob(t, sp)
	e.o.Dispatch(ctx)
	e.waitForAgent(t, id)
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	e.o.Shutdown(sctx)
	j := e.job(t, id)
	if j.Status != store.JobQueued || j.Stage != store.StageImplement {
		t.Fatalf("after shutdown: %s %s", j.Status, j.Stage)
	}
	if !strings.Contains(e.events(id), "server stopped during this step") {
		t.Error("restart not recorded")
	}
}

func TestRestartDiscardsHalfDoneWork(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "nothing")
	id := e.createJob(t, sp)
	j := e.settle(t, id, 0) // waits: no changes
	// An interrupted attempt left a half-written file; the server restarts.
	os.WriteFile(filepath.Join(j.Worktree, "half.txt"), []byte("x"), 0o644)
	if err := e.st.ResumeJob(ctx, 1, id, e.wigy.ID, "", nil, "again"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.BeginStep(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := e.st.RequeueRunningJobs(ctx, e.o.systemActor(ctx)); err != nil {
		t.Fatal(err)
	}
	if j := e.job(t, id); j.Status != store.JobQueued {
		t.Fatalf("status %s", j.Status)
	}
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	j = e.settle(t, id, 0)
	if _, err := os.Stat(filepath.Join(j.Worktree, "half.txt")); err == nil || j.Commits != 1 {
		t.Errorf("leftovers kept or no commit: %d", j.Commits)
	}
}

func TestParseVerdict(t *testing.T) {
	good := []string{
		"Fine.\n" + `{"verdict":"approve","summary":"ok","findings":[]}`,
		"Problems {like this}.\n" + `{"verdict":"changes_requested","summary":"x","findings":[{"file":"a","text":"b"}]}`,
	}
	for _, g := range good {
		if _, err := parseVerdict(g); err != nil {
			t.Errorf("%q: %v", g, err)
		}
	}
	bad := []string{"", "Looks good to me", `{"verdict":"lgtm"}`, `{"verdict":"changes_requested","findings":[]}`, `{"verdict":`}
	for _, b := range bad {
		if _, err := parseVerdict(b); err == nil {
			t.Errorf("%q accepted", b)
		}
	}
}

func TestBranchName(t *testing.T) {
	if got := BranchName(7, "Add a: Thing!"); got != "shipwerk/job-7-add-a-thing" {
		t.Error(got)
	}
	if got := BranchName(8, "???"); got != "shipwerk/job-8" {
		t.Error(got)
	}
}
