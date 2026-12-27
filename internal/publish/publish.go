// Package publish delivers an issue's finished work: it commits the worktree,
// merges it into a shared branch, checks the merged tree, pushes it, and only
// then tells the tracker. Every step before the push leaves the remote and the
// tracker untouched, and a run repeated after a later failure finishes the
// steps that are left.
package publish

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/workspace"
	"github.com/sortie-ai/sortie/internal/workspacekit"
)

// Tracker is the part of [domain.TrackerAdapter] a publish uses.
type Tracker interface {
	FetchIssuesByStates(ctx context.Context, states []string) ([]domain.Issue, error)
	FetchIssueStatesByIDs(ctx context.Context, issueIDs []string) (map[string]string, error)
	FetchIssueComments(ctx context.Context, issueID string) ([]domain.Comment, error)
	CommentIssue(ctx context.Context, issueID string, text string) (string, error)
	TransitionIssue(ctx context.Context, issueID string, targetState string) error
}

// Publisher publishes the issues of one workflow.
type Publisher struct {
	Config        Config
	Tracker       Tracker
	WorkspaceRoot string

	// Progress receives one line per finished step. Nil discards them.
	Progress func(line string)
}

// job is one publish in progress.
type job struct {
	Publisher
	issue  domain.Issue
	from   string // the state the issue must still be in when its work is pushed
	dir    string // the issue's worktree
	branch string
	base   string // tracking ref of the shared branch
	head   string // commit being published
	merge  string // commit that brings head into the shared branch
}

// Publish delivers the issue identifier names. Running it is the approval: it
// asks nothing. An error returned after the push says that the work is already
// published.
func (p Publisher) Publish(ctx context.Context, identifier string) error {
	if p.Config.Automatic != nil {
		return errors.New("publish.automatic is set: Sortie publishes finished issues itself")
	}
	j := p.newJob(domain.Issue{}, p.Config.FromState)
	if err := j.find(ctx, identifier); err != nil {
		return err
	}
	if err := j.locate(ctx); err != nil {
		return err
	}
	if err := j.commit(ctx); err != nil {
		return err
	}
	if err := j.fetch(ctx); err != nil {
		return err
	}

	merged, err := j.publishedMerge(ctx)
	if err != nil {
		return err
	}
	if merged != "" {
		j.merge = merged
		j.say("already on %s as %s", p.Config.Branch, short(j.merge))
	} else if err := j.mergeCheckPush(ctx); err != nil {
		return err
	}

	if err := j.tell(ctx); err != nil {
		return fmt.Errorf("%s is on %s as %s, but the tracker is not up to date; publish again to finish: %w",
			j.issue.Identifier, p.Config.Branch, short(j.merge), err)
	}
	if err := j.removeWorktree(ctx); err != nil {
		j.say("worktree kept: %s", err)
	}
	return nil
}

func (p Publisher) newJob(issue domain.Issue, from string) *job {
	return &job{Publisher: p, issue: issue, from: from, base: "refs/remotes/" + p.Config.Remote + "/" + p.Config.Branch}
}

func (j *job) say(format string, args ...any) {
	if j.Progress != nil {
		j.Progress(fmt.Sprintf(format, args...))
	}
}

// find reads the issue in the state it is published from.
func (j *job) find(ctx context.Context, identifier string) error {
	issues, err := j.Tracker.FetchIssuesByStates(ctx, []string{j.from})
	if err != nil {
		return fmt.Errorf("read issues in %q: %w", j.from, err)
	}
	for _, issue := range issues {
		if strings.EqualFold(issue.Identifier, identifier) && strings.EqualFold(issue.State, j.from) {
			j.issue = issue
			break
		}
	}
	if j.issue.ID == "" {
		return fmt.Errorf("%s is not in %q, the state issues are published from", identifier, j.from)
	}
	return nil
}

