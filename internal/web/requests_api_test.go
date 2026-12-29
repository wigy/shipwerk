package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

func TestRequestsAPI(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	actor, _ := st.ActorByName(ctx, "wigy")
	work := workflow.New(st)
	// Signed out: the API must work all the same.
	srv, err := New(st, actor, Options{Work: work, Auth: &Auth{GoogleClientID: "x", GoogleClientSecret: "y", PublicURL: "https://sw.example.com", Admins: []string{"a@example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	open, err := New(st, actor, Options{Work: work}) // without sign-in, for the pages
	if err != nil {
		t.Fatal(err)
	}
	pages := httptest.NewServer(open.Handler())
	defer pages.Close()

	call := func(method, path, token, body string) (int, requestStatus, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			requestStatus
			Error string `json:"error"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("%s %s: %s, %v", method, path, res.Status, err)
		}
		return res.StatusCode, out.requestStatus, out.Error
	}
	post := func(path string, form url.Values) {
		t.Helper()
		res, err := http.PostForm(pages.URL+path, form)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("POST %s: %s", path, res.Status)
		}
	}
	bug := `{"type":"bug","title":"Dragon is\n stuck","description":"It <b>stays</b>.","instructions":"Read the log.","requester":"ann","ref":"m1",
		"attachments":[{"name":"log.txt","content":"<script>seq 7</script>"}]}`
	for _, token := range []string{"", "nope"} {
		if code, _, _ := call("POST", "/api/v1/requests", token, bug); code != 401 {
			t.Errorf("token %q: %d", token, code)
		}
	}
	post("/projects/1/settings/requests", url.Values{"action": {"token"}})
	set, err := st.ProjectRequestSettings(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	token := string(set.Token)
	if page := get(t, pages.URL+"/projects/1/settings"); strings.Contains(page, token) || !strings.Contains(page, "SHIPWERK_API_TOKEN") {
		t.Error("settings page shows the token, or not the setup")
	}

	code, got, _ := call("POST", "/api/v1/requests", token, bug)
	if code != 201 || got.Status != "waiting" || got.Ref != "m1" || got.URL != "https://sw.example.com"+workItemURL(1, got.ID) {
		t.Fatalf("%d %+v", code, got)
	}
	if code, again, _ := call("POST", "/api/v1/requests", token, bug); code != 200 || again.ID != got.ID {
		t.Errorf("sent again: %d %+v", code, again)
	}
	for _, bad := range []string{`{`, `{"type":"wish","title":"x","ref":"m2"}`, `{"type":"bug","title":"","ref":"m2"}`, `{"type":"bug","title":"x"}`,
		`{"type":"bug","title":"x","ref":"m2","attachments":[{"name":"../x","content":""}]}`} {
		if code, _, msg := call("POST", "/api/v1/requests", token, bad); code != 400 && code != 422 || msg == "" {
			t.Errorf("%s: %d %q", bad, code, msg)
		}
	}

	page := get(t, pages.URL+workItemURL(1, got.ID))
	for _, want := range []string{"Dragon is stuck", "asked for by <strong>ann</strong>", "log.txt", "Read the log."} {
		if !strings.Contains(page, want) {
			t.Errorf("item page lacks %q", want)
		}
	}
	if !strings.Contains(get(t, pages.URL+"/projects/1/work"), "new request") {
		t.Error("the list doesn't mark the request")
	}
	res, err := http.Get(pages.URL + workItemURL(1, got.ID) + "/files/1")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if ct := res.Header.Get("Content-Type"); res.StatusCode != 200 || !strings.HasPrefix(ct, "text/plain") || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("attachment: %s %s", res.Status, ct)
	}

	// Another work item isn't the app's to see.
	other, err := work.Create(ctx, store.WorkItem{ProjectID: 1, Type: "bug", Title: "Ours"}, false, actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call("GET", "/api/v1/requests/"+strconv.FormatInt(other, 10), token, ""); code != 404 {
		t.Errorf("another item: %d", code)
	}
	post(workItemURL(1, got.ID)+"/actions", url.Values{"event": {"cancel"}, "version": {"1"}, "comment": {"It works as the rules say."}})
	if _, st, _ := call("GET", "/api/v1/requests/"+strconv.FormatInt(got.ID, 10), token, ""); st.Status != "cancelled" || st.Reason != "It works as the rules say." {
		t.Errorf("cancelled: %+v", st)
	}

	// Chosen kinds start on their own.
	post("/projects/1/settings/requests", url.Values{"start_bugs": {"1"}})
	if _, st, _ := call("POST", "/api/v1/requests", token, `{"type":"bug","title":"b","ref":"m3"}`); st.Status != "working" {
		t.Errorf("bug: %+v", st)
	}
	if _, st, _ := call("POST", "/api/v1/requests", token, `{"type":"feature","title":"f","ref":"m4"}`); st.Status != "waiting" {
		t.Errorf("feature: %+v", st)
	}

	// The list: what the app sent, newest first, with who asked for it.
	list := func(query string, wantCode int) requestList {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/requests"+query, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out requestList
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != wantCode {
			t.Fatalf("list %s: %s, %v", query, res.Status, err)
		}
		return out
	}
	refs := func(l requestList) string {
		var out []string
		for _, r := range l.Requests {
			out = append(out, r.Ref)
		}
		return strings.Join(out, " ")
	}
	for query, want := range map[string]string{"": "m4 m3 m1", "?status=open": "m4 m3", "?status=closed": "m1", "?limit=1&offset=1": "m3", "?offset=9": ""} {
		if l := list(query, 200); refs(l) != want {
			t.Errorf("list %q: %q, want %q", query, refs(l), want)
		}
	}
	if l := list("?limit=1", 200); l.Total != 3 {
		t.Errorf("total: %d", l.Total)
	}
	if r := list("?status=closed", 200).Requests[0]; r.Requester != "ann" || r.Title != "Dragon is stuck" || r.Type != "bug" ||
		r.State != "cancelled" || r.CreatedAt == "" || r.UpdatedAt == "" || r.URL == "" {
		t.Errorf("listed: %+v", r)
	}
	for _, bad := range []string{"?status=x", "?limit=0", "?limit=201", "?offset=-1", "?limit=a"} {
		list(bad, 400)
	}
	if code, _, _ := call("GET", "/api/v1/requests", "nope", ""); code != 401 {
		t.Errorf("list with an unknown token: %d", code)
	}

	post("/projects/1/settings/requests", url.Values{"action": {"off"}})
	if _, err := st.ProjectRequestSettings(ctx, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after turning off: %v", err)
	}
	if code, _, _ := call("GET", "/api/v1/requests/"+strconv.FormatInt(got.ID, 10), token, ""); code != 401 {
		t.Errorf("old token: %d", code)
	}
}
