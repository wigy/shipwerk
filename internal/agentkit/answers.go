package agentkit

import (
	"fmt"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// AnswersGuide tells an agent how to use people's answers to questions that
// were asked about various parts of the project.
const AnswersGuide = "Oldest first, each with what it was asked about. An answer counts wherever it applies, not only there. " +
	"When two disagree, the one about the spec, module or work item you are working on wins, else the later one."

// Answers lists people's answers for a prompt, each with what it was asked
// about. Unanswered questions are left out, and so are answers that became a
// decision: prompts have the decisions.
func Answers(qs []store.Question) string {
	var b strings.Builder
	for _, q := range qs {
		if a := strings.TrimSpace(q.Answer); a != "" && q.DecisionID == 0 {
			fmt.Fprintf(&b, "About %s\nQ: %s\nA: %s\n\n", q.About(), strings.TrimSpace(q.Question), a)
		}
	}
	return b.String()
}
