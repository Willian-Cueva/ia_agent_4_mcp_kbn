package publish

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/workspacekit"
)

const failureFile = "publish-failure.txt"

// FailurePath returns the file, relative to a workspace, that holds the full
// output of the last rejected publish.
func FailurePath() string { return workspacekit.SortieDir + "/" + failureFile }

// merges holds the merge of each published repository, by its path.
type merges map[string]string

// text is the form the orchestrator stores: the bare merge when the workspace
// is the repository, otherwise a line "<merge> <path>" per repository.
func (m merges) text() string {
	lines := make([]string, 0, len(m))
	for _, path := range slices.Sorted(maps.Keys(m)) {
		lines = append(lines, strings.TrimSpace(m[path]+" "+path))
	}
	return strings.Join(lines, "\n")
}

func parseMerges(text string) merges {
	m := merges{}
	for line := range strings.Lines(text) {
		merge, path, _ := strings.Cut(strings.TrimSpace(line), " ")
		m[path] = merge
	}
	return m
}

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
// so that the wait for CI between them holds nothing: Push, then Next until it
// brings no new merge, each followed by CheckCI, then Finish. No call pushes
// more than one repository, so what it returns is all there is to remember.
type AutomaticPublisher struct {
	Publisher

	// FetchCI reads the CI result of one commit of a repository's shared
	// branch. It is not called for one that needs only its checks.
	FetchCI func(ctx context.Context, repository Repository, commit string) (domain.CIResult, error)

	// NoChangeState is where an issue without work to publish goes. Empty
	// means the target state.
	NoChangeState string
}

// Push merges and checks the issue's work in every repository, brings the
// first one to its shared branch, and returns the merges that hold work of the
// issue. Work that is already there is not pushed again, and holds back the
// repositories after it until [AutomaticPublisher.Next]. last is the result of
// the issue's previous publish, used where there is nothing newer; the result
// is empty when the issue never had work to publish. A [*Rejection] means that
// the work must change first.
func (p AutomaticPublisher) Push(ctx context.Context, issue domain.Issue, last string) (string, error) {
	j := p.newJob(issue, issue.State)
	pending, err := j.collect(ctx, nil, parseMerges(last))
	if err != nil {
		return "", err
	}
	if len(pending) != 0 {
		if err := j.mergeAndCheck(ctx, pending); err != nil {
			return "", err
		}
	}
	return j.pushFirst(ctx, pending, nil)
}

// Next brings the following repository to its shared branch once CI passed for
// every one in merge, and returns merge with the new one. It returns merge
// itself when no repository is left.
func (p AutomaticPublisher) Next(ctx context.Context, issue domain.Issue, merge string) (string, error) {
	passed := parseMerges(merge)
	if len(passed) == len(p.Config.Repositories) {
		return merge, nil
	}
	j := p.newJob(issue, issue.State)
	pending, err := j.collect(ctx, passed, nil)
	if err != nil {
		return "", err
	}
	if len(pending) != 0 && !pending[0].checkedMerge(ctx) {
		if err := j.mergeAndCheck(ctx, pending); err != nil {
			return "", err
		}
	}
	return j.pushFirst(ctx, pending, passed)
}

// pushFirst pushes the first pending repository, unless one before it holds a
// merge that is not in passed, and returns all merges on the shared branches.
func (j *job) pushFirst(ctx context.Context, pending []*tree, passed merges) (string, error) {
	published := j.merges()
	for _, t := range pending {
		delete(published, t.Path) // merged here, not pushed
	}
	for _, t := range j.trees {
		if len(pending) != 0 && t == pending[0] {
			if err := t.push(ctx); err != nil {
				return "", t.named(err)
			}
			published[t.Path] = t.merge
			break
		}
		if published[t.Path] != passed[t.Path] {
			break
		}
	}
	return published.text(), nil
}

// Unpublished reports whether the issue's worktrees hold work that the shared
// branches lack, as far as this computer knows: it asks no remote and changes
// nothing.
func (p AutomaticPublisher) Unpublished(ctx context.Context, issue domain.Issue) (bool, error) {
	j := p.newJob(issue, issue.State)
	if err := j.locate(ctx); err != nil {
		return false, err
	}
	for _, t := range j.trees {
		if t.ReadOnly {
			continue
		}
		if changes, err := t.changes(ctx); err != nil || changes != "" {
			return err == nil, t.named(err)
		}
	}
	return false, nil
}

