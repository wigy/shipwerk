// Package agentkit holds what all agents share: asking a model for a JSON
// reply and recovering once from an unusable one.
package agentkit

import (
	"context"
	"errors"
	"strings"

	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/store"
)

// Result is the raw outcome of a call, kept on the run record.
type Result struct {
	Text         string // last reply
	InputTokens  int
	OutputTokens int
}

// ExtractJSON returns the outermost {...} of a reply, tolerating Markdown
// fences or stray prose around it.
func ExtractJSON(text string) (string, error) {
	text = strings.TrimSpace(text)
	start, end := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	if start < 0 || end < start {
		return "", errors.New("reply contains no JSON object")
	}
	return text[start : end+1], nil
}

// CallJSON sends prompt to the agent's model with the given system prompt and
// parses the reply. If parse rejects it, the model is told why and asked once
// more. Token usage accumulates over both attempts.
func CallJSON[T any](ctx context.Context, client *llm.Client, agent store.Agent, system, prompt string,
	parse func(string) (T, error)) (T, Result, error) {
	req := llm.Request{
		Model:     agent.Model,
		MaxTokens: 16000,
		System:    system,
		Messages:  []llm.Message{{Role: "user", Content: prompt}},
	}
	var res Result
	var out T
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var r llm.Response
		if r, err = client.Messages(ctx, req); err != nil {
			return out, res, err
		}
		res.InputTokens += r.Usage.InputTokens
		res.OutputTokens += r.Usage.OutputTokens
		res.Text = r.Text()
		if out, err = parse(res.Text); err == nil {
			return out, res, nil
		}
		req.Messages = append(req.Messages,
			llm.Message{Role: "assistant", Content: res.Text},
			llm.Message{Role: "user", Content: "Your reply could not be used: " + err.Error() +
				". Reply again with only the JSON object described in the output format."})
	}
	return out, res, err
}

// Finish records a call's outcome on its run: apply on success, otherwise
// mark the run failed (also when apply fails).
func Finish(ctx context.Context, st *store.Store, runID int64, res Result, callErr error, apply func() error) error {
	if callErr == nil {
		if callErr = apply(); callErr == nil {
			return nil
		}
		callErr = errors.New("saving result: " + callErr.Error())
	}
	return errors.Join(callErr, st.FailRun(context.WithoutCancel(ctx), runID, res.Text, callErr.Error(),
		res.InputTokens, res.OutputTokens))
}
