package publish

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/workspacekit"
)

const failureFile = "publish-failure.txt"

// FailurePath returns the file, relative to a workspace, that holds the full
// output of the last rejected publish.
func FailurePath() string { return workspacekit.SortieDir + "/" + failureFile }

var errNothing = errors.New("nothing to publish")

// Rejection is a publish that failed because of the work itself, so whoever
// did the work can correct it.
type Rejection struct {
	Summary string // one line, safe to store and to show
	Output  string // what the failed step printed; may hold anything a build prints
}

func (r *Rejection) Error() string {
	if r.Output == "" {
		return r.Summary
	}
	return r.Summary + "\n" + r.Output
}

// AutomaticPublisher publishes issues for the orchestrator, one call per step,
// so that the wait for CI between Push and Finish holds nothing.
type AutomaticPublisher struct {
	Publisher

	// FetchCI reads the CI result of one commit of the shared branch.
	FetchCI func(ctx context.Context, commit string) (domain.CIResult, error)

	// NoChangeState is where an issue without work to publish goes. Empty
	// means the target state.
	NoChangeState string
}

// Push brings the issue's work to the shared branch and returns the merge that
// holds it. Work that is already there is not pushed again. last is the merge
// of the issue's previous publish, returned when there is nothing newer; the
// result is empty when the issue never had work to publish. A [*Rejection]
// means that the work must change first.
func (p AutomaticPublisher) Push(ctx context.Context, issue domain.Issue, last string) (string, error) {
	j := p.newJob(issue, issue.State)
	for _, step := range []func(context.Context) error{j.locate, j.commit, j.fetch} {
		if err := step(ctx); err != nil {
			return "", err
		}
	}
	merged, err := j.publishedMerge(ctx)
	if err != nil || merged != "" {
		return merged, err
	}
	if err := j.mergeCheckPush(ctx); errors.Is(err, errNothing) {
		return last, nil
	} else if err != nil {
		return "", err
	}
	return j.merge, nil
}

// CheckCI returns whether CI passed for merge. A failed CI is a [*Rejection].
func (p AutomaticPublisher) CheckCI(ctx context.Context, merge string) (bool, error) {
	result, err := p.FetchCI(ctx, merge)
	if err != nil {
		return false, err
	}
	switch result.Status {
	case domain.CIStatusPassing:
		return true, nil
	case domain.CIStatusFailing:
		var failed, details []string
		for _, run := range result.CheckRuns {
			if run.Conclusion == domain.CheckConclusionFailure || run.Conclusion == domain.CheckConclusionTimedOut {
				failed = append(failed, run.Name)
				details = append(details, strings.TrimSpace(run.Name+" "+run.DetailsURL))
			}
		}
		return false, &Rejection{
			Summary: fmt.Sprintf("CI failed for %s on %s: %s", short(merge), p.Config.Branch, strings.Join(failed, ", ")),
			Output:  strings.TrimSpace(strings.Join(details, "\n") + "\n\n" + result.LogExcerpt),
		}
	default:
		return false, nil
	}
}

// Finish comments on the issue, moves it, and removes its worktree. It is
// repeated safely after a failure. An empty merge publishes no comment. Work
// that changed after the push is a [*Rejection]: CI never saw it.
func (p AutomaticPublisher) Finish(ctx context.Context, issue domain.Issue, merge string) error {
	j := p.newJob(issue, issue.State)
	if err := j.locate(ctx); err != nil {
		return err
	}
	target := p.Config.TargetState
	published := "HEAD"
	if merge != "" {
		j.merge, published = merge, merge+"^2"
	} else if p.NoChangeState != "" {
		target = p.NoChangeState
	}
	var err error
	if j.head, err = j.git(ctx, j.dir, "rev-parse", published); err != nil {
		return err
	}

	states, err := p.Tracker.FetchIssueStatesByIDs(ctx, []string{issue.ID})
	if err != nil {
		return fmt.Errorf("read the issue's state: %w", err)
	}
	state := states[issue.ID]
	moved := strings.EqualFold(state, target) // by an earlier call
	if !moved {
		if !strings.EqualFold(state, j.from) {
			return fmt.Errorf("%s left %q while it was published", issue.Identifier, j.from)
		}
		if err := j.unchanged(ctx); err != nil {
			return err
		}
	}
	switch {
	case moved:
	case merge == "":
		if err := p.Tracker.TransitionIssue(ctx, issue.ID, target); err != nil {
			return fmt.Errorf("move to %q: %w", target, err)
		}
	default:
		if err := j.tell(ctx); err != nil {
			return err
		}
	}
	if err := j.removeWorktree(ctx); err != nil {
		j.say("worktree kept: %s", err)
	}
	return nil
}

// unchanged fails when the worktree holds work that is not on the shared
// branch. Commits are compared with the branch and not with the published one,
// because the agent may have brought the branch into its own.
func (j *job) unchanged(ctx context.Context) error {
	left, err := j.uncommitted(ctx)
	if err != nil {
		return err
	}
	commits, err := j.git(ctx, j.dir, "rev-list", "HEAD", "^"+j.head, "^"+j.base)
	if err != nil {
		return err
	}
	if left != "" || commits != "" {
		return &Rejection{
			Summary: "the worktree changed after it was pushed, so CI did not check all of it",
			Output:  strings.TrimSpace(left + "\n" + commits),
		}
	}
	return nil
}

// Stop tells the people on the issue why it was not published and returns the
// identity of the comment.
func (p AutomaticPublisher) Stop(ctx context.Context, issue domain.Issue, reason string) (string, error) {
	facts := p.newJob(issue, "").facts()
	facts["branch"], facts["reason"] = p.Config.Branch, reason
	text, err := render(p.Config.Automatic.failureComment, facts)
	if err != nil {
		return "", fmt.Errorf("publish.automatic.failure_comment: %w", err)
	}
	return p.Tracker.CommentIssue(ctx, issue.ID, text)
}

// KeepOutput leaves output for the agent in [FailurePath].
func (p AutomaticPublisher) KeepOutput(ctx context.Context, issue domain.Issue, output string) error {
	j := p.newJob(issue, "")
	if err := j.locate(ctx); err != nil {
		return err
	}
	dir, err := workspacekit.OpenSortieDir(j.dir, true)
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // nothing is buffered in a directory handle
	return workspacekit.ReplaceFile(dir, failureFile, []byte(redact.Mask(output)+"\n"))
}
