// Package importer runs the code_to_project agent ("Import agent"): for a
// project that already has code, it finds the vision in the repository's
// documents (or sketches one from the code) and maps the code into modules
// with their status, so planning starts from what exists. It runs through
// the Claude Code CLI with read-only tools in a copy of the code.
package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/wigy/shipwerk/internal/agentkit"
	"github.com/wigy/shipwerk/internal/manifest"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/store"
)

const AgentKey = "code_to_project"

// Tools let the import agent read the code and nothing else.
const Tools = "Read,Glob,Grep"

// Vision sources.
const (
	VisionFound    = "found"    // taken from the repository's documents
	VisionSketched = "sketched" // written from the code; people correct it
)

// outputContract is appended to the agent's editable system prompt.
const outputContract = `## The code

The working directory holds the project's code: the default branch of each repository, as listed under "Code" in the input. Read the documentation and enough of the code to describe it truthfully. You can't change files or run commands, and the copy has no Git history.

## Output format

Reply with one JSON object and nothing else (no Markdown fences, no commentary):

{
  "vision": {
    "source": "found | sketched",
    "files": ["paths of the documents the vision comes from, when found"],
    "markdown": "the vision in Markdown"
  },
  "modules": [
    {
      "key": "kebab-case identifier",
      "title": "short name",
      "summary": "one sentence",
      "description": "full Markdown description: what it does, its main files, how it connects to other modules",
      "status": "complete | in_progress | planned"
    }
  ],
  "relations": [
    {"from": "module key", "to": "module key", "kind": "uses | depends_on | contains | extends", "label": "optional short verb phrase"}
  ],
  "test_commands": {"repository name": "one command that runs all of its automated tests, or empty when it has none"},
  "questions": [
    {"question": "what you need to know", "reason": "how the answer affects the plan"}
  ]
}

The vision describes the project, not its modules or their progress: no status, no list of what is done. "found" means its text comes from the files listed; "sketched" means you wrote it from the code, and it starts with a sentence saying so.
A module is complete when the code does what it is for, in_progress when part of it exists, planned when the documents promise it but there is no code for it.
Give a test command only when the code shows how its tests run (a Makefile target, package.json script, go test, pytest and so on). Use an empty questions array when nothing is unclear.`

// System combines the configured prompt with the fixed output contract.
func System(agentPrompt string) string {
	return strings.TrimSpace(agentPrompt) + "\n\n" + outputContract
}

// Input is what an import run is based on.
type Input struct {
	Project      store.Project
	Repositories []store.Repository
	Code         []string // where each repository's code is, from Code.Notes
}

// Prompt builds the user message for an import run.
func Prompt(in Input) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Project\n\n%s\n", in.Project.Name)
	if d := strings.TrimSpace(in.Project.Description); d != "" {
		b.WriteString("\n" + d + "\n")
	}
	if len(in.Repositories) > 0 {
		b.WriteString("\n# Git repositories\n\n")
		for _, r := range in.Repositories {
			fmt.Fprintf(&b, "- %s: %s (default branch %s)\n", r.Name, r.URL, r.DefaultBranch)
		}
	}
	b.WriteString("\n# Code\n\n")
	if len(in.Code) == 0 {
		b.WriteString("No code is available.\n")
	} else {
		b.WriteString(strings.Join(in.Code, "\n") + "\n")
	}
	if in.Project.Icon == "" {
		b.WriteString("\n" + manifest.IconGuide)
	}
	b.WriteString("\nFind or sketch the project's vision and map its code into modules.")
	return b.String()
}

// Result is a usable reply.
type Result struct {
	VisionSource string // VisionFound or VisionSketched
	VisionFiles  []string
	Vision       string
	Plan         store.Plan        // modules carry their status
	TestCmds     map[string]string // by repository name
}

// Parse validates a reply. The plan is parsed as the planner's is, and each
// module must also have a status.
func Parse(text string) (Result, error) {
	plan, err := planner.Parse(text)
	if err != nil {
		return Result{}, err
	}
	raw, err := agentkit.ExtractJSON(text)
	if err != nil {
		return Result{}, err
	}
	var r struct {
		Vision struct {
			Source   string   `json:"source"`
			Files    []string `json:"files"`
			Markdown string   `json:"markdown"`
		} `json:"vision"`
		Modules []struct {
			Status string `json:"status"`
		} `json:"modules"`
		TestCmds map[string]string `json:"test_commands"`
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return Result{}, fmt.Errorf("reply is not valid JSON: %w", err)
	}
	res := Result{Plan: plan, VisionSource: strings.TrimSpace(r.Vision.Source), Vision: strings.TrimSpace(r.Vision.Markdown)}
	switch {
	case res.Vision == "":
		return Result{}, errors.New("reply has no vision")
	case res.VisionSource != VisionFound && res.VisionSource != VisionSketched:
		return Result{}, fmt.Errorf(`vision source %q is neither "found" nor "sketched"`, res.VisionSource)
	}
	if res.VisionSource == VisionFound {
		for _, f := range r.Vision.Files {
			if f = strings.TrimSpace(f); f != "" {
				res.VisionFiles = append(res.VisionFiles, f)
			}
		}
	}
	// planner.Parse keeps the modules in order and refuses any it can't use,
	// so the reply's modules line up with the plan's.
	for i := range res.Plan.Modules {
		status := strings.TrimSpace(r.Modules[i].Status)
		if !slices.Contains(store.ModuleStatuses, status) {
			return Result{}, fmt.Errorf("module %q has status %q; use complete, in_progress or planned", res.Plan.Modules[i].Key, status)
		}
		res.Plan.Modules[i].Status = status
	}
	for name, cmd := range r.TestCmds {
		if cmd = strings.TrimSpace(cmd); cmd != "" && !strings.ContainsAny(cmd, "\n\r\x00") {
			if res.TestCmds == nil {
				res.TestCmds = map[string]string{}
			}
			res.TestCmds[strings.TrimSpace(name)] = cmd
		}
	}
	return res, nil
}
