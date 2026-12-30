package manifest

import (
	"strings"
	"testing"
)

func TestGuide(t *testing.T) {
	in := "version: 1\ntest:\n  command: old\n  guide: |\n    Register.\n    Then play.\n"
	if g := Guide([]byte(in)); g != "Register.\nThen play." {
		t.Errorf("%q", g)
	}
	for _, none := range []string{"", "version: 1\n", "test: [", "test:\n  command: x\n"} {
		if g := Guide([]byte(none)); g != "" {
			t.Errorf("%q: %q", none, g)
		}
	}
	if g := Guide([]byte("test:\n  guide: " + strings.Repeat("x", 2*maxGuide))); len(g) > maxGuide+50 {
		t.Errorf("%d long", len(g))
	}
	out, err := Update([]byte(in), Meta{TestCmd: "new"})
	if err != nil || Guide(out) != "Register.\nThen play." || !strings.Contains(string(out), "command: new") {
		t.Errorf("%s %v", out, err)
	}
}
