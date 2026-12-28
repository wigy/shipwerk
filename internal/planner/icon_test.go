package planner

import (
	"strings"
	"testing"
)

func TestIcon(t *testing.T) {
	if p := Prompt(Input{Vision: "v"}); strings.Contains(p, "# Icon") {
		t.Error("a project with an icon is asked for one")
	}
	if p := Prompt(Input{Vision: "v", NeedsIcon: true}); !strings.Contains(p, "The project has no icon yet") {
		t.Error("no icon asked for")
	}
	svg := `<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'><path d='M0 0h9'/></svg>`
	for icon, want := range map[string]string{
		`"` + svg + `"`: svg,
		// An unusable icon doesn't cost the plan.
		`"<svg onload='x()'/>"`: "", `{"a": 1}`: "", `null`: "",
	} {
		plan, err := Parse(`{"modules":[{"key":"a","title":"A"}],"icon":` + icon + `}`)
		if err != nil || plan.Icon != want || len(plan.Modules) != 1 {
			t.Errorf("%s: %q %v", icon, plan.Icon, err)
		}
	}
}
