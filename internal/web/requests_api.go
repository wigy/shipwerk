package web

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

// The requests API: a project's own app sends its users' bug reports and
// wishes, which become work items, and asks how they are doing. It
// authenticates with the project's request token instead of a sign-in.

// maxRequestBytes bounds a request with its attachments as JSON, which
// escapes them.
const maxRequestBytes = 3 * store.MaxRequestFileBytes

// newRequest is the body of POST /api/v1/requests.
type newRequest struct {
	Type         string `json:"type"` // feature or bug
	Title        string `json:"title"`
	Description  string `json:"description"`  // the user's words
	Instructions string `json:"instructions"` // the app's own, for the agents
	Requester    string `json:"requester"`
	Ref          string `json:"ref"`
	Attachments  []struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	} `json:"attachments"`
}

// requestStatus is the reply about one request.
type requestStatus struct {
	ID     int64  `json:"id"`
	Ref    string `json:"ref"`
	Status string `json:"status"` // waiting (for a person to start it), working, done, cancelled
	Stage  string `json:"stage"`
	// State is the finer state its page shows, such as failed or
	// waiting_for_a_person.
	State     string `json:"state"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Requester string `json:"requester"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	URL       string `json:"url,omitempty"`
	// When done: what was built and the version that has it. When
	// cancelled: the comment of who did.
	Changes []string `json:"changes,omitempty"`
	Version string   `json:"version,omitempty"`
	Reason  string   `json:"reason,omitempty"`
	CostUSD float64  `json:"cost_usd"`
}

// requestList is the reply of GET /api/v1/requests.
type requestList struct {
	Requests []requestStatus `json:"requests"`
	Total    int             `json:"total"` // of all pages
}

// Page sizes of the list.
const (
	defaultRequestPage = 50
	maxRequestPage     = 200
)

func apiJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, code int, msg string) {
	apiJSON(w, code, map[string]string{"error": msg})
}

// requestsAPI serves /api/v1/requests.
func (s *Server) requestsAPI() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/requests", s.withRequestToken(s.createRequest))
	mux.HandleFunc("GET /api/v1/requests", s.withRequestToken(s.listRequests))
	mux.HandleFunc("GET /api/v1/requests/{item}", s.withRequestToken(s.requestStatus))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { apiError(w, http.StatusNotFound, "no such endpoint") })
	return mux
}

func (s *Server) withRequestToken(next func(http.ResponseWriter, *http.Request, store.RequestSettings)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			apiError(w, http.StatusUnauthorized, "send the project's request token as Authorization: Bearer …")
			return
		}
		set, err := s.store.RequestProject(r.Context(), token)
		if errors.Is(err, store.ErrNotFound) {
			apiError(w, http.StatusUnauthorized, "unknown token")
			return
		}
		if err != nil {
			s.apiFail(w, err)
			return
		}
		if s.opts.Work == nil {
			apiError(w, http.StatusServiceUnavailable, "workflows are not enabled on this server")
			return
		}
		next(w, r, set)
	}
}

func (s *Server) apiFail(w http.ResponseWriter, err error) {
	log.Printf("requests API: %v", err)
	apiError(w, http.StatusInternalServerError, "internal error")
}

