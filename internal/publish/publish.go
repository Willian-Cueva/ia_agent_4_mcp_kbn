// Package publish delivers an issue's finished work: it commits the worktree,
// merges it into a shared branch, checks the merged tree, pushes it, and only
// then tells the tracker. Every step before the push leaves the remote and the
// tracker untouched, and a run repeated after a later failure finishes the
// steps that are left.
//
// An issue's work can span several repositories, each with a worktree of its
// own in the workspace. All of them are merged and checked together before the
// first one is pushed.
package publish

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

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
	issue domain.Issue
	from  string // the state the issue must still be in when its work is pushed
	root  string // the issue's workspace
	trees []*tree
}

// tree is the part of a publish that belongs to one repository.
type tree struct {
	*job
	Repository
	dir    string // the issue's worktree of the repository
	branch string // empty in a read-only repository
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
	pending, err := j.collect(ctx, nil, nil)
	if err != nil {
		return err
	}
	for _, t := range j.trees {
		if t.merge != "" {
			t.say("already on %s as %s", t.Branch, short(t.merge))
		}
	}
	if len(pending) != 0 {
		if err := j.mergeAndCheck(ctx, pending); err != nil {
			return err
		}
		var pushed []string
		for _, t := range pending {
			if err := t.push(ctx); err != nil {
				if err = t.named(err); len(pushed) != 0 {
					err = fmt.Errorf("%w; already pushed: %s; publish again to continue", err, strings.Join(pushed, ", "))
				}
				return err
			}
			pushed = append(pushed, t.place(t.merge))
		}
	}
	if len(j.merges()) == 0 {
		return fmt.Errorf("nothing to publish: %s has no work that is not on the shared branch", j.issue.Identifier)
	}

	if err := j.tell(ctx); err != nil {
		branches, _, merges := j.places()
		return fmt.Errorf("%s is on %s as %s, but the tracker is not up to date; publish again to finish: %w",
			j.issue.Identifier, branches, merges, err)
	}
	j.removeWorktrees(ctx)
	return nil
}

func (p Publisher) newJob(issue domain.Issue, from string) *job {
	j := &job{Publisher: p, issue: issue, from: from}
	for _, r := range p.Config.Repositories {
		j.trees = append(j.trees, &tree{job: j, Repository: r, base: "refs/remotes/" + p.Config.Remote + "/" + r.Branch})
	}
	return j
}

// collect commits the work of every repository and returns, in publish order,
// the ones whose work is not on their shared branch yet. The others get the
// merge that brought their work there: the one in passed, which is taken as it
// is, the one Git finds, or the one in last when there is nothing newer.
func (j *job) collect(ctx context.Context, passed, last merges) ([]*tree, error) {
	if err := j.locate(ctx); err != nil {
		return nil, err
	}
	for _, t := range j.trees {
		if t.merge = passed[t.Path]; t.merge != "" || t.ReadOnly {
			continue
		}
		if err := t.commit(ctx); err != nil {
			return nil, t.named(err)
		}
	}
	var pending []*tree
	for _, t := range j.trees {
		waits, err := t.compare(ctx, last[t.Path])
		if err != nil {
			return nil, t.named(err)
		}
		if waits {
			pending = append(pending, t)
		}
	}
	return pending, nil
}

// compare reports whether t has work its shared branch lacks. Otherwise it
// sets the merge that holds t's work, if there ever was any.
func (t *tree) compare(ctx context.Context, last string) (bool, error) {
	if err := t.fetch(ctx); err != nil {
		return false, err
	}
	if t.merge != "" {
		return false, nil
	}
	if t.ReadOnly {
		changes, err := t.changes(ctx)
		if err == nil && changes != "" {
			err = &Rejection{Summary: "this repository is read-only, and its changes cannot be published; undo them", Output: changes}
		}
		return false, err
	}
	var err error
	if t.merge, err = t.publishedMerge(ctx); err != nil || t.merge != "" {
		return false, err
	}
	ahead, err := t.git(ctx, t.dir, "rev-list", "--count", t.base+".."+t.head)
	if err != nil {
		return false, err
	}
	if ahead == "0" {
		t.merge = last
		return false, nil
	}
	leaked, err := t.git(ctx, t.dir, append([]string{"diff", "--name-only", t.base + "..." + t.head, "--"}, t.excluded("top")...)...)
	if err != nil {
		return false, err
	}
	if leaked != "" {
		return false, &Rejection{Summary: fmt.Sprintf("commits on %s hold files that must not be published: %s", t.branch, strings.Join(strings.Split(leaked, "\n"), ", "))}
	}
	return true, nil
}

