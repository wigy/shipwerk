package instrument

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"strings"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// WrapDriver records a client span for each statement run through d's
// connections: named by its first word, with the statement as
// db.query.text (Shipwerk's queries take their values as arguments, which
// aren't recorded). A query's span lasts until its rows are closed.
// system is the db.system.name, e.g. "sqlite".
func WrapDriver(d driver.Driver, system string) driver.Driver { return &wDriver{d: d, system: system} }

type wDriver struct {
	d      driver.Driver
	system string
}

func (d *wDriver) Open(name string) (driver.Conn, error) {
	c, err := d.d.Open(name)
	if err != nil {
		return nil, err
	}
	return &wConn{c: c, system: d.system}, nil
}

type wConn struct {
	c      driver.Conn
	system string
}

// Interfaces wConn and wStmt provide; each method passes on to the
// wrapped value, or behaves as database/sql would without it.
var (
	_ driver.ConnPrepareContext = (*wConn)(nil)
	_ driver.ConnBeginTx        = (*wConn)(nil)
	_ driver.ExecerContext      = (*wConn)(nil)
	_ driver.QueryerContext     = (*wConn)(nil)
	_ driver.Pinger             = (*wConn)(nil)
	_ driver.SessionResetter    = (*wConn)(nil)
	_ driver.Validator          = (*wConn)(nil)
	_ driver.StmtExecContext    = (*wStmt)(nil)
	_ driver.StmtQueryContext   = (*wStmt)(nil)
)

func (c *wConn) start(ctx context.Context, query string) *Span {
	if !Enabled() {
		return nil
	}
	op := strings.ToUpper(strings.TrimSpace(query))
	if i := strings.IndexAny(op, " \t\n("); i > 0 {
		op = op[:i]
	}
	_, span := StartSpan(ctx, op, tracepb.Span_SPAN_KIND_CLIENT, KV{"db.system.name", c.system}, KV{"db.query.text", query})
	return span
}

func failed(err error) bool { return err != nil && !errors.Is(err, driver.ErrSkip) }

func (c *wConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *wConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var s driver.Stmt
	var err error
	if p, ok := c.c.(driver.ConnPrepareContext); ok {
		s, err = p.PrepareContext(ctx, query)
	} else {
		s, err = c.c.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &wStmt{s: s, c: c, query: query}, nil
}

func (c *wConn) Close() error { return c.c.Close() }

func (c *wConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *wConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.c.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return c.c.Begin() //nolint:staticcheck // the driver has nothing better
}

func (c *wConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	e, ok := c.c.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	span := c.start(ctx, query)
	res, err := e.ExecContext(ctx, query, args)
	span.End(failed(err))
	return res, err
}

func (c *wConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := c.c.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	span := c.start(ctx, query)
	rows, err := q.QueryContext(ctx, query, args)
	if err != nil || span == nil {
		span.End(failed(err))
		return rows, err
	}
	return &wRows{Rows: rows, span: span}, nil
}

func (c *wConn) Ping(ctx context.Context) error {
	if p, ok := c.c.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *wConn) ResetSession(ctx context.Context) error {
	if r, ok := c.c.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *wConn) IsValid() bool {
	if v, ok := c.c.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

// CheckNamedValue lets the driver convert arguments as it would unwrapped.
func (c *wConn) CheckNamedValue(nv *driver.NamedValue) error {
	if n, ok := c.c.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type wStmt struct {
	s     driver.Stmt
	c     *wConn
	query string
}

func (s *wStmt) Close() error  { return s.s.Close() }
func (s *wStmt) NumInput() int { return s.s.NumInput() }

func (s *wStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.s.Exec(args) //nolint:staticcheck // database/sql calls ExecContext
}

func (s *wStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.s.Query(args) //nolint:staticcheck // database/sql calls QueryContext
}

func (s *wStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	span := s.c.start(ctx, s.query)
	var res driver.Result
	var err error
	if e, ok := s.s.(driver.StmtExecContext); ok {
		res, err = e.ExecContext(ctx, args)
	} else {
		var vals []driver.Value
		if vals, err = values(args); err == nil {
			res, err = s.s.Exec(vals) //nolint:staticcheck
		}
	}
	span.End(failed(err))
	return res, err
}

func (s *wStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	span := s.c.start(ctx, s.query)
	var rows driver.Rows
	var err error
	if q, ok := s.s.(driver.StmtQueryContext); ok {
		rows, err = q.QueryContext(ctx, args)
	} else {
		var vals []driver.Value
		if vals, err = values(args); err == nil {
			rows, err = s.s.Query(vals) //nolint:staticcheck
		}
	}
	if err != nil || span == nil {
		span.End(failed(err))
		return rows, err
	}
	return &wRows{Rows: rows, span: span}, nil
}

func (s *wStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if n, ok := s.s.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(nv)
	}
	return s.c.CheckNamedValue(nv)
}

func values(args []driver.NamedValue) ([]driver.Value, error) {
	out := make([]driver.Value, len(args))
	for i, a := range args {
		if a.Name != "" {
			return nil, errors.New("named arguments need a driver with StmtExecContext")
		}
		out[i] = a.Value
	}
	return out, nil
}

// wRows ends the query's span when the rows are closed.
type wRows struct {
	driver.Rows
	span   *Span
	failed bool
}

func (r *wRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err != nil && !errors.Is(err, io.EOF) {
		r.failed = true
	}
	return err
}

func (r *wRows) Close() error {
	err := r.Rows.Close()
	if r.span != nil {
		r.span.End(r.failed)
		r.span = nil
	}
	return err
}