func (s *Server) createRequest(w http.ResponseWriter, r *http.Request, set store.RequestSettings) {
	ctx := r.Context()
	var in newRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes)).Decode(&in); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			apiError(w, http.StatusRequestEntityTooLarge, "the request is too large")
			return
		}
		apiError(w, http.StatusBadRequest, "not valid JSON: "+err.Error())
		return
	}
	if len(in.Title) > 300 || len(in.Description) > 100_000 || len(in.Instructions) > 100_000 {
		apiError(w, http.StatusUnprocessableEntity, "at most 300 characters of title and 100,000 of description and instructions")
		return
	}
	item := store.WorkItem{ProjectID: set.ProjectID, Type: in.Type, Title: strings.Join(strings.Fields(in.Title), " "),
		DescriptionMD: strings.ReplaceAll(in.Description, "\r\n", "\n")}
	req := store.AppRequest{Ref: in.Ref, Requester: strings.Join(strings.Fields(in.Requester), " "), Instructions: in.Instructions}
	for _, a := range in.Attachments {
		req.Files = append(req.Files, store.RequestFile{Name: a.Name, Content: []byte(a.Content)})
	}
	actor, err := s.store.ActorByName(ctx, "shipwerk")
	if err != nil {
		s.apiFail(w, err)
		return
	}
	id, created, err := s.opts.Work.CreateRequested(ctx, item, req, set.Starts(in.Type), actor.ID)
	if isUserError(err) {
		apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err != nil {
		s.apiFail(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	s.writeRequestStatus(w, r, set.ProjectID, id, code)
}

// listRequests lists what the app sent, newest first (query: status open,
// closed or all, the default; limit; offset).
func (s *Server) listRequests(w http.ResponseWriter, r *http.Request, set store.RequestSettings) {
	q := r.URL.Query()
	which := store.RequestsAll
	switch v := q.Get("status"); v {
	case "", "all":
	case "open":
		which = store.RequestsOpen
	case "closed":
		which = store.RequestsClosed
	default:
		apiError(w, http.StatusBadRequest, "status: open, closed or all")
		return
	}
	limit, offset := defaultRequestPage, 0
	for name, to := range map[string]*int{"limit": &limit, "offset": &offset} {
		if v := q.Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || name == "limit" && (n < 1 || n > maxRequestPage) {
				apiError(w, http.StatusBadRequest, "limit: 1 to "+strconv.Itoa(maxRequestPage)+"; offset: 0 or more")
				return
			}
			*to = n
		}
	}
	ids, total, err := s.store.AppRequestIDs(r.Context(), set.ProjectID, which, limit, offset)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	list := requestList{Requests: []requestStatus{}, Total: total}
	for _, id := range ids {
		st, err := s.appRequestStatus(r, set.ProjectID, id)
		if err != nil {
			s.apiFail(w, err)
			return
		}
		list.Requests = append(list.Requests, st)
	}
	apiJSON(w, http.StatusOK, list)
}

func (s *Server) requestStatus(w http.ResponseWriter, r *http.Request, set store.RequestSettings) {
	id, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil {
		apiError(w, http.StatusNotFound, "no such request")
		return
	}
	s.writeRequestStatus(w, r, set.ProjectID, id, http.StatusOK)
}

func (s *Server) writeRequestStatus(w http.ResponseWriter, r *http.Request, projectID, id int64, code int) {
	st, err := s.appRequestStatus(r, projectID, id)
	if errors.Is(err, store.ErrNotFound) {
		apiError(w, http.StatusNotFound, "no such request")
		return
	}
	if err != nil {
		s.apiFail(w, err)
		return
	}
	apiJSON(w, code, st)
}

func (s *Server) appRequestStatus(r *http.Request, projectID, id int64) (requestStatus, error) {
	ctx := r.Context()
	item, err := s.store.WorkItem(ctx, projectID, id)
	if err != nil {
		return requestStatus{}, err
	}
	// Only what the app sent: other work isn't its business.
	req, err := s.store.AppRequest(ctx, id)
	if err != nil {
		return requestStatus{}, err
	}
	st := requestStatus{ID: id, Ref: req.Ref, Status: "working", Stage: item.Stage, State: item.Status(), Type: item.Type,
		Title: item.Title, Requester: req.Requester, CreatedAt: req.CreatedAt, UpdatedAt: item.UpdatedAt}
	if a := s.opts.Auth; a != nil {
		st.URL = strings.TrimRight(a.PublicURL, "/") + workItemURL(projectID, id)
	}
	if st.CostUSD, err = s.store.WorkItemCost(ctx, id); err != nil {
		return st, err
	}
	switch item.State {
	case store.WorkNew:
		st.Status = "waiting"
	case store.WorkDone:
		st.Status = "done"
		specs, err := s.store.WorkItemSpecs(ctx, projectID, id)
		if err != nil {
			return st, err
		}
		for _, sp := range specs {
			if sp.Implemented() {
				line := sp.Title
				if sp.Summary != "" {
					line += ": " + sp.Summary
				}
				st.Changes = append(st.Changes, line)
			}
		}
		rel, err := s.store.ItemRelease(ctx, id, "")
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return st, err
		}
		st.Version = rel.Version
	case store.WorkCancelled:
		st.Status = "cancelled"
		history, err := s.store.WorkTransitions(ctx, id)
		if err != nil {
			return st, err
		}
		for _, t := range history {
			if t.Event == workflow.EvCancel {
				st.Reason = t.Comment
			}
		}
	}
	return st, nil
}

// requestFile shows an attachment of a work item an app sent.
func (s *Server) requestFile(w http.ResponseWriter, r *http.Request) {
	_, item, ok := s.loadWorkItem(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("file"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.AppRequestFile(r.Context(), item.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	// As plain text whatever it is: it comes from the app's users.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Write(f.Content)
}

// saveRequestSettings handles the App requests card (form: action token,
// off, or none to save start_bugs and start_features).
func (s *Server) saveRequestSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	ctx := r.Context()
	var err error
	switch r.PostFormValue("action") {
	case "token":
		err = s.store.ReplaceRequestToken(ctx, p.ID, s.who(ctx).ID)
	case "off":
		err = s.store.StopRequests(ctx, p.ID)
	default:
		err = s.store.SetRequestStarts(ctx, p.ID, r.PostFormValue("start_bugs") != "", r.PostFormValue("start_features") != "")
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"/settings#requests", http.StatusSeeOther)
}
