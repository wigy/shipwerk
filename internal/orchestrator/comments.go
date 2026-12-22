package orchestrator

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

const (
	CommentInterval      = 2 * time.Minute // between looks at the pull requests' comments
	MaxCommentFeedback   = 24 << 10        // bytes of comments given to the coder at once
	feedbackConflict     = "conflict"
	feedbackPR           = "pr"
	commentFeedbackIntro = "People with write access to the repository commented on pull request #%d. Implement what they ask for. " +
		"Change nothing only if no comment asks for a change (thanks, a question): then answer in your summary. Don't reply on GitHub.\n"
)

// readComments stores new comments on the job's pull request as feedback
// for the coding agent, if their author can write to the repository;
// others' and bots' comments are ignored. It returns the authors whose
// comments wait for the coding agent: new ones, or ones stored by an
// earlier call that didn't get to send the job back.
func (o *Orchestrator) readComments(ctx context.Context, j store.Job, gr github.Repo) (waiting bool, authors []string, err error) {
	comments, err := o.GitHub.Comments(ctx, gr, j.PRNumber)
	if err != nil {
		return false, nil, err
	}
	seen, err := o.store.PRCommentsSeen(ctx, j.ID)
	if err != nil {
		return false, nil, err
	}
	canWrite := map[string]bool{}
	var handled []store.PRComment
	var b strings.Builder
	for _, c := range comments {
		if seen[store.PRComment{Kind: c.Kind, ID: c.ID}] {
			continue
		}
		ok, known := canWrite[c.Author]
		if !known && !c.Bot {
			if ok, err = o.GitHub.CanWrite(ctx, gr, c.Author); err != nil {
				return false, nil, err // nothing is marked seen: looked at again
			}
			canWrite[c.Author] = ok
		}
		handled = append(handled, store.PRComment{Kind: c.Kind, ID: c.ID, Author: c.Author, Accepted: ok})
		if !ok {
			continue
		}
		if !slices.Contains(authors, "@"+c.Author) {
			authors = append(authors, "@"+c.Author)
		}
		where := ""
		if c.Path != "" {
			where = " on " + c.Path
			if c.Line > 0 {
				where += fmt.Sprintf(":%d", c.Line)
			}
		}
		fmt.Fprintf(&b, "\n### @%s%s\n\n%s\n", c.Author, where, strings.TrimSpace(c.Body))
	}
	if len(handled) > 0 {
		body := b.String()
		if len(body) > MaxCommentFeedback {
			body = strings.ToValidUTF8(body[:MaxCommentFeedback], "") + "\n…(truncated)"
		}
		if body != "" {
			body = fmt.Sprintf(commentFeedbackIntro, j.PRNumber) + github.Redact(body)
		}
		if err := o.store.AddPRComments(context.WithoutCancel(ctx), j.ID, handled, body); err != nil {
			return false, nil, err
		}
	}
	pending, err := o.store.JobFeedback(ctx, j.ID, true)
	if err != nil {
		return false, nil, err
	}
	return slices.ContainsFunc(pending, func(f store.Feedback) bool { return f.Source == feedbackPR }), authors, nil
}

func commentsMessage(j store.Job, authors []string) string {
	by := ""
	if len(authors) > 0 {
		by = " by " + strings.Join(authors, ", ")
	}
	return fmt.Sprintf("Comments on pull request #%d%s; back to the coding agent.", j.PRNumber, by)
}

// CheckComments looks for new comments on every pull request that waits
// for CI, testing or the merge, also while its job waits for a person, and
// sends jobs with comments to implement back to the coding agent. The
// merge step looks once more itself, so no comment is merged over.
func (o *Orchestrator) CheckComments(ctx context.Context) {
	jobs, err := o.store.PRJobs(ctx)
	if err != nil {
		log.Printf("orchestrator: comments: %v", err)
		return
	}
	resumed := false
	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		repo, err := o.store.Repository(ctx, j.ProjectID, j.RepositoryID)
		if err != nil {
			continue // the job's own step reports it
		}
		gr, ok := github.ParseRepo(repo.URL)
		if !ok {
			continue
		}
		// A pull request people merged on GitHub ends the job: the merge step
		// looks at it first. A running step or a queued merge step sees it
		// on its own.
		if j.Status == store.JobWaiting || j.Status == store.JobQueued && j.Stage != store.StageMerge {
			if pr, err := o.GitHub.GetPR(ctx, gr, j.PRNumber); err == nil && pr.Merged {
				if err := o.store.ResumeJob(ctx, j.ProjectID, j.ID, o.systemActor(ctx), store.StageMerge, nil,
					fmt.Sprintf("Pull request #%d was merged on GitHub.", pr.Number)); err != nil {
					log.Printf("orchestrator: job %d: %v", j.ID, err)
				}
				resumed = true
				continue
			}
		}
		waiting, authors, err := o.readComments(ctx, j, gr)
		if err != nil {
			log.Printf("orchestrator: comments of job %d: %v", j.ID, github.Redact(err.Error()))
			continue
		}
		if !waiting {
			continue
		}
		// If a step started or the job ended meanwhile this refuses, and the
		// feedback waits for the next look.
		if err := o.store.ResumeJob(ctx, j.ProjectID, j.ID, o.systemActor(ctx), store.StageImplement,
			store.JobFields{"merge_confirmed_head": ""}, commentsMessage(j, authors)); err != nil {
			log.Printf("orchestrator: comments of job %d: %v", j.ID, err)
			continue
		}
		resumed = true
	}
	if resumed {
		o.Dispatch(context.Background())
	}
}

// watchComments runs CheckComments every interval until ctx ends.
func (o *Orchestrator) watchComments(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			o.CheckComments(ctx)
		}
	}
}
