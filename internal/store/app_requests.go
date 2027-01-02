package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// RequestToken is the secret with which an app sends its users' requests;
// it prints as [token].
type RequestToken string

func (t RequestToken) String() string {
	if t == "" {
		return ""
	}
	return "[token]"
}

func (t RequestToken) GoString() string { return t.String() }

// RequestSettings is how a project takes requests from its app.
type RequestSettings struct {
	ProjectID     int64
	Token         RequestToken
	StartBugs     bool // start on their own; else a person starts them
	StartFeatures bool
	CreatedBy     string
	CreatedAt     string
}

// Starts tells whether a request of this work item type starts on its own.
func (r RequestSettings) Starts(typ string) bool {
	if typ == WorkBug {
		return r.StartBugs
	}
	return r.StartFeatures
}

const requestSettings = `SELECT r.project_id, r.token, r.start_bugs, r.start_features, a.name, r.created_at
	FROM request_settings r JOIN actors a ON a.id = r.created_by `

func (s *Store) requestSettings(ctx context.Context, where string, arg any) (RequestSettings, error) {
	var r RequestSettings
	err := s.db.QueryRowContext(ctx, requestSettings+where, arg).Scan(&r.ProjectID, &r.Token, &r.StartBugs, &r.StartFeatures, &r.CreatedBy, &r.CreatedAt)
	return r, notFound(err)
}

// ProjectRequestSettings returns ErrNotFound while the project takes no
// requests.
func (s *Store) ProjectRequestSettings(ctx context.Context, projectID int64) (RequestSettings, error) {
	return s.requestSettings(ctx, `WHERE r.project_id = ?`, projectID)
}

// RequestProject finds the project a token belongs to, or ErrNotFound.
func (s *Store) RequestProject(ctx context.Context, token string) (RequestSettings, error) {
	return s.requestSettings(ctx, `WHERE r.token = ?`, token)
}

// ReplaceRequestToken makes the project take requests, with a new token; an
// old one stops working.
func (s *Store) ReplaceRequestToken(ctx context.Context, projectID, actorID int64) error {
	b := make([]byte, 24)
	rand.Read(b)
	_, err := s.db.ExecContext(ctx, `INSERT INTO request_settings (project_id, token, created_by) VALUES (?, ?, ?)
		ON CONFLICT (project_id) DO UPDATE SET token = excluded.token, created_by = excluded.created_by, created_at = `+isoNow,
		projectID, "swr_"+base64.RawURLEncoding.EncodeToString(b), actorID)
	return err
}

// SetRequestStarts chooses which requests start on their own.
func (s *Store) SetRequestStarts(ctx context.Context, projectID int64, bugs, features bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE request_settings SET start_bugs = ?, start_features = ? WHERE project_id = ?`, bugs, features, projectID)
	return err
}

// StopRequests makes the project take no more requests. Those it has stay.
func (s *Store) StopRequests(ctx context.Context, projectID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM request_settings WHERE project_id = ?`, projectID)
	return err
}

// RequestFile is what an app attached to a request.
type RequestFile struct {
	ID      int64
	Name    string
	Size    int64
	Content []byte // only from AppRequestFiles and AppRequestFile
}

// AppRequest is a work item's origin when an app sent it.
type AppRequest struct {
	WorkItemID   int64
	ProjectID    int64
	Ref          string // the app's own id for it
	Requester    string // the app's user
	Instructions string // the app's own, on handling this kind of request
	CreatedAt    string
	Files        []RequestFile
}

// Limits of a request's attachments.
const (
	MaxRequestFiles     = 10
	MaxRequestFileBytes = 6 << 20 // all of them together
)

var requestFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// Validate checks what the app sent.
func (r AppRequest) Validate() error {
	if strings.TrimSpace(r.Ref) == "" || len(r.Ref) > 200 {
		return ValidationError("ref: the app's own id for the request, at most 200 characters")
	}
	if len(r.Requester) > 200 {
		return ValidationError("requester: at most 200 characters")
	}
	if len(r.Files) > MaxRequestFiles {
		return ValidationError(fmt.Sprintf("attachments: at most %d", MaxRequestFiles))
	}
	total, seen := 0, map[string]bool{}
	for _, f := range r.Files {
		if !requestFileName.MatchString(f.Name) || seen[f.Name] {
			return ValidationError("attachments: each needs a name of its own, of letters, digits, dots, dashes and underscores")
		}
		seen[f.Name] = true
		total += len(f.Content)
	}
	if total > MaxRequestFileBytes {
		return ValidationError(fmt.Sprintf("attachments: at most %d MB together", MaxRequestFileBytes>>20))
	}
	return nil
}

