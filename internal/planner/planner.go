// Package planner runs the vision_to_plan agent: it sends a project's vision,
// current plan and answered questions to the model, and turns the reply into
// modules, relations and new questions.
package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/store"
)

const AgentKey = "vision_to_plan"

// RelationKinds are the UML-like relation kinds a plan may use.
var RelationKinds = []string{"uses", "depends_on", "contains", "extends"}

// outputContract is appended to the agent's editable system prompt. It fixes
// the reply format the code parses, independent of the prompt in settings.
const outputContract = `## Output format

Reply with one JSON object and nothing else (no Markdown fences, no commentary):

{
  "modules": [
    {
      "key": "kebab-case identifier; keep keys of existing modules unchanged",
      "title": "short name",
      "summary": "one sentence",
      "description": "full Markdown description"
    }
  ],
  "relations": [
    {"from": "module key", "to": "module key", "kind": "uses | depends_on | contains | extends", "label": "optional short verb phrase"}
  ],
  "questions": [
    {"question": "what you need to know", "reason": "how the answer affects the plan"}
  ]
}

Always return the complete plan: modules missing from your reply are removed.
A module's "status" in the current plan (planned, in_progress, complete) is set by humans: use it to know what already exists, and keep the key of a module that is in progress or complete. Do not return a status, and do not describe status or progress in descriptions.
"questions" lists only new questions; do not repeat questions already asked. Use an empty array when nothing is unclear.`

// Input is what one planning run is based on.
type Input struct {
	Vision     string
	Decisions  []store.Item
	Milestones []store.Item
	Modules    []store.Module
	Relations  []store.Relation
	Questions  []store.Question
}

// Prompt builds the user message for a run.
func Prompt(in Input) string {
	var b strings.Builder
	b.WriteString("# Vision\n\n")
	b.WriteString(strings.TrimSpace(in.Vision))
	b.WriteString("\n")
	writeItems(&b, "Decisions already made (follow them; superseded ones are history)", in.Decisions)
	writeItems(&b, "Milestones", in.Milestones)
	b.WriteString("\n# Current plan\n\n")
	if len(in.Modules) == 0 {
		b.WriteString("There is no plan yet.\n")
	} else {
		type mod struct {
			Key         string `json:"key"`
			Title       string `json:"title"`
			Summary     string `json:"summary"`
			Description string `json:"description"`
			Status      string `json:"status"` // set by humans, read-only for the agent
		}
		type rel struct {
			From  string `json:"from"`
			To    string `json:"to"`
			Kind  string `json:"kind"`
			Label string `json:"label,omitempty"`
		}
		cur := struct {
			Modules   []mod `json:"modules"`
			Relations []rel `json:"relations"`
		}{Modules: []mod{}, Relations: []rel{}}
		for _, m := range in.Modules {
			cur.Modules = append(cur.Modules, mod{m.Key, m.Title, m.Summary, m.BodyMD, m.Status})
		}
		for _, r := range in.Relations {
			cur.Relations = append(cur.Relations, rel{r.From, r.To, r.Kind, r.Label})
		}
		data, _ := json.MarshalIndent(cur, "", "  ")
		b.Write(data)
		b.WriteString("\n")
	}
	var answered, open []store.Question
	for _, q := range in.Questions {
		if strings.TrimSpace(q.Answer) != "" {
			answered = append(answered, q)
		} else {
			open = append(open, q)
		}
	}
	if len(answered) > 0 {
		b.WriteString("\n# Answers to your questions\n")
		for _, q := range answered {
			fmt.Fprintf(&b, "\nQ: %s\nA (%s): %s\n", q.Question, q.AnsweredBy, strings.TrimSpace(q.Answer))
		}
	}
	if len(open) > 0 {
		b.WriteString("\n# Questions not answered yet (do not ask again)\n\n")
		for _, q := range open {
			fmt.Fprintf(&b, "- %s\n", q.Question)
		}
	}
	b.WriteString("\nReturn the complete updated plan.")
	return b.String()
}

func writeItems(b *strings.Builder, heading string, items []store.Item) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "\n# %s\n", heading)
	for _, it := range items {
		fmt.Fprintf(b, "\n## %s (%s)\n", it.Title, strings.ReplaceAll(it.Status, "_", " "))
		if body := strings.TrimSpace(it.BodyMD); body != "" {
			b.WriteString("\n" + body + "\n")
		}
	}
}

