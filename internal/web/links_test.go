package web

import "testing"

// Addresses in a job's reason become links that open in a new window; the
// sentence's full stop stays outside, and the rest is escaped.
func TestLinkURLs(t *testing.T) {
	got := string(linkURLs(`Deployed 1233a37ed3db to QA at https://abc-x.qa.example.com/?a=1&b=2. Test <it>.`))
	want := `Deployed 1233a37ed3db to QA at <a href="https://abc-x.qa.example.com/?a=1&amp;b=2" target="_blank" rel="noopener">https://abc-x.qa.example.com/?a=1&amp;b=2</a>. Test &lt;it&gt;.`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := string(linkURLs("No address here.")); got != "No address here." {
		t.Errorf("%s", got)
	}
}
