package visionfile

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/manifest"
	"github.com/wigy/shipwerk/internal/store"
)

// syncRef keeps the default branch's head as Syncer last fetched it. It is a
// ref of its own, so that a sync never competes with a job's fetch for the
// remote-tracking branches.
const syncRef = "refs/shipwerk/manifest"

// Syncer reads shipwerk.yml in the default branch of each project's first
// repository: its icon becomes the project's, and its test command the
// repository's when that has none.
type Syncer struct {
	Store   *store.Store
	ActorID int64 // whom a test command is attributed to
	failed  map[int64]string
}

// Start syncs all projects now and then every interval, until ctx ends.
func (s *Syncer) Start(ctx context.Context, every time.Duration) {
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			s.All(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// All syncs every project. A failure is logged once, until it changes.
func (s *Syncer) All(ctx context.Context) {
	ps, err := s.Store.Projects(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("reading %s: %v", manifest.FileName, err)
		}
		return
	}
	if s.failed == nil {
		s.failed = map[int64]string{}
	}
	for _, p := range ps {
		msg := ""
		if err := s.Project(ctx, p.ID); err != nil {
			msg = err.Error()
		}
		if ctx.Err() != nil {
			return
		}
		if msg != "" && msg != s.failed[p.ID] {
			log.Printf("project %d: reading %s: %s", p.ID, manifest.FileName, msg)
		}
		s.failed[p.ID] = msg
	}
}

// Project syncs one project. One whose repository isn't cloned yet, or has
// no manifest, is left as it is.
func (s *Syncer) Project(ctx context.Context, projectID int64) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	repos, err := s.Store.Repositories(ctx, projectID)
	if err != nil || len(repos) == 0 || repos[0].LocalPath == "" || repos[0].CheckoutError != "" {
		return err
	}
	r := repos[0]
	if _, err := git(ctx, r.LocalPath, "", nil, "-c", "gc.auto=0", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--refmap=",
		"origin", "+refs/heads/"+r.DefaultBranch+":"+syncRef); err != nil {
		return errors.New(github.Redact(err.Error()))
	}
	data, _, err := readManifest(ctx, r.LocalPath, syncRef)
	if err != nil || data == "" {
		return err
	}
	m, err := manifest.Read([]byte(data))
	if err != nil {
		return err
	}
	if m.Icon != "" {
		if err := s.Store.SetProjectIcon(ctx, projectID, m.Icon); err != nil {
			return err
		}
	}
	if m.TestCmd != "" && r.TestCmd == "" {
		_, err = s.Store.SetMissingTestCmd(ctx, projectID, r.ID, m.TestCmd, s.ActorID)
	}
	return err
}
