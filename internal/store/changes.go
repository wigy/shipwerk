package store

import (
	"sync"
	"sync/atomic"

	"modernc.org/sqlite"
)

// changeCounters holds a counter per database (DSN) opened by Open. The
// SQLite driver is shared with other databases, which aren't counted.
var changeCounters sync.Map // string → *atomic.Int64

func init() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		n, ok := changeCounters.Load(dsn)
		if !ok {
			return nil
		}
		if h, ok := conn.(sqlite.HookRegisterer); ok {
			h.RegisterCommitHook(func() int32 {
				n.(*atomic.Int64).Add(1)
				return 0 // let it commit
			})
		}
		return nil
	})
}

func countChanges(dsn string) *atomic.Int64 {
	n, _ := changeCounters.LoadOrStore(dsn, new(atomic.Int64))
	return n.(*atomic.Int64)
}

// Changes is a number that grows with every committed write, so that pages
// can tell cheaply, without a query, whether anything may have changed. It
// starts again from zero with the process. It is counted just before the
// commit is complete, but the store's only connection is busy until then,
// so whoever sees the new number also reads the new data.
func (s *Store) Changes() int64 { return s.changes.Load() }

// Touch counts a change of something pages show that isn't in the database.
func (s *Store) Touch() { s.changes.Add(1) }
