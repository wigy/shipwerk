// Package specwriter runs the module_to_specs agent: for one module of the
// plan it writes one or more implementation specs, which then wait for human
// approval.
package specwriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wigy/shipwerk/internal/agentkit"
	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/store"
)

const AgentKey = "module_to_specs"

// MaxSpecs caps how many specs one run may add.
const MaxSpecs = 12

const outputContract = `## Output format

Reply with one JSON object and nothing else (no Markdown fences, no commentary):

{
  "specs": [
    {
      "title": "short imperative name of the unit of work",
      "summary": "one or two sentences",
      "plan": "the full spec in Markdown"
    }
  ]
}

Return only new specs, in implementation order, at least one.`

// Input is what a spec run is based on.
type Input struct {
	Vision        string
	Decisions     []store.Item
	Milestones    []store.Item
	Repositories  []store.Repository
	Module        store.Module
	Modules       []store.Module // the whole plan, to describe neighbours
	Relations     []store.Relation
	ExistingSpecs []store.Spec // already written for this module
}

func System(agentPrompt string) string {
	return strings.TrimSpace(agentPrompt) + "\n\n" + outputContract
}

func label(s string) string { return strings.ReplaceAll(s, "_", " ") }

// Prompt builds the user message for a spec run.
func Prompt(in Input) string {
	var b strings.Builder
	b.WriteString("# Vision\n\n" + strings.TrimSpace(in.Vision) + "\n")
	items := func(heading string, list []store.Item) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n# %s\n", heading)
		for _, it := range list {
			fmt.Fprintf(&b, "\n## %s (%s)\n", it.Title, label(it.Status))
			if body := strings.TrimSpace(it.BodyMD); body != "" {
				b.WriteString("\n" + body + "\n")
			}
		}
	}
	items("Decisions already made (follow them; superseded ones are history)", in.Decisions)
	items("Milestones", in.Milestones)
	if len(in.Repositories) > 0 {
		b.WriteString("\n# Git repositories\n\n")
		for _, r := range in.Repositories {
			fmt.Fprintf(&b, "- %s: %s (default branch %s)\n", r.Name, r.URL, r.DefaultBranch)
		}
	}

	m := in.Module
	fmt.Fprintf(&b, "\n# Module to implement: %s (key %q, status %s)\n\n%s\n", m.Title, m.Key, label(m.Status), m.Summary)
	if body := strings.TrimSpace(m.BodyMD); body != "" {
		b.WriteString("\n" + body + "\n")
	}

	byKey := map[string]store.Module{}
	for _, x := range in.Modules {
		byKey[x.Key] = x
	}
	var rel []string
	for _, r := range in.Relations {
		var other store.Module
		var line string
		switch m.Key {
		case r.From:
			other = byKey[r.To]
			line = fmt.Sprintf("this module %s %s", label(r.Kind), other.Title)
		case r.To:
			other = byKey[r.From]
			line = fmt.Sprintf("%s %s this module", other.Title, label(r.Kind))
		default:
			continue
		}
		if r.Label != "" {
			line += " (" + r.Label + ")"
		}
		rel = append(rel, fmt.Sprintf("- %s. %s [%s]: %s", line, other.Title, label(other.Status), other.Summary))
	}
	if len(rel) > 0 {
		b.WriteString("\n# Related modules\n\n" + strings.Join(rel, "\n") + "\n")
	}

	if len(in.ExistingSpecs) > 0 {
		b.WriteString("\n# Specs this module already has (do not repeat them)\n")
		for _, sp := range in.ExistingSpecs {
			fmt.Fprintf(&b, "\n## %s (%s)\n\n%s\n", sp.Title, label(sp.Status), sp.Summary)
			if sp.Status == store.SpecRejected && sp.DecisionNote != "" {
				fmt.Fprintf(&b, "\nRejected by %s: %s\n", sp.DecidedBy, sp.DecisionNote)
			}
		}
	}
	b.WriteString("\nWrite the specs to implement this module.")
	return b.String()
}

// Parse validates a reply into specs.
func Parse(text string) ([]store.Spec, error) {
	raw, err := agentkit.ExtractJSON(text)
	if err != nil {
		return nil, err
	}
	var r struct {
		Specs []struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
			Plan    string `json:"plan"`
		} `json:"specs"`
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return nil, fmt.Errorf("reply is not valid JSON: %w", err)
	}
	if len(r.Specs) == 0 {
		return nil, errors.New("reply has no specs")
	}
	if len(r.Specs) > MaxSpecs {
		return nil, fmt.Errorf("reply has %d specs; write at most %d larger ones", len(r.Specs), MaxSpecs)
	}
	out := make([]store.Spec, 0, len(r.Specs))
	for i, sp := range r.Specs {
		title, plan := strings.TrimSpace(sp.Title), strings.TrimSpace(sp.Plan)
		if title == "" || plan == "" {
			return nil, fmt.Errorf("spec %d has no title or plan", i+1)
		}
		out = append(out, store.Spec{Title: title, Summary: strings.TrimSpace(sp.Summary), BodyMD: plan})
	}
	return out, nil
}

// Run executes one spec run that StartRun already recorded for module m.
func Run(ctx context.Context, st *store.Store, client *llm.Client, agent store.Agent, projectID, runID int64, m store.Module, prompt string) error {
	specs, res, err := agentkit.CallJSON(ctx, client, agent, System(agent.SystemPrompt), prompt, Parse)
	return agentkit.Finish(ctx, st, runID, res, err, func() error {
		return st.ApplySpecs(ctx, projectID, runID, agent.ActorID, m, specs, res.Text, res.InputTokens, res.OutputTokens)
	})
}