// CreateAppRequest stores a request as a new work item. One the app sent
// before (the same Ref) is found instead, and created is false.
func (s *Store) CreateAppRequest(ctx context.Context, w WorkItem, r AppRequest, firstStage string, actorID int64) (id int64, created bool, err error) {
	if err := w.Validate(); err != nil {
		return 0, false, err
	}
	if err := r.Validate(); err != nil {
		return 0, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT work_item_id FROM app_requests WHERE project_id = ? AND ref = ?`, w.ProjectID, r.Ref).Scan(&id)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return id, false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO work_items (project_id, type, title, description_md, module_id, stage, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, w.ProjectID, w.Type, strings.TrimSpace(w.Title), w.DescriptionMD, nullID(w.ModuleID), firstStage, actorID)
	if err != nil {
		return 0, false, err
	}
	if id, err = res.LastInsertId(); err != nil {
		return 0, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO app_requests (work_item_id, project_id, ref, requester, instructions) VALUES (?, ?, ?, ?, ?)`,
		id, w.ProjectID, r.Ref, r.Requester, r.Instructions); err != nil {
		return 0, false, err
	}
	for _, f := range r.Files {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		z.Write(f.Content)
		if err := z.Close(); err != nil {
			return 0, false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_request_files (work_item_id, name, size, content) VALUES (?, ?, ?, ?)`,
			id, f.Name, len(f.Content), b.Bytes()); err != nil {
			return 0, false, err
		}
	}
	return id, true, tx.Commit()
}

// AppRequest returns where a work item came from, with its files' names, or
// ErrNotFound when no app sent it.
func (s *Store) AppRequest(ctx context.Context, itemID int64) (AppRequest, error) {
	r := AppRequest{WorkItemID: itemID}
	err := s.db.QueryRowContext(ctx, `SELECT project_id, ref, requester, instructions, created_at FROM app_requests WHERE work_item_id = ?`, itemID).
		Scan(&r.ProjectID, &r.Ref, &r.Requester, &r.Instructions, &r.CreatedAt)
	if err != nil {
		return r, notFound(err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, size FROM app_request_files WHERE work_item_id = ? ORDER BY id`, itemID)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var f RequestFile
		if err := rows.Scan(&f.ID, &f.Name, &f.Size); err != nil {
			return r, err
		}
		r.Files = append(r.Files, f)
	}
	return r, rows.Err()
}

// RequestFilter selects requests by whether their work has ended.
type RequestFilter int

const (
	RequestsAll RequestFilter = iota
	RequestsOpen
	RequestsClosed // done or cancelled
)

// AppRequestIDs returns a page of the work items a project's app sent,
// newest first, and how many there are in all.
func (s *Store) AppRequestIDs(ctx context.Context, projectID int64, f RequestFilter, limit, offset int) (ids []int64, total int, err error) {
	from := ` FROM app_requests r JOIN work_items w ON w.id = r.work_item_id WHERE r.project_id = ?`
	switch f {
	case RequestsOpen:
		from += ` AND w.state NOT IN ('done', 'cancelled')`
	case RequestsClosed:
		from += ` AND w.state IN ('done', 'cancelled')`
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+from, projectID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT w.id`+from+` ORDER BY w.id DESC LIMIT ? OFFSET ?`, projectID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	return ids, total, rows.Err()
}

// AppRequestFile returns one attachment of an item with its content.
func (s *Store) AppRequestFile(ctx context.Context, itemID, fileID int64) (RequestFile, error) {
	f := RequestFile{ID: fileID}
	var packed []byte
	err := s.db.QueryRowContext(ctx, `SELECT name, size, content FROM app_request_files WHERE id = ? AND work_item_id = ?`, fileID, itemID).
		Scan(&f.Name, &f.Size, &packed)
	if err != nil {
		return f, notFound(err)
	}
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return f, err
	}
	f.Content, err = io.ReadAll(z)
	return f, err
}

// WorkItemCost is what the agents' work on an item's jobs cost, in USD.
func (s *Store) WorkItemCost(ctx context.Context, itemID int64) (float64, error) {
	var usd float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(j.cost_usd), 0) FROM jobs j JOIN specs s ON s.id = j.spec_id WHERE s.work_item_id = ?`, itemID).Scan(&usd)
	return usd, err
}

// DeclinedPrefix starts the error of a spec run that found a request needs
// no change.
const DeclinedPrefix = "declined: "

// NothingPrefix starts why nothing was built: the note of a spec the coding
// agent found to change nothing, and the message of an item closed for it.
const NothingPrefix = "Nothing to change: "