// named adds t's place in the workspace to err when there are several.
func (t *tree) named(err error) error {
	if t.Path == "" || err == nil {
		return err
	}
	if rejection, ok := errors.AsType[*Rejection](err); ok {
		return &Rejection{Summary: t.Path + ": " + rejection.Summary, Output: rejection.Output}
	}
	return fmt.Errorf("%s: %w", t.Path, err)
}

func (t *tree) say(format string, args ...any) {
	if t.Path != "" {
		format, args = "%s: "+format, append([]any{t.Path}, args...)
	}
	t.job.say(format, args...)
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

// locate finds the issue's worktrees and their branches.
func (j *job) locate(ctx context.Context) error {
	located, err := workspace.ComputePath(j.WorkspaceRoot, j.issue.Identifier)
	if err != nil {
		return err
	}
	j.root = located.Path
	if err := workspacekit.VerifyDir(j.root); err != nil {
		return err
	}
	for _, t := range j.trees {
		if err := t.locate(ctx); err != nil {
			return t.named(err)
		}
	}
	return nil
}

func (t *tree) locate(ctx context.Context) error {
	t.dir = filepath.Join(t.root, filepath.FromSlash(t.Path))
	if t.Path != "" {
		// The agent can replace a folder on the way with a link.
		resolved, err := filepath.EvalSymlinks(t.dir)
		if err != nil {
			return err
		}
		if rel, err := filepath.Rel(t.root, resolved); err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("%s leads outside the workspace", t.dir)
		}
	}
	// Git answers from an enclosing repository when the directory is not one.
	top, err := t.git(ctx, t.dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if !sameDir(top, t.dir) {
		return fmt.Errorf("%s is not the root of a Git worktree", t.dir)
	}
	if t.ReadOnly {
		t.head, err = t.git(ctx, t.dir, "rev-parse", "HEAD")
		return err
	}
	if t.branch, err = t.git(ctx, t.dir, "symbolic-ref", "--short", "HEAD"); err != nil {
		return fmt.Errorf("the worktree is not on a branch: %w", err)
	}
	if t.branch == t.Branch {
		return fmt.Errorf("the worktree is on %s itself, not on a branch of its own", t.branch)
	}
	return nil
}

// commit records everything the worktree holds, except the excluded paths.
func (t *tree) commit(ctx context.Context) error {
	unmerged, err := t.git(ctx, t.dir, "ls-files", "--unmerged")
	if err != nil {
		return err
	}
	if unmerged != "" {
		return &Rejection{Summary: "the worktree holds an unfinished merge"}
	}
	// The exclusions are unstaged afterwards, not kept from the add: Git
	// refuses an add that names an ignored path, even to exclude it.
	if _, err := t.git(ctx, t.dir, "add", "--all"); err != nil {
		return err
	}
	if _, err := t.git(ctx, t.dir, append([]string{"reset", "--quiet", "--"}, t.excluded("top")...)...); err != nil {
		return err
	}
	staged, err := t.git(ctx, t.dir, "diff", "--cached", "--name-only")
	if err != nil {
		return err
	}
	// A resolved merge can equal one of its sides, and is still to be recorded.
	_, noMerge := t.git(ctx, t.dir, "rev-parse", "--quiet", "--verify", "MERGE_HEAD")
	if staged != "" || noMerge == nil {
		message, err := render(t.Config.commitMessage, t.facts())
		if err != nil {
			return fmt.Errorf("publish.commit_message: %w", err)
		}
		if _, err := t.git(ctx, t.dir, "commit", "--quiet", "-m", message); err != nil {
			return &Rejection{Summary: "the work could not be committed", Output: err.Error()}
		}
	}
	if t.head, err = t.git(ctx, t.dir, "rev-parse", "HEAD"); err != nil {
		return err
	}
	if staged != "" {
		t.say("committed %s on %s", short(t.head), t.branch)
	}
	return nil
}

func (t *tree) fetch(ctx context.Context) error {
	_, err := t.git(ctx, t.dir, "fetch", "--quiet", "--no-tags", t.Config.Remote, "+refs/heads/"+t.Branch+":"+t.base)
	return err
}

// publishedMerge returns the merge of head an earlier publish pushed, or "".
func (t *tree) publishedMerge(ctx context.Context) (string, error) {
	merges, err := t.git(ctx, t.dir, "rev-list", "--merges", "--parents", "--ancestry-path", t.head+".."+t.base)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(merges, "\n") {
		if commits := strings.Fields(line); len(commits) == 3 && commits[2] == t.head {
			return commits[0], nil
		}
	}
	return "", nil
}

// checkDirPrefix starts the name of the directory a publish runs its checks
// in. No workspace key holds a "~", so it is never taken for a workspace.
const checkDirPrefix = "sortie-publish~"

// checkDirMaxAge is how old a directory must be to belong to a publish that was
// interrupted, rather than to one of another process.
const checkDirMaxAge = 24 * time.Hour

// makeCheckDir makes the directory for the checks beside the workspaces. The
// system's temporary directory is often a small one held in memory, which the
// dependencies and the build of a project can fill. It also removes what
// interrupted publishes left behind.
func (j *job) makeCheckDir() (string, error) {
	root := filepath.Dir(j.root)
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), checkDirPrefix) {
				continue
			}
			dir := filepath.Join(root, entry.Name())
			if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > checkDirMaxAge && isCheckDir(dir) {
				os.RemoveAll(dir) //nolint:errcheck,gosec // tried again by the next publish
			}
		}
	}
	return os.MkdirTemp(root, checkDirPrefix)
}

