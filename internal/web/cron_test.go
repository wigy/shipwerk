package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/cron"
)

func TestCronPage(t *testing.T) {
	e := newEnv(t, Options{})
	runner := &cron.Runner{Store: e.st}
	e.srv.opts.Cron = runner
	defer runner.Shutdown()
	page := func() string { return get(t, e.ts.URL+"/projects/1/cron") }
	post := func(path string, code int, form url.Values) {
		t.Helper()
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.PostForm(e.ts.URL+"/projects/1/cron"+path, form)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != code {
			t.Errorf("POST %s: %d, want %d", path, res.StatusCode, code)
		}
	}
	// The audit is off until a person turns it on.
	if b := page(); !strings.Contains(b, `<span class="pill">off</span>`) || strings.Contains(b, `value="1" checked> Audit`) || !strings.Contains(b, `class="active"`) {
		t.Errorf("new project: %s", b)
	}
	if jobs, _ := e.st.CronJobs(context.Background(), 1); len(jobs) != 0 {
		t.Errorf("jobs from the start: %+v", jobs)
	}
	post("/audit", 422, url.Values{"enabled": {"1"}, "at": {"25:00"}})
	post("/audit", 303, url.Values{"enabled": {"1"}, "at": {"03:15"}, "language": {"go"}, "tz": {"UTC"}})
	post("", 422, url.Values{"kind": {"http"}, "name": {"Credits"}, "schedule": {"nonsense"}, "method": {"POST"}, "url": {"https://app.example.com/x"}})
	post("", 303, url.Values{"kind": {"http"}, "name": {"Credits"}, "schedule": {"0 4 * * *"}, "method": {"POST"}, "url": {"https://app.example.com/x"}, "token": {"s3cret"}, "enabled": {"1"}})
	b := page()
	for _, want := range []string{`value="03:15"`, `value="go" selected`, "Audit now", "POST https://app.example.com/x", "One is saved", "03:15 UTC"} {
		if !strings.Contains(b, want) {
			t.Errorf("no %q in %s", want, b)
		}
	}
	post("", 303, url.Values{"kind": {"agent"}, "name": {"Look"}, "schedule": {"0 4 * * *"}, "task": {"Look."}, "report_url": {"https://app.example.com/report"}, "method": {"POST"}})
	if js, _ := e.st.CronJobs(context.Background(), 1); len(js) != 3 || js[2].URL != "https://app.example.com/report" || js[2].Enabled {
		t.Errorf("agent task: %+v", js)
	}
	post("/3/delete", 303, nil)
	if strings.Contains(b, "s3cret") {
		t.Error("the page shows the token")
	}
	jobs, err := e.st.CronJobs(context.Background(), 1)
	if err != nil || len(jobs) != 2 || jobs[0].Schedule != "15 3 * * *" {
		t.Fatalf("%+v, %v", jobs, err)
	}
	post("/audit", 303, url.Values{"at": {"03:15"}})
	if jobs, _ = e.st.CronJobs(context.Background(), 1); jobs[0].Enabled || !jobs[0].NextAt.IsZero() {
		t.Errorf("turned off: %+v", jobs[0])
	}
	post("/2/delete", 303, nil)
	post("/2/run", 404, nil)
}