// locate finds the issue's worktree and its branch.
func (j *job) locate(ctx context.Context) error {
	located, err := workspace.ComputePath(j.WorkspaceRoot, j.issue.Identifier)
	if err != nil {
		return err
	}
	j.dir = located.Path
	// Git answers from an enclosing repository when the directory is not one.
	top, err := j.git(ctx, j.dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if !sameDir(top, j.dir) {
		return fmt.Errorf("%s is not the root of a Git worktree", j.dir)
	}
	if j.branch, err = j.git(ctx, j.dir, "symbolic-ref", "--short", "HEAD"); err != nil {
		return fmt.Errorf("the worktree is not on a branch: %w", err)
	}
	if j.branch == j.Config.Branch {
		return fmt.Errorf("the worktree is on %s itself, not on a branch of its own", j.branch)
	}
	return nil
}

// commit records everything the worktree holds, except the excluded paths.
func (j *job) commit(ctx context.Context) error {
	unmerged, err := j.git(ctx, j.dir, "ls-files", "--unmerged")
	if err != nil {
		return err
	}
	if unmerged != "" {
		return &Rejection{Summary: "the worktree holds an unfinished merge"}
	}
	// The exclusions are unstaged afterwards, not kept from the add: Git
	// refuses an add that names an ignored path, even to exclude it.
	if _, err := j.git(ctx, j.dir, "add", "--all"); err != nil {
		return err
	}
	if _, err := j.git(ctx, j.dir, append([]string{"reset", "--quiet", "--"}, j.excluded("top")...)...); err != nil {
		return err
	}
	staged, err := j.git(ctx, j.dir, "diff", "--cached", "--name-only")
	if err != nil {
		return err
	}
	// A resolved merge can equal one of its sides, and is still to be recorded.
	_, noMerge := j.git(ctx, j.dir, "rev-parse", "--quiet", "--verify", "MERGE_HEAD")
	if staged != "" || noMerge == nil {
		message, err := render(j.Config.commitMessage, j.facts())
		if err != nil {
			return fmt.Errorf("publish.commit_message: %w", err)
		}
		if _, err := j.git(ctx, j.dir, "commit", "--quiet", "-m", message); err != nil {
			return &Rejection{Summary: "the work could not be committed", Output: err.Error()}
		}
	}
	if j.head, err = j.git(ctx, j.dir, "rev-parse", "HEAD"); err != nil {
		return err
	}
	if staged != "" {
		j.say("committed %s on %s", short(j.head), j.branch)
	}
	return nil
}

func (j *job) fetch(ctx context.Context) error {
	_, err := j.git(ctx, j.dir, "fetch", "--quiet", "--no-tags", j.Config.Remote, "+refs/heads/"+j.Config.Branch+":"+j.base)
	return err
}

// publishedMerge returns the merge of head an earlier publish pushed, or "".
func (j *job) publishedMerge(ctx context.Context) (string, error) {
	merges, err := j.git(ctx, j.dir, "rev-list", "--merges", "--parents", "--ancestry-path", j.head+".."+j.base)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(merges, "\n") {
		if commits := strings.Fields(line); len(commits) == 3 && commits[2] == j.head {
			return commits[0], nil
		}
	}
	return "", nil
}

// mergeCheckPush merges head in a temporary worktree, runs the checks on the
// result, and pushes it. The push is never forced, so it fails when the shared
// branch moved meanwhile.
func (j *job) mergeCheckPush(ctx context.Context) error {
	ahead, err := j.git(ctx, j.dir, "rev-list", "--count", j.base+".."+j.head)
	if err != nil {
		return err
	}
	if ahead == "0" {
		return fmt.Errorf("%w: %s has no work %s lacks", errNothing, j.branch, j.Config.Branch)
	}
	leaked, err := j.git(ctx, j.dir, append([]string{"diff", "--name-only", j.base + "..." + j.head, "--"}, j.excluded("top")...)...)
	if err != nil {
		return err
	}
	if leaked != "" {
		return &Rejection{Summary: fmt.Sprintf("commits on %s hold files that must not be published: %s", j.branch, strings.Join(strings.Split(leaked, "\n"), ", "))}
	}

	parent, err := os.MkdirTemp("", "sortie-publish-")
	if err != nil {
		return err
	}
	tree := parent + string(os.PathSeparator) + "tree"
	defer func() {
		done := context.WithoutCancel(ctx)
		j.git(done, j.dir, "worktree", "remove", "--force", tree) //nolint:errcheck,gosec // the directory goes next, and prune drops the record
		os.RemoveAll(parent)                                      //nolint:errcheck,gosec // a leftover temporary directory is harmless
		j.git(done, j.dir, "worktree", "prune")                   //nolint:errcheck,gosec // best effort
	}()
	if _, err := j.git(ctx, j.dir, "worktree", "add", "--quiet", "--detach", tree, j.base); err != nil {
		return err
	}
	message := fmt.Sprintf("Merge %s into %s", j.branch, j.Config.Branch)
	if _, err := j.git(ctx, tree, "merge", "--quiet", "--no-ff", "-m", message, j.head); err != nil {
		conflicts, _ := j.git(ctx, tree, "diff", "--name-only", "--diff-filter=U") //nolint:errcheck // only adds detail to the merge error
		if conflicts != "" {
			return &Rejection{Summary: fmt.Sprintf("%s conflicts with %s in %s", j.branch, j.Config.Branch, strings.Join(strings.Split(conflicts, "\n"), ", "))}
		}
		return err
	}
	if j.merge, err = j.git(ctx, tree, "rev-parse", "HEAD"); err != nil {
		return err
	}
	j.say("merged %s into %s as %s", j.branch, j.Config.Branch, short(j.merge))

	for _, command := range j.Config.Commands {
		if err := j.check(ctx, tree, command); err != nil {
			return err
		}
		j.say("passed: %s", command)
	}

	// The checks can take minutes, long enough for a person to take it back.
	states, err := j.Tracker.FetchIssueStatesByIDs(ctx, []string{j.issue.ID})
	if err != nil {
		return fmt.Errorf("read the issue's state before the push: %w", err)
	}
	if !strings.EqualFold(states[j.issue.ID], j.from) {
		return fmt.Errorf("%s left %q during the checks; nothing was pushed", j.issue.Identifier, j.from)
	}
	if _, err := j.git(ctx, tree, "push", "--quiet", j.Config.Remote, j.merge+":refs/heads/"+j.Config.Branch); err != nil {
		return err
	}
	j.say("pushed %s to %s/%s", short(j.merge), j.Config.Remote, j.Config.Branch)
	return nil
}

func (j *job) check(ctx context.Context, dir, command string) error {
	env := maps.Clone(j.Config.Env)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, workspace.HookEnv(j.issue.ID, j.issue.Identifier, dir, 0))
	_, err := workspace.RunHook(ctx, workspace.HookParams{
		Script:    command,
		Dir:       dir,
		Env:       env,
		TimeoutMS: j.Config.TimeoutMS,
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if hookErr, ok := errors.AsType[*workspace.HookError](err); ok && hookErr.Output != "" {
		return &Rejection{Summary: fmt.Sprintf("check %q failed: %s", command, hookErr.Err), Output: strings.TrimSpace(hookErr.Output)}
	}
	return &Rejection{Summary: fmt.Sprintf("check %q failed: %s", command, err)}
}

// tell comments on the issue, unless an earlier run already did, and moves it.
func (j *job) tell(ctx context.Context) error {
	comments, err := j.Tracker.FetchIssueComments(ctx, j.issue.ID)
	if err != nil {
		return fmt.Errorf("read comments: %w", err)
	}
	commented := false
	for _, comment := range comments {
		commented = commented || strings.Contains(comment.Body, short(j.merge))
	}
	if !commented {
		facts := j.facts()
		facts["branch"], facts["commit"], facts["merge"] = j.Config.Branch, short(j.head), short(j.merge)
		text, err := render(j.Config.comment, facts)
		if err != nil {
			return fmt.Errorf("publish.comment: %w", err)
		}
		if _, err := j.Tracker.CommentIssue(ctx, j.issue.ID, text); err != nil {
			return fmt.Errorf("comment: %w", err)
		}
		j.say("commented on %s", j.issue.Identifier)
	}
	if err := j.Tracker.TransitionIssue(ctx, j.issue.ID, j.Config.TargetState); err != nil {
		return fmt.Errorf("move to %q: %w", j.Config.TargetState, err)
	}
	j.say("moved %s to %q", j.issue.Identifier, j.Config.TargetState)
	return nil
}

// removeWorktree deletes the issue's worktree and its local branch once both
// hold nothing but published work. The branch goes too, so a hook can create
// it again when the issue comes back.
func (j *job) removeWorktree(ctx context.Context) error {
	own, err := j.git(ctx, j.dir, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return err
	}
	common, err := j.git(ctx, j.dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if own == common {
		return errors.New("it is a repository of its own, not a linked worktree")
	}
	left, err := j.uncommitted(ctx)
	if err != nil {
		return err
	}
	head, err := j.git(ctx, j.dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if left != "" || head != j.head {
		return errors.New("it changed after the commit that was published")
	}
	ignored, err := j.git(ctx, j.dir, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return err
	}
	discarded := slices.DeleteFunc(strings.Split(ignored, "\n"), func(entry string) bool {
		return entry == "" || slices.ContainsFunc(strings.Split(entry, "/"), func(name string) bool {
			return name == workspacekit.SortieDir || slices.Contains(j.Config.Exclude, name)
		})
	})
	if len(discarded) != 0 {
		j.say("discarding ignored files: %s", strings.Join(discarded, ", "))
	}
	if _, err := j.git(ctx, common, "worktree", "remove", "--force", j.dir); err != nil {
		return err
	}
	j.say("removed the worktree")
	if _, err := j.git(ctx, common, "branch", "--quiet", "-D", j.branch); err != nil {
		j.say("branch %s kept: %s", j.branch, err)
	}
	return nil
}

// uncommitted lists the changes in the worktree that a publish would commit.
func (j *job) uncommitted(ctx context.Context) (string, error) {
	return j.git(ctx, j.dir, append([]string{"status", "--porcelain", "--untracked-files=all", "--", "."}, j.excluded("top,exclude")...)...)
}

func (j *job) facts() map[string]any {
	return map[string]any{"identifier": j.issue.Identifier, "title": j.issue.Title, "url": j.issue.URL}
}

// excluded returns the pathspecs of the paths never published, each with the
// given pathspec magic: Sortie's own directory, whatever the block says, and
// the configured ones, each at any depth with everything below it.
func (j *job) excluded(magic string) []string {
	var specs []string
	for _, name := range append([]string{workspacekit.SortieDir}, j.Config.Exclude...) {
		spec := ":(" + magic + ",glob)**/" + strings.Trim(name, "/")
		specs = append(specs, spec, spec+"/**")
	}
	return specs
}

func short(commit string) string { return commit[:min(len(commit), 12)] }