// isCheckDir reports whether dir holds nothing but what a publish puts there,
// so that a directory of someone else with such a name is left alone.
func isCheckDir(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() != "tree" || !e.IsDir() })
}

// mergeAndCheck merges the work of the pending repositories in temporary
// worktrees and runs their checks on the result. The worktrees lie to each
// other as the repositories do in the workspace, and the repositories without
// new work are there as their shared branch has them, so that a check that
// reads another repository sees what will be published. Nothing leaves this
// computer.
func (j *job) mergeAndCheck(ctx context.Context, pending []*tree) error {
	parent, err := j.makeCheckDir()
	if err != nil {
		return err
	}
	at := func(t *tree) string { return filepath.Join(parent, "tree", filepath.FromSlash(t.Path)) }
	defer func() {
		done := context.WithoutCancel(ctx)
		for _, t := range slices.Backward(j.outermost()) {
			t.git(done, t.dir, "worktree", "remove", "--force", at(t)) //nolint:errcheck,gosec // the directory goes next, and prune drops the record
		}
		os.RemoveAll(parent) //nolint:errcheck,gosec // a leftover temporary directory is harmless
		for _, t := range j.trees {
			t.git(done, t.dir, "worktree", "prune") //nolint:errcheck,gosec // best effort
		}
	}()
	for _, t := range j.outermost() {
		if _, err := t.git(ctx, t.dir, "worktree", "add", "--quiet", "--detach", at(t), t.base); err != nil {
			return t.named(err)
		}
	}
	for _, t := range pending {
		if err := t.mergeIn(ctx, at(t)); err != nil {
			return t.named(err)
		}
	}
	for _, t := range pending {
		for _, command := range t.Commands {
			if err := t.check(ctx, at(t), command); err != nil {
				return t.named(err)
			}
			t.say("passed: %s", command)
		}
	}
	if len(pending) < 2 {
		return nil
	}
	for _, t := range pending {
		if _, err := t.git(ctx, t.dir, "update-ref", t.checkedRef(), t.merge); err != nil {
			return t.named(err)
		}
	}
	return nil
}

// checkedRef keeps a merge that passed its checks and waits for the CI of the
// repositories before it.
func (t *tree) checkedRef() string { return "refs/sortie/checked/" + t.branch }

// checkedMerge sets t's merge to the one an earlier call checked, and reports
// whether it still joins the same work with the same shared branch.
func (t *tree) checkedMerge(ctx context.Context) bool {
	line, err := t.git(ctx, t.dir, "rev-list", "--parents", "--max-count=1", t.checkedRef(), "--")
	if err != nil {
		return false
	}
	base, err := t.git(ctx, t.dir, "rev-parse", t.base)
	commits := strings.Fields(line)
	if err != nil || len(commits) != 3 || commits[1] != base || commits[2] != t.head {
		return false
	}
	t.merge = commits[0]
	return true
}

