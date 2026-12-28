package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
)

func specsURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/specs"
}

// implementModule starts the spec writer on one module in the background.
func (s *Server) implementModule(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("module"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var m store.Module
	for _, x := range mods {
		if x.ID == id {
			m = x
		}
	}
	if m.ID == 0 {
		http.NotFound(w, r)
		return
	}
	back := planningURL(p.ID) + "#m-" + m.Key
	if r.URL.Query().Get("back") == "specs" {
		back = specsURL(p.ID) + "/modules/" + url.PathEscape(m.Key)
	}
	if m.Status == "complete" {
		s.renderPlanning(w, r, p, m.Title+" is complete: set it back to in progress to have more specs written.")
		return
	}

	_, err = s.specs.Module(ctx, p.ID, m, s.who(r.Context()).ID)
	var perr specwriter.ProviderError
	if errors.As(err, &perr) {
		s.renderPlanning(w, r, p, perr.Error())
		return
	}
	if errors.Is(err, store.ErrRunActive) {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if msg, ok := runRefusal(err); ok {
		s.renderPlanning(w, r, p, msg)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// specsPage lists the specs waiting for approval, then every module of the
// plan with its spec counts by status and open questions, then work items with
// specs of their own or open questions, then modules that re-planning removed but that still have specs or questions.
func (s *Server) specsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	specs, err := s.store.Specs(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	sources, err := s.questionSources(ctx, p.ID, specs)
	if err != nil {
		s.fail(w, err)
		return
	}
	type moduleRow struct {
		Key, Title string
		Link       string // set for a work item's own specs
		Counts     map[string]int
		Total      int
		Open       int  // unanswered spec questions
		InModule   bool // a work item whose specs are counted under its module
	}
	rows := map[string]*moduleRow{}
	var inPlan, removed, items, scheduled []*moduleRow
	for _, m := range mods {
		row := &moduleRow{Key: m.Key, Title: m.Title, Counts: map[string]int{}}
		rows[m.Key] = row
		inPlan = append(inPlan, row)
	}
	get := func(key, title string) *moduleRow {
		if row, ok := rows[key]; ok {
			return row
		}
		row := &moduleRow{Key: key, Title: title, Counts: map[string]int{}}
		rows[key] = row
		if store.IsCronKey(key) {
			scheduled = append(scheduled, row)
		} else {
			removed = append(removed, row)
		}
		return row
	}
	var waiting []store.Spec
	for _, sp := range specs {
		if _, ok := rows[sp.ModuleKey]; !ok && sp.WorkItemID != 0 && sp.ModuleID == 0 {
			// A work item without a module: its specs belong to the item.
			row := &moduleRow{Key: sp.ModuleKey, Title: sp.ModuleTitle, Link: workItemURL(p.ID, sp.WorkItemID), Counts: map[string]int{}}
			rows[sp.ModuleKey] = row
			items = append(items, row)
		}
		row := get(sp.ModuleKey, sp.ModuleTitle)
		row.Counts[sp.Label()]++
		row.Total++
		if sp.Status == store.SpecWaiting {
			waiting = append(waiting, sp)
		}
	}
	for _, q := range sources {
		get(q.Key, q.Title).Open = q.Open
	}
	asked, err := s.store.OpenWorkItemQuestions(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, q := range asked {
		id, err := strconv.ParseInt(q.SourceRef, 10, 64)
		if err != nil {
			continue
		}
		link := workItemURL(p.ID, id)
		i := slices.IndexFunc(items, func(row *moduleRow) bool { return row.Link == link })
		if i < 0 {
			i = len(items)
			items = append(items, &moduleRow{Title: q.SourceTitle, Link: link, Counts: map[string]int{},
				InModule: slices.ContainsFunc(specs, func(sp store.Spec) bool { return sp.WorkItemID == id })})
		}
		items[i].Open++
	}
	s.render(w, "specs", map[string]any{"Project": p, "Waiting": waiting, "Modules": inPlan,
		"Removed": removed, "Items": items, "Scheduled": scheduled, "Statuses": store.SpecLabels, "Total": len(specs)})
}

// questionSource is a module the spec writer has asked about.
type questionSource struct {
	Key, Title  string
	Open, Total int
}

// questionSources lists the modules with spec questions, those with open ones
// first. A module removed from the plan is titled after its specs, or its key.
func (s *Server) questionSources(ctx context.Context, projectID int64, specs []store.Spec) ([]questionSource, error) {
	qs, err := s.store.Questions(ctx, projectID, store.TopicSpecs)
	if err != nil {
		return nil, err
	}
	mods, err := s.store.Modules(ctx, projectID)
	if err != nil {
		return nil, err
	}
	titles := map[string]string{}
	for _, sp := range specs {
		titles[sp.ModuleKey] = sp.ModuleTitle
	}
	for _, m := range mods {
		titles[m.Key] = m.Title
	}
	var out []questionSource
	index := map[string]int{}
	for _, q := range qs {
		if q.SourceKind != store.SourceModule {
			continue
		}
		i, ok := index[q.SourceRef]
		if !ok {
			i = len(out)
			index[q.SourceRef] = i
			out = append(out, questionSource{Key: q.SourceRef, Title: cmp.Or(titles[q.SourceRef], q.SourceRef)})
		}
		out[i].Total++
		if q.Answer == "" {
			out[i].Open++
		}
	}
	slices.SortStableFunc(out, func(a, b questionSource) int { return cmp.Compare(min(b.Open, 1), min(a.Open, 1)) })
	return out, nil
}

// moduleSpecsPage shows one module's specs and the spec writer's questions
// about it. It stays available if re-planning removed the module.
func (s *Server) moduleSpecsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	specs, err := s.store.ModuleSpecs(ctx, p.ID, key)
	if err != nil {
		s.fail(w, err)
		return
	}
	qs, err := s.store.SourceQuestions(ctx, p.ID, store.TopicSpecs, store.SourceModule, key)
	if err != nil {
		s.fail(w, err)
		return
	}
	title, inPlan := key, false
	if len(specs) > 0 {
		title = specs[len(specs)-1].ModuleTitle
	}
	for _, m := range mods {
		if m.Key == key {
			title, inPlan = m.Title, true
		}
	}
	if !inPlan && len(specs) == 0 && len(qs) == 0 {
		http.NotFound(w, r)
		return
	}
	line, err := s.inLine(ctx, p.ID, specs)
	if err != nil {
		s.fail(w, err)
		return
	}
	open, answered := splitQuestions(qs)
	data := map[string]any{"Project": p, "InLine": line, "Key": key, "Title": title, "InPlan": inPlan, "Cron": store.IsCronKey(key),
		"Specs": specs, "Open": open, "Answered": answered}
	if inPlan {
		var moduleID int64
		for _, m := range mods {
			if m.Key == key {
				moduleID = m.ID
				data["Complete"] = m.Status == "complete"
			}
		}
		agent, err := s.store.Agent(ctx, specwriter.AgentKey)
		if err != nil {
			s.fail(w, err)
			return
		}
		runs, err := s.store.ModuleRuns(ctx, p.ID, moduleID, agent.Key, 1)
		if err != nil {
			s.fail(w, err)
			return
		}
		if len(runs) > 0 {
			data["LastRun"] = runs[0]
		}
		withAnswers, err := s.store.ModulesWithNewAnswers(ctx, p.ID, agent.Key)
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Button"] = makeSpecs(specs, withAnswers[key], len(runs) > 0 && runs[0].Status == "running",
			slices.Contains(s.specQueue.Queued(p.ID), moduleID))
		data["NoRunner"] = s.specs.Runner == nil
		data["Agent"], data["ModuleID"] = agent, moduleID
	}
	s.render(w, "module_specs", data)
}

func (s *Server) loadSpec(w http.ResponseWriter, r *http.Request) (store.Project, store.Spec, bool) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return p, store.Spec{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("spec"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return p, store.Spec{}, false
	}
	sp, err := s.store.Spec(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, sp, false
	}
	if err != nil {
		s.fail(w, err)
		return p, sp, false
	}
	return p, sp, true
}

func (s *Server) specPage(w http.ResponseWriter, r *http.Request) {
	p, sp, ok := s.loadSpec(w, r)
	if !ok {
		return
	}
	s.renderSpec(w, r, p, sp, nil, "", http.StatusOK)
}

// specForm is what the user submitted, kept when a save is refused.
type specForm struct {
	Title, Summary, Body, Test string
	Version                    int
}

// renderSpec shows a spec. form holds refused input to show instead of the
// stored text, and msg says why it was refused.
func (s *Server) renderSpec(w http.ResponseWriter, r *http.Request, p store.Project, sp store.Spec, form *specForm, msg string, code int) {
	ctx := r.Context()
	// What the spec writer asked when it wrote the spec: about the module, or
	// the work item the spec is for.
	kind, ref, questionsAt := store.SourceModule, sp.ModuleKey, specsURL(p.ID)+"/modules/"+url.PathEscape(sp.ModuleKey)
	if sp.WorkItemID != 0 {
		kind, ref, questionsAt = store.SourceWorkItem, strconv.FormatInt(sp.WorkItemID, 10), workItemURL(p.ID, sp.WorkItemID)
	}
	qs, err := s.store.SourceQuestions(ctx, p.ID, store.TopicSpecs, kind, ref)
	if err != nil {
		s.fail(w, err)
		return
	}
	open, _ := splitQuestions(qs)
	noted, err := s.store.SpecQuestions(ctx, sp)
	if err != nil {
		s.fail(w, err)
		return
	}
	plan, _ := store.SplitOpenQuestions(sp.BodyMD) // they are shown with answer boxes
	jobs, err := s.store.SpecJobs(ctx, p.ID, sp.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Another spec of the same module may be the module's active job.
	var moduleJob store.Job
	all, err := s.store.Jobs(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, j := range all {
		if j.ModuleKey == sp.ModuleKey && j.Active() {
			moduleJob = j
		}
	}
	repos, err := s.store.Repositories(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	startCoding, err := s.store.ProjectCheckpoint(ctx, p.ID, "start_coding")
	if err != nil {
		s.fail(w, err)
		return
	}
	line, err := s.inLine(ctx, p.ID, []store.Spec{sp})
	if err != nil {
		s.fail(w, err)
		return
	}
	deps, err := s.store.SpecDependencies(ctx, p.ID, sp.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	testing, err := s.store.ProjectCheckpoint(ctx, p.ID, "manual_testing")
	if err != nil {
		s.fail(w, err)
		return
	}
	if form == nil {
		form = &specForm{Title: sp.Title, Summary: sp.Summary, Body: sp.BodyMD, Test: sp.TestMD, Version: sp.Version}
	}
	actions := map[string]bool{}
	for _, a := range sp.Actions() {
		actions[a] = true
	}
	s.renderStatus(w, code, "spec", map[string]any{"Project": p, "Spec": sp, "HTML": s.renderHTML(plan), "Noted": s.specQuestionRows(noted),
		"TestHTML": s.renderHTML(sp.TestMD), "Testing": checkpoint.ManualTests(testing.Mode), "Jobs": jobs, "ModuleJob": moduleJob, "Repos": repos, "AutoStart": startCoding.IsAuto(), "InLine": line[sp.ID], "Deps": deps,
		"CanStart": s.opts.Orchestrator != nil, "OpenQuestions": len(open), "QuestionsURL": questionsAt, "WorkEnabled": s.opts.Work != nil,
		"Form": form, "Message": msg, "Actions": actions, "Editing": r.URL.Query().Has("edit") || code != http.StatusOK})
}

// specQuestionRow is an open question noted in a spec, with its answer.
type specQuestionRow struct {
	store.Question
	Key  string
	HTML template.HTML
}

func (s *Server) specQuestionRows(qs []store.Question) []specQuestionRow {
	var out []specQuestionRow
	for _, q := range qs {
		out = append(out, specQuestionRow{q, store.QuestionKey(q.Question), s.renderHTML(q.Question)})
	}
	return out
}

// answerSpecQuestion autosaves the answer (raw text body) to an open question
// noted in a spec.
func (s *Server) answerSpecQuestion(w http.ResponseWriter, r *http.Request) {
	_, sp, ok := s.loadSpec(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	answer := strings.TrimSpace(strings.ReplaceAll(string(body), "\r\n", "\n"))
	err = s.store.AnswerSpecQuestion(r.Context(), sp, r.PathValue("key"), answer, s.who(r.Context()).ID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "the spec no longer has this question; reload the page", http.StatusNotFound)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// changeFromAnswer fills in a new work item that changes what a spec built
// to what a person answered to one of its questions.
func (s *Server) changeFromAnswer(ctx context.Context, projectID, specID int64, key string) (store.WorkItem, error) {
	item := store.WorkItem{Type: store.WorkFeature}
	sp, err := s.store.Spec(ctx, projectID, specID)
	if err != nil {
		return item, err
	}
	qs, err := s.store.SpecQuestions(ctx, sp)
	if err != nil {
		return item, err
	}
	for _, q := range qs {
		if store.QuestionKey(q.Question) != key {
			continue
		}
		item.Title = "Change: " + sp.Title
		if r := []rune(item.Title); len(r) > 200 {
			item.Title = string(r[:199]) + "…"
		}
		item.ModuleID = sp.ModuleID
		item.DescriptionMD = fmt.Sprintf("Spec %d, \"%s\", was built with this left open:\n\n%s\n\nWhat we want:\n\n%s\n",
			sp.ID, sp.Title, q.Question, q.Answer)
		return item, nil
	}
	return item, store.ErrNotFound
}

// decideSpec applies a review action to a spec (form: action, note,
// version), then returns to the spec.
func (s *Server) decideSpec(w http.ResponseWriter, r *http.Request) {
	p, sp, ok := s.loadSpec(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	note := strings.ReplaceAll(r.PostFormValue("note"), "\r\n", "\n")
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	action := r.PostFormValue("action")
	err := s.store.DecideSpec(r.Context(), p.ID, sp.ID, action, note, version, s.who(r.Context()).ID)
	if isUserError(err) {
		sp.DecisionNote = note
		code := http.StatusUnprocessableEntity
		if errors.Is(err, store.ErrSpecStale) {
			code = http.StatusConflict
			if cur, err := s.store.Spec(r.Context(), p.ID, sp.ID); err == nil {
				sp = cur
			}
		}
		s.renderSpec(w, r, p, sp, nil, err.Error(), code)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if action == store.SpecApprove {
		s.autoStart(r.Context(), p.ID, sp.ModuleKey)
	}
	http.Redirect(w, r, specURL(p.ID, sp.ID), http.StatusSeeOther)
}

// editSpec saves a spec's title, summary and plan (form: title, summary,
// body, version). A refused save shows the form again with the input kept.
func (s *Server) editSpec(w http.ResponseWriter, r *http.Request) {
	p, sp, ok := s.loadSpec(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	form := &specForm{Title: r.PostFormValue("title"), Summary: r.PostFormValue("summary"), Body: r.PostFormValue("body"),
		Test: r.PostFormValue("test")}
	form.Version, _ = strconv.Atoi(r.PostFormValue("version"))
	_, err := s.store.EditSpec(r.Context(), p.ID, sp.ID, form.Title, form.Summary, form.Body, form.Test, form.Version, s.who(r.Context()).ID)
	if isUserError(err) {
		code := http.StatusUnprocessableEntity
		if errors.Is(err, store.ErrSpecStale) {
			code = http.StatusConflict
		}
		s.renderSpec(w, r, p, sp, form, err.Error(), code)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, specURL(p.ID, sp.ID), http.StatusSeeOther)
}

func specURL(projectID, specID int64) string {
	return specsURL(projectID) + "/" + strconv.FormatInt(specID, 10)
}