// CheckCI returns whether CI passed for every merge in merge that has to wait
// for it. The others passed their checks before they were pushed. A failed CI
// is a [*Rejection].
func (p AutomaticPublisher) CheckCI(ctx context.Context, merge string) (bool, error) {
	recorded, all := parseMerges(merge), true
	for _, r := range p.Config.Repositories {
		commit := recorded[r.Path]
		if commit == "" || r.ChecksOnly {
			continue
		}
		passed, err := p.checkCI(ctx, r, commit)
		if err != nil {
			return false, (&tree{Repository: r}).named(err)
		}
		all = all && passed
	}
	return all, nil
}

func (p AutomaticPublisher) checkCI(ctx context.Context, r Repository, commit string) (bool, error) {
	result, err := p.FetchCI(ctx, r, commit)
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
			Summary: fmt.Sprintf("CI failed for %s on %s: %s", short(commit), r.Branch, strings.Join(failed, ", ")),
			Output:  strings.TrimSpace(strings.Join(details, "\n") + "\n\n" + result.LogExcerpt),
		}
	default:
		return false, nil
	}
}

// Finish comments on the issue, moves it, and removes its worktrees. It is
// repeated safely after a failure. An empty merge publishes no comment. Work
// that changed after the push is a [*Rejection]: nothing checked it.
func (p AutomaticPublisher) Finish(ctx context.Context, issue domain.Issue, merge string) error {
	j := p.newJob(issue, issue.State)
	if err := j.locate(ctx); err != nil {
		return err
	}
	target := p.Config.TargetState
	if merge == "" && p.NoChangeState != "" {
		target = p.NoChangeState
	}
	recorded := parseMerges(merge)
	for _, t := range j.trees {
		published := "HEAD"
		if t.merge = recorded[t.Path]; t.merge != "" {
			published = t.merge + "^2"
		}
		var err error
		if t.head, err = t.git(ctx, t.dir, "rev-parse", published); err != nil {
			return t.named(err)
		}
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
		for _, t := range j.trees {
			if err := t.unchanged(ctx); err != nil {
				return t.named(err)
			}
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
	j.removeWorktrees(ctx)
	return nil
}

// unchanged fails when the worktree holds work that is not on the shared
// branch.
func (t *tree) unchanged(ctx context.Context) error {
	changes, err := t.changes(ctx)
	if err == nil && changes != "" {
		err = &Rejection{Summary: "the worktree changed after it was pushed, so not all of it was checked", Output: changes}
	}
	return err
}

// Stop tells the people on the issue why it was not published and returns the
// identity of the comment. When the work spans several repositories, it also
// names the ones that merge says are on their shared branch.
func (p AutomaticPublisher) Stop(ctx context.Context, issue domain.Issue, merge, reason string) (string, error) {
	facts := p.newJob(issue, "").facts()
	recorded := parseMerges(merge)
	var branches, pushed []string
	for _, r := range p.Config.Repositories {
		if !r.ReadOnly && !slices.Contains(branches, r.Branch) {
			branches = append(branches, r.Branch)
		}
		if commit := recorded[r.Path]; commit != "" && r.Path != "" {
			pushed = append(pushed, r.place(commit))
		}
	}
	facts["branch"], facts["reason"] = strings.Join(branches, ", "), reason
	text, err := render(p.Config.Automatic.failureComment, facts)
	if err != nil {
		return "", fmt.Errorf("publish.automatic.failure_comment: %w", err)
	}
	if len(pushed) != 0 {
		text += "\n\nAlready pushed: " + strings.Join(pushed, ", ") + "."
	}
	return p.Tracker.CommentIssue(ctx, issue.ID, text)
}

// KeepOutput leaves output for the agent in [FailurePath].
func (p AutomaticPublisher) KeepOutput(ctx context.Context, issue domain.Issue, output string) error {
	j := p.newJob(issue, "")
	if err := j.locate(ctx); err != nil {
		return err
	}
	dir, err := workspacekit.OpenSortieDir(j.root, true)
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // nothing is buffered in a directory handle
	return workspacekit.ReplaceFile(dir, failureFile, []byte(redact.Mask(output)+"\n"))
}
