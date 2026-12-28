package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/release"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

func TestReleasesPage(t *testing.T) {
	ctx := context.Background()
	e, d, _ := deployEnv(t)
	e.st.SetCheckpoint(ctx, "manual_testing", "none", e.actor.ID)
	ms, _ := e.st.Items(ctx, store.Milestones, 1)
	for _, m := range ms {
		e.st.UpdateItem(ctx, store.Milestones, 1, m.ID, m.Title, "planned", m.BodyMD, e.actor.ID)
	}
	e.srv.opts.Releaser = &release.Releaser{Store: e.st, Deploy: d}
	if body := get(t, e.ts.URL+"/projects/1/releases"); !strings.Contains(body, "Nothing waits to be released") {
		t.Fatal("empty plan not explained")
	}
	if res, body := e.post(t, "/projects/1/releases", url.Values{}); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing waits to be released") {
		t.Fatalf("release of nothing: %d", res.StatusCode)
	}

	// A feature through every (manual) stage to waiting in release.
	work := e.srv.opts.Work
	id, err := work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkFeature, Title: "Export"}, true, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	for e.item(t, id).Stage != workflow.StageRelease {
		work.Tick(ctx)
		w := e.item(t, id)
		switch w.State {
		case store.WorkApproval:
			e.act(t, id, workflow.EvApprove, "")
		case store.WorkRunning:
			e.act(t, id, workflow.EvSucceed, "")
		}
	}
	work.Tick(ctx)
	body := get(t, e.ts.URL+"/projects/1/releases")
	for _, want := range []string{"<strong>v0.1.0</strong>: new features", "Export", "no production server is configured"} {
		if !strings.Contains(body, want) {
			t.Errorf("plan lacks %q", want)
		}
	}
	// The release's commit can be tried on QA first, then opened there.
	if strings.Contains(body, "Deploy to QA") {
		t.Error("Deploy to QA offered without a QA server")
	}
	if res, body := e.post(t, "/projects/1/releases/qa", url.Values{}); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "QA has no deployment configured") {
		t.Fatalf("QA deploy without a server: %d", res.StatusCode)
	}
	repo, _ := e.st.Repositories(ctx, 1)
	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvQA, RepositoryID: repo[0].ID,
		Host: "h", Dir: "/srv/app", Container: "app", URL: e.ts.URL + "/healthz"}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	if body := get(t, e.ts.URL+"/projects/1/releases"); !strings.Contains(body, "Deploy to QA") || strings.Contains(body, "Open app") {
		t.Fatal("Deploy to QA not offered")
	}
	if res, _ := e.post(t, "/projects/1/releases/qa", url.Values{}); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("QA deploy: %d", res.StatusCode)
	}
	d.Wait()
	plan, _ := e.srv.opts.Releaser.Plan(ctx, 1)
	if dep, err := e.st.LatestDeployment(ctx, 1, store.EnvQA); err != nil || dep.Commit != plan.Commit || !dep.Up() {
		t.Fatalf("QA deployment %+v %v", dep, err)
	}
	body = get(t, e.ts.URL+"/projects/1/releases")
	for _, want := range []string{"QA runs this commit", `href="` + e.ts.URL + `/healthz" target="_blank"`, "Open app"} {
		if !strings.Contains(body, want) {
			t.Errorf("after QA deploy, page lacks %q", want)
		}
	}

	if res, body := e.post(t, "/projects/1/releases", url.Values{"version": {"1.2"}}); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "looks like v1.2.3") {
		t.Fatalf("bad version: %d", res.StatusCode)
	}
	if res, _ := e.post(t, "/projects/1/releases", url.Values{"version": {"v0.2.0"}}); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("release: %d", res.StatusCode)
	}
	body = get(t, e.ts.URL+"/projects/1/releases")
	if !strings.Contains(body, "<strong>v0.2.0</strong>") || !strings.Contains(body, "chosen by a person") || !strings.Contains(body, "tag only") {
		t.Errorf("history:\n%s", body)
	}
	// A release made earlier can go to QA again, under its own version.
	rels, _ := e.st.Releases(ctx, 1)
	old := "/projects/1/releases/" + strconv.FormatInt(rels[0].ID, 10) + "/qa"
	if !strings.Contains(body, `action="`+old+`"`) {
		t.Error("history lacks Deploy to QA")
	}
	if res, _ := e.post(t, old, url.Values{}); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("old release to QA: %d", res.StatusCode)
	}
	d.Wait()
	if dep, err := e.st.LatestDeployment(ctx, 1, store.EnvQA); err != nil || dep.Commit != rels[0].Commit || dep.Version != "v0.2.0" || !dep.Up() {
		t.Errorf("old release on QA %+v %v", dep, err)
	}
	if body := get(t, e.ts.URL+"/projects/1/releases"); !strings.Contains(body, "On QA now.") {
		t.Error("history doesn't say the release is on QA")
	}
	if res, _ := e.post(t, "/projects/1/releases/99/qa", url.Values{}); res.StatusCode != http.StatusNotFound {
		t.Errorf("missing release to QA: %d", res.StatusCode)
	}
	if res, _ := e.post(t, "/projects/1/releases/99/retry", url.Values{}); res.StatusCode != http.StatusNotFound {
		t.Errorf("retry of nothing: %d", res.StatusCode)
	}

	// And to production, once there is one.
	prod := strings.TrimSuffix(old, "qa") + "production"
	if strings.Contains(get(t, e.ts.URL+"/projects/1/releases"), "Deploy to production") {
		t.Error("Deploy to production offered without a production server")
	}
	if res, body := e.post(t, prod, url.Values{}); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Production has no deployment configured") {
		t.Errorf("production deploy without a server: %d", res.StatusCode)
	}
	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvProduction, RepositoryID: repo[0].ID,
		Host: "p", Dir: "/srv/app", Container: "app", URL: e.ts.URL + "/healthz"}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	if body := get(t, e.ts.URL+"/projects/1/releases"); !strings.Contains(body, `action="`+prod+`"`) || !strings.Contains(body, `data-confirm="Deploy v0.2.0 to production?"`) {
		t.Error("history lacks Deploy to production, or it doesn't ask")
	}
	if res, _ := e.post(t, prod, url.Values{}); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("old release to production: %d", res.StatusCode)
	}
	d.Wait()
	if dep, err := e.st.LatestDeployment(ctx, 1, store.EnvProduction); err != nil || dep.Commit != rels[0].Commit || dep.Version != "v0.2.0" || !dep.Up() {
		t.Errorf("old release in production %+v %v", dep, err)
	}
	if body := get(t, e.ts.URL+"/projects/1/releases"); !strings.Contains(body, "In production now.") {
		t.Error("history doesn't say the release is in production")
	}
	if res, _ := e.post(t, "/projects/1/releases/99/production", url.Values{}); res.StatusCode != http.StatusNotFound {
		t.Errorf("missing release to production: %d", res.StatusCode)
	}
	// A failed release is retried instead: its tag may be missing.
	if err := e.st.SetReleaseError(ctx, rels[0].ID, "pushing the tag failed"); err != nil {
		t.Fatal(err)
	}
	if res, body := e.post(t, prod, url.Values{}); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "retry it instead") || strings.Contains(body, `action="`+prod+`"`) {
		t.Errorf("failed release to production: %d", res.StatusCode)
	}
	if err := e.st.SetReleaseError(ctx, rels[0].ID, ""); err != nil {
		t.Fatal(err)
	}
	if rel, err := e.st.ItemRelease(ctx, id, ""); err != nil || rel.Version != "v0.2.0" {
		t.Errorf("item release %+v %v", rel, err)
	}
}