// System combines the configured prompt with the fixed output contract.
func System(agentPrompt string) string {
	return strings.TrimSpace(agentPrompt) + "\n\n" + outputContract
}

type reply struct {
	Modules []struct {
		Key         string `json:"key"`
		Title       string `json:"title"`
		Summary     string `json:"summary"`
		Description string `json:"description"`
	} `json:"modules"`
	Relations []struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Kind  string `json:"kind"`
		Label string `json:"label"`
	} `json:"relations"`
	Questions []struct {
		Question string `json:"question"`
		Reason   string `json:"reason"`
	} `json:"questions"`
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Parse validates a model reply and converts it into a plan. Relations to
// unknown modules, self-relations and duplicates are dropped; an unknown kind
// becomes "uses".
func Parse(text string) (store.Plan, error) {
	text = strings.TrimSpace(text)
	start, end := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	if start < 0 || end < start {
		return store.Plan{}, errors.New("reply contains no JSON object")
	}
	var r reply
	dec := json.NewDecoder(strings.NewReader(text[start : end+1]))
	if err := dec.Decode(&r); err != nil {
		return store.Plan{}, fmt.Errorf("reply is not valid JSON: %w", err)
	}

	var plan store.Plan
	seen := map[string]bool{}
	for i, m := range r.Modules {
		key := slug(m.Key)
		if key == "" {
			key = slug(m.Title)
		}
		title := strings.TrimSpace(m.Title)
		if key == "" || title == "" {
			return store.Plan{}, fmt.Errorf("module %d has no key or title", i+1)
		}
		if seen[key] {
			return store.Plan{}, fmt.Errorf("module key %q is used twice", key)
		}
		seen[key] = true
		plan.Modules = append(plan.Modules, store.Module{
			Key: key, Title: title,
			Summary: strings.TrimSpace(m.Summary),
			BodyMD:  strings.TrimSpace(m.Description),
		})
	}
	if len(plan.Modules) == 0 {
		return store.Plan{}, errors.New("reply has no modules")
	}

	dup := map[store.Relation]bool{}
	for _, rel := range r.Relations {
		out := store.Relation{From: slug(rel.From), To: slug(rel.To), Kind: rel.Kind, Label: strings.TrimSpace(rel.Label)}
		if !seen[out.From] || !seen[out.To] || out.From == out.To {
			continue
		}
		if !validKind(out.Kind) {
			out.Kind = "uses"
		}
		k := store.Relation{From: out.From, To: out.To, Kind: out.Kind}
		if dup[k] {
			continue
		}
		dup[k] = true
		plan.Relations = append(plan.Relations, out)
	}
	for _, q := range r.Questions {
		if t := strings.TrimSpace(q.Question); t != "" {
			plan.Questions = append(plan.Questions, store.Question{Question: t, Reason: strings.TrimSpace(q.Reason)})
		}
	}
	return plan, nil
}

func validKind(k string) bool {
	for _, v := range RelationKinds {
		if v == k {
			return true
		}
	}
	return false
}

// Run executes one planning run that StartRun already recorded. On a reply
// that doesn't parse, the model is asked once to correct it.
func Run(ctx context.Context, st *store.Store, client *llm.Client, agent store.Agent, projectID, runID int64, prompt string) error {
	req := llm.Request{
		Model:     agent.Model,
		MaxTokens: 16000,
		System:    System(agent.SystemPrompt),
		Messages:  []llm.Message{{Role: "user", Content: prompt}},
	}
	var in, out int
	var text string
	var plan store.Plan
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var res llm.Response
		res, err = client.Messages(ctx, req)
		if err != nil {
			break
		}
		in, out = in+res.Usage.InputTokens, out+res.Usage.OutputTokens
		text = res.Text()
		if plan, err = Parse(text); err == nil {
			break
		}
		req.Messages = append(req.Messages,
			llm.Message{Role: "assistant", Content: text},
			llm.Message{Role: "user", Content: "Your reply could not be used: " + err.Error() +
				". Reply again with only the JSON object described in the output format."})
	}
	if err != nil {
		return errors.Join(err, st.FailRun(context.WithoutCancel(ctx), runID, text, err.Error(), in, out))
	}
	if err := st.ApplyPlan(ctx, projectID, runID, agent.ActorID, plan, text, in, out); err != nil {
		return errors.Join(err, st.FailRun(context.WithoutCancel(ctx), runID, text, "saving plan: "+err.Error(), in, out))
	}
	return nil
}
