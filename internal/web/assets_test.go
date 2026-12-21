package web

import (
	"net/http"
	"regexp"
	"testing"
)

func TestStaticFilesAreVersioned(t *testing.T) {
	e := newEnv(t, Options{})
	page := get(t, e.ts.URL+"/")
	links := regexp.MustCompile(`"(/static/[^"]+)"`).FindAllStringSubmatch(page, -1)
	if len(links) < 3 {
		t.Fatalf("links %v", links)
	}
	fetch := func(path, etag string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", e.ts.URL+path, nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	for _, l := range links {
		res := fetch(l[1], "")
		if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Errorf("%s: %s %q", l[1], res.Status, res.Header.Get("Cache-Control"))
		}
	}
	// Without the current hash the browser asks again each time.
	for _, p := range []string{"/static/app.css", "/static/app.css?v=old"} {
		res := fetch(p, "")
		if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %s %q", p, res.Status, res.Header.Get("Cache-Control"))
		}
		if again := fetch(p, res.Header.Get("ETag")); again.StatusCode != 304 {
			t.Errorf("%s unchanged: %s", p, again.Status)
		}
	}
}
