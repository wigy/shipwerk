package qa

import (
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestParse(t *testing.T) {
	specs := []store.Spec{{ID: 3, Title: "A"}, {ID: 4, Title: "B"}}
	reply := "Steps: I sent {\"x\":1}.\n{\"results\":[{\"spec\":3,\"passed\":true,\"notes\":\"ok\"},{\"spec\":4,\"passed\":false,\"notes\":\"step 2: 404\"}],\"summary\":\"B fails.\"}"
	r, err := Parse(reply, specs)
	if err != nil || r.Passed() {
		t.Fatalf("%+v %v", r, err)
	}
	if f := r.Failures(specs); !strings.Contains(f, "Spec 4 (B): step 2: 404") || strings.Contains(f, "Spec 3") {
		t.Errorf("%q", f)
	}
	for name, bad := range map[string]string{
		"missing spec": `{"results":[{"spec":3,"passed":true}]}`,
		"unknown spec": `{"results":[{"spec":3,"passed":true},{"spec":9,"passed":true}]}`,
		"repeated":     `{"results":[{"spec":3,"passed":true},{"spec":3,"passed":true}]}`,
		"no json":      "all good",
	} {
		if _, err := Parse(bad, specs); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestPrompt(t *testing.T) {
	p := Prompt(store.WorkItem{Type: store.WorkFeature, Title: "Login"},
		store.Deployment{Env: store.EnvQA, Commit: "abc", URL: "http://qa"},
		[]store.Spec{{ID: 7, Title: "Form", TestMD: "1. Open /login"}})
	for _, want := range []string{"# Feature: Login", "QA, commit abc, at http://qa", "## Spec 7: Form", "1. Open /login"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
}