// mergeIn merges head in dir, a checkout of the shared branch.
func (t *tree) mergeIn(ctx context.Context, dir string) error {
	message := fmt.Sprintf("Merge %s into %s", t.branch, t.Branch)
	if _, err := t.git(ctx, dir, "merge", "--quiet", "--no-ff", "-m", message, t.head); err != nil {
		conflicts, _ := t.git(ctx, dir, "diff", "--name-only", "--diff-filter=U") //nolint:errcheck // only adds detail to the merge error
		if conflicts != "" {
			return &Rejection{Summary: fmt.Sprintf("%s conflicts with %s in %s", t.branch, t.Branch, strings.Join(strings.Split(conflicts, "\n"), ", "))}
		}
		return err
	}
	var err error
	if t.merge, err = t.git(ctx, dir, "rev-parse", "HEAD"); err != nil {
		return err
	}
	t.say("merged %s into %s as %s", t.branch, t.Branch, short(t.merge))
	return nil
}

// push sends the checked merge. It is never forced, so it fails when the
// shared branch moved meanwhile.
func (t *tree) push(ctx context.Context) error {
	// The checks can take minutes, long enough for a person to take it back.
	states, err := t.Tracker.FetchIssueStatesByIDs(ctx, []string{t.issue.ID})
	if err != nil {
		return fmt.Errorf("read the issue's state before the push: %w", err)
	}
	if !strings.EqualFold(states[t.issue.ID], t.from) {
		return fmt.Errorf("%s left %q during the checks, so its work was not pushed", t.issue.Identifier, t.from)
	}
	if _, err := t.git(ctx, t.dir, "push", "--quiet", t.Config.Remote, t.merge+":refs/heads/"+t.Branch); err != nil {
		return err
	}
	t.say("pushed %s to %s/%s", short(t.merge), t.Config.Remote, t.Branch)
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

// merges returns the merge of every repository that has one.
func (j *job) merges() merges {
	found := merges{}
	for _, t := range j.trees {
		if t.merge != "" {
			found[t.Path] = t.merge
		}
	}
	return found
}

// places returns the shared branches that got work, the commits published and
// their merges, as texts for a person.
func (j *job) places() (branches, commits, merges string) {
	var allBranches, allCommits, allMerges []string
	for _, t := range j.trees {
		if t.merge == "" {
			continue
		}
		if !slices.Contains(allBranches, t.Branch) {
			allBranches = append(allBranches, t.Branch)
		}
		allCommits = append(allCommits, t.place(t.head))
		allMerges = append(allMerges, t.place(t.merge))
	}
	return strings.Join(allBranches, ", "), strings.Join(allCommits, ", "), strings.Join(allMerges, ", ")
}

func (r Repository) place(commit string) string {
	return strings.TrimSpace(r.Path + " " + short(commit))
}

// tell comments on the issue, unless an earlier run already did, and moves it.
// The comment is the agent's delivery note, or the configured text without one.
func (j *job) tell(ctx context.Context) error {
	comments, err := j.Tracker.FetchIssueComments(ctx, j.issue.ID)
	if err != nil {
		return fmt.Errorf("read comments: %w", err)
	}
	commented := slices.ContainsFunc(comments, func(comment domain.Comment) bool {
		return !slices.ContainsFunc(j.trees, func(t *tree) bool { return !strings.Contains(comment.Body, short(t.merge)) })
	})
	note := j.note()
	if j.Config.DeliveryNote && !commented {
		commented = j.noted(note, comments)
	}
	if !commented {
		text := note
		if text == "" {
			facts := j.facts()
			facts["branch"], facts["commit"], facts["merge"] = j.places()
			if text, err = render(j.Config.comment, facts); err != nil {
				return fmt.Errorf("publish.comment: %w", err)
			}
		}
		if _, err := j.Tracker.CommentIssue(ctx, j.issue.ID, text); err != nil {
			return fmt.Errorf("comment: %w", err)
		}
		j.say("commented on %s", j.issue.Identifier)
	}
	if note != "" {
		if err := j.keepNoted(); err != nil {
			j.say("delivery note kept: %s", err)
		}
	}
	if err := j.Tracker.TransitionIssue(ctx, j.issue.ID, j.Config.TargetState); err != nil {
		return fmt.Errorf("move to %q: %w", j.Config.TargetState, err)
	}
	j.say("moved %s to %q", j.issue.Identifier, j.Config.TargetState)
	return nil
}

// removeWorktrees deletes the issue's worktrees, and the workspace that held
// several of them once none is left.
func (j *job) removeWorktrees(ctx context.Context) {
	var kept []*tree
	for _, t := range slices.Backward(j.outermost()) {
		var err error
		// Git deletes what lies in a worktree together with it.
		if at := slices.IndexFunc(kept, t.contains); at >= 0 {
			err = fmt.Errorf("it contains %s, which is kept", kept[at].Path)
		} else {
			err = t.removeWorktree(ctx)
		}
		if err != nil {
			t.say("worktree kept: %s", err)
			kept = append(kept, t)
		}
	}
	if len(kept) != 0 || j.trees[0].Path == "" {
		return
	}
	if err := os.RemoveAll(j.root); err != nil {
		j.say("workspace kept: %s", err)
	}
}

// removeWorktree deletes the issue's worktree and its local branch once both
// hold nothing but published work. The branch goes too, so a hook can create
// it again when the issue comes back.
func (t *tree) removeWorktree(ctx context.Context) error {
	own, err := t.git(ctx, t.dir, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return err
	}
	common, err := t.git(ctx, t.dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if own == common {
		return errors.New("it is a repository of its own, not a linked worktree")
	}
	left, err := t.uncommitted(ctx)
	if err != nil {
		return err
	}
	head, err := t.git(ctx, t.dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if left != "" || head != t.head {
		return errors.New("it changed after the commit that was published")
	}
	ignored, err := t.git(ctx, t.dir, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return err
	}
	discarded := slices.DeleteFunc(strings.Split(ignored, "\n"), func(entry string) bool {
		return entry == "" || slices.ContainsFunc(strings.Split(entry, "/"), func(name string) bool {
			return name == workspacekit.SortieDir || slices.Contains(t.Config.Exclude, name)
		})
	})
	if len(discarded) != 0 {
		t.say("discarding ignored files: %s", strings.Join(discarded, ", "))
	}
	if _, err := t.git(ctx, common, "worktree", "remove", "--force", t.dir); err != nil {
		return err
	}
	t.say("removed the worktree")
	if t.ReadOnly {
		return nil
	}
	t.git(ctx, common, "update-ref", "-d", t.checkedRef()) //nolint:errcheck,gosec // most often there is none
	if _, err := t.git(ctx, common, "branch", "--quiet", "-D", t.branch); err != nil {
		t.say("branch %s kept: %s", t.branch, err)
	}
	return nil
}

// uncommitted lists the changes in the worktree that a publish would commit.
func (t *tree) uncommitted(ctx context.Context) (string, error) {
	return t.git(ctx, t.dir, append([]string{"status", "--porcelain", "--untracked-files=all", "--", "."}, t.excluded("top,exclude")...)...)
}

// changes lists what the worktree holds that the shared branch lacks. Commits
// are compared with the branch and not only with the published one, because
// the agent may have brought the branch into its own.
func (t *tree) changes(ctx context.Context) (string, error) {
	left, err := t.uncommitted(ctx)
	if err != nil {
		return "", err
	}
	args := []string{"rev-list", "HEAD", "^" + t.base}
	if t.merge != "" {
		args = append(args, "^"+t.head)
	}
	commits, err := t.git(ctx, t.dir, args...)
	return strings.TrimSpace(left + "\n" + commits), err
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

// excluded adds the repositories inside t, which are published on their own.
func (t *tree) excluded(magic string) []string {
	specs := t.job.excluded(magic)
	for _, other := range t.trees {
		if t.contains(other) {
			specs = append(specs, ":("+magic+",literal)"+strings.TrimPrefix(other.Path, t.Path+"/"))
		}
	}
	return specs
}

// contains reports whether other lies inside t in the workspace.
func (t *tree) contains(other *tree) bool {
	return t.Path != "" && strings.HasPrefix(other.Path, t.Path+"/")
}

// outermost returns the trees with each one after those that contain it, which
// is the order to make them in.
func (j *job) outermost() []*tree {
	return slices.SortedFunc(slices.Values(j.trees), func(a, b *tree) int { return strings.Compare(a.Path, b.Path) })
}

func short(commit string) string { return commit[:min(len(commit), 12)] }
