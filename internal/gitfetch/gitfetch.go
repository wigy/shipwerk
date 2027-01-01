// Package gitfetch runs git fetches that may meet each other. Jobs,
// deployments, releases and the vision file fetch the same checkout, also at
// the same moment, and Git refuses the one that finds a ref moved or locked
// by the other.
package gitfetch

import (
	"context"
	"slices"
	"strings"
	"time"
)

const tries = 5

// pause is how long to wait before another try; tests shorten it.
var pause = 300 * time.Millisecond

// Retry calls run, which runs git with args, and runs a fetch again when it
// failed only because another one held or moved the same ref.
func Retry(ctx context.Context, args []string, run func() (string, error)) (string, error) {
	out, err := run()
	for i := 1; i < tries && err != nil && slices.Contains(args, "fetch") && met(err); i++ {
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(pause * time.Duration(i)):
		}
		out, err = run()
	}
	return out, err
}

func met(err error) bool {
	s := err.Error()
	return strings.Contains(s, "cannot lock ref") || strings.Contains(s, ".lock': File exists")
}
