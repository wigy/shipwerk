package web

import (
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/store"
)

// The planning button says the same on the board, the summary and the
// planning page: what pressing it would do, or why it can't be pressed.
func TestPlanButton(t *testing.T) {
	e := newEnv(t, Options{})
	ctx := t.Context()
	check := func(when, want string) {
		t.Helper()
		for _, path := range []string{"", "/summary", "/planning"} {
			page := get(t, e.ts.URL+"/projects/1"+path)
			_, form, ok := strings.Cut(page, `action="/projects/1/planning/runs"`)
			form, _, _ = strings.Cut(form, "</form>")
			if !ok || !strings.Contains(form, want) {
				t.Errorf("%s, page %q: want %s in %s", when, path, want, form)
			}
		}
	}
	vision, _ := e.st.ContextByName(ctx, "vision")
	save := func(body string) {
		t.Helper()
		time.Sleep(5 * time.Millisecond) // timestamps are in milliseconds
		if err := e.st.SaveDocument(ctx, 1, vision.ID, e.actor.ID, body); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	const enabled = `<button type="submit" title=`
	save("")
	check("no vision", `class="unavailable" disabled title="Planning starts from the project&#39;s vision">Write the vision first<`)
	save("# A shop")
	check("no plan", enabled)
	check("no plan", ">Launch planning<")
	e.plan(t, "a")
	check("nothing changed", `class="secondary" title=`)
	check("nothing changed", ">Plan again<")
	save("# A bigger shop")
	check("vision changed", enabled)
	check("vision changed", ">Continue planning<")
	e.plan(t, "a")
	check("planned again", ">Plan again<")
	time.Sleep(5 * time.Millisecond)
	if _, err := e.st.CreateItem(ctx, store.Decisions, 1, "Use SQLite", e.actor.ID); err != nil {
		t.Fatal(err)
	}
	check("new decision", ">Continue planning<")

	agent, _ := e.st.Agent(ctx, planner.AgentKey)
	if _, err := e.st.SetAgentStopped(ctx, agent.ID, true, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	check("agent stopped", ">Planner is stopped<")
	if _, err := e.st.SetAgentStopped(ctx, agent.ID, false, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.StartRun(ctx, 1, agent, 0, e.actor.ID, "p"); err != nil {
		t.Fatal(err)
	}
	check("planning", "disabled title=")
	check("planning", ">Agent is working…<")
}
