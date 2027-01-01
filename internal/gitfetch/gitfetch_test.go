package gitfetch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRetry(t *testing.T) {
	pause = time.Millisecond
	locked := errors.New("git fetch: exit status 1: error: cannot lock ref 'refs/remotes/origin/master': is at a but expected b")
	for _, c := range []struct {
		name  string
		args  []string
		err   error
		fails int // how many calls fail
		calls int
		ok    bool
	}{
		{"passes at once", []string{"fetch"}, nil, 0, 1, true},
		{"met another fetch", []string{"-c", "gc.auto=0", "fetch", "origin"}, locked, 2, 3, true},
		{"never gets through", []string{"fetch"}, locked, 100, tries, false},
		{"another failure", []string{"fetch"}, errors.New("could not read from remote repository"), 100, 1, false},
		{"a push is left alone", []string{"push"}, locked, 100, 1, false},
	} {
		calls := 0
		_, err := Retry(context.Background(), c.args, func() (string, error) {
			if calls++; calls <= c.fails {
				return "", c.err
			}
			return "ok", nil
		})
		if calls != c.calls || (err == nil) != c.ok {
			t.Errorf("%s: %d calls, error %v", c.name, calls, err)
		}
	}
}