// The changelog file and release times are autosaved on the Releases page,
// and a release shows its changelog entry.
func TestReleaseSettings(t *testing.T) {
	ctx := context.Background()
	e, d, _ := deployEnv(t)
	e.srv.opts.Releaser = &release.Releaser{Store: e.st, Deploy: d}
	put := func(form url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPut, e.ts.URL+"/projects/1/releases/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var b strings.Builder
		buf := make([]byte, 1024)
		for {
			n, err := res.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return res.StatusCode, b.String()
	}
	if code, body := put(url.Values{"changelog": {"CHANGELOG.md"}, "day": {"1", "3"}, "from": {"03:00"}, "to": {"05:00"}, "tz": {"Europe/Helsinki"}}); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if rs, _ := e.st.ProjectReleaseSettings(ctx, 1); rs != (store.ReleaseSettings{Changelog: "CHANGELOG.md", Days: "13", From: "03:00", To: "05:00", TZ: "Europe/Helsinki"}) {
		t.Fatalf("%+v", rs)
	}
	if code, body := put(url.Values{"day": {"1"}, "from": {"03:00"}}); code != http.StatusUnprocessableEntity || !strings.Contains(body, "both the start and the end") {
		t.Errorf("half a range: %d %s", code, body)
	}
	if code, _ := put(url.Values{"changelog": {""}}); code != http.StatusUnprocessableEntity {
		t.Errorf("no day: %d", code)
	}
	body := get(t, e.ts.URL+"/projects/1/releases")
	for _, want := range []string{`name="changelog" value="CHANGELOG.md"`, `value="1" checked`, `value="2">`, `name="from" value="03:00"`, "Mon, Wed 03:00–05:00 (Europe/Helsinki)"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	e.st.SetCheckpoint(ctx, "release_live", "auto", e.actor.ID)
	id, err := e.st.CreateRelease(ctx, store.Release{ProjectID: 1, Version: "v0.1.0", Minor: 1, Repository: "r", Commit: strings.Repeat("a", 40),
		Reason: "new features", Notes: "## 0.1.0 — 2026-12-22\n\n### Features\n\n- Export\n"}, nil, nil, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = id
	body = get(t, e.ts.URL+"/projects/1/releases")
	if !strings.Contains(body, "<summary>Changelog entry</summary>") || !strings.Contains(body, "<li>Export</li>") {
		t.Error("history lacks the changelog entry")
	}
}
