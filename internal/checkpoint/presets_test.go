package checkpoint

import (
	"slices"
	"testing"
)

// Every preset sets every checkpoint in use, to a mode it allows.
func TestPresets(t *testing.T) {
	for _, p := range Presets {
		for _, c := range All {
			mode, ok := p.Modes[c.Key]
			if c.InUse && !ok && !slices.Contains(ChosenApart, c.Key) {
				t.Errorf("%s: no mode for %s", p.Key, c.Key)
			}
			if ok && !c.Allows(mode) {
				t.Errorf("%s: %s can't be %q", p.Key, c.Key, mode)
			}
		}
		for key := range p.Modes {
			if _, ok := ByKey(key); !ok {
				t.Errorf("%s: unknown checkpoint %s", p.Key, key)
			}
		}
	}
}
