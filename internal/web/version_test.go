package web

import "testing"

func TestVersionOf(t *testing.T) {
	for in, want := range map[string]string{
		"v1.2.0":                             "v1.2.0",
		"v1.2.0+dirty":                       "v1.2.0",
		"v0.0.0-20261211120000-abcdef123456": "dev abcdef1",
		"v0.0.0-20261211120000-abcdef123456+dirty": "dev abcdef1+dirty",
		"v1.2.1-0.20261211120000-abcdef123456":     "dev abcdef1",
	} {
		if v, ok := versionOf(in); !ok || v.Short != want || v.Full != in {
			t.Errorf("%s: %+v", in, v)
		}
	}
	if _, ok := versionOf("(devel)"); ok {
		t.Error("(devel) shown")
	}
}
