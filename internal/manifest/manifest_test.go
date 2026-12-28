package manifest

import (
	"strings"
	"testing"
)

const svg = "<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'>\n  <rect width='64' height='64' rx='14' fill='#123'/>\n</svg>"

func TestUpdateKeepsTheRest(t *testing.T) {
	old := `# How it runs
version: 1
service:
  build:
    dockerfile: Dockerfile # ours
  port: 8080
`
	m := Meta{Name: "Super: Sprint", Description: "A game", Icon: svg, TestCmd: "npm test", Changelog: "CHANGELOG.md"}
	out, err := Update([]byte(old), m)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# How it runs\n", "dockerfile: Dockerfile # ours", "port: 8080", "  icon: |\n    <svg", "command: npm test"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(string(out), "project:") > strings.Index(string(out), "service:") || !HasService(out) {
		t.Errorf("order:\n%s", out)
	}
	if got, err := Read(out); err != nil || got != m {
		t.Errorf("read %+v, %v", got, err)
	}
	// Nothing new: byte for byte the same. The file's icon wins.
	other := m
	other.Icon = strings.Replace(svg, "#123", "#456", 1)
	if again, err := Update(out, other); err != nil || string(again) != string(out) {
		t.Errorf("changed again: %v\n%s", err, again)
	}
	// Empty fields don't clear what the file says.
	if again, _ := Update(out, Meta{Name: m.Name}); string(again) != string(out) {
		t.Errorf("cleared:\n%s", again)
	}
}

func TestUpdateNewAndBroken(t *testing.T) {
	out, err := Update(nil, Meta{Name: "App"})
	if err != nil || string(out) != "version: 1\nproject:\n  name: App\n" || HasService(out) {
		t.Errorf("%q %v", out, err)
	}
	if out, err := Update([]byte("version: 1\nproject:\n"), Meta{Name: "App"}); err != nil || string(out) != "version: 1\nproject:\n  name: App\n" {
		t.Errorf("null section: %q %v", out, err)
	}
	for _, bad := range []string{"a: [", "- list\n", "project: text\n"} {
		if _, err := Update([]byte(bad), Meta{Name: "App"}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestCleanIcon(t *testing.T) {
	if got, err := CleanIcon("\n" + svg + " \n"); err != nil || got != svg {
		t.Errorf("%q %v", got, err)
	}
	wrap := func(s string) string {
		return "<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 1 1'>" + s + "</svg>"
	}
	if _, err := CleanIcon(wrap("<defs><linearGradient id='g'/></defs><path d='M0 0' fill='url(#g)'/>")); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "text", wrap(""), wrap("<script>1</script>"), wrap("<path onload='x()'/>"), wrap("<path style='x'/>"),
		wrap("<path fill='url(http://x/y)'/>"), wrap("<path fill='URL (//x)'/>"), wrap("<image href='x'/>"), wrap("<path/>") + wrap("<path/>"),
		"<svg xmlns='http://www.w3.org/2000/svg'><path/></svg>", "<svg viewBox='0 0 1 1'><path/></svg>",
		"<!DOCTYPE svg [<!ENTITY a 'b'>]>" + wrap("<path/>"), wrap("<path>"), wrap("<path/>" + strings.Repeat(" ", MaxIcon) + "x")} {
		if _, err := CleanIcon(bad); err == nil {
			t.Errorf("accepted %.80q", bad)
		}
	}
}
