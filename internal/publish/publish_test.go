package publish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/domain"
)

var testStates = domain.TrackerStates{Active: []string{"To Do"}, Terminal: []string{"Done"}, Handoff: "Approval"}

// fakeTracker holds one issue. onWrite runs before each write, so a test can
// look at the remote at that moment.
type fakeTracker struct {
	issue         domain.Issue
	comments      []domain.Comment
	transitionErr error
	onWrite       func()
}

func (f *fakeTracker) FetchIssuesByStates(_ context.Context, states []string) ([]domain.Issue, error) {
	if len(states) == 1 && states[0] == f.issue.State {
		return []domain.Issue{f.issue}, nil
	}
	return []domain.Issue{}, nil
}

func (f *fakeTracker) FetchIssueStatesByIDs(context.Context, []string) (map[string]string, error) {
	return map[string]string{f.issue.ID: f.issue.State}, nil
}

func (f *fakeTracker) FetchIssueComments(context.Context, string) ([]domain.Comment, error) {
	return f.comments, nil
}

func (f *fakeTracker) CommentIssue(_ context.Context, _, text string) (string, error) {
	f.onWrite()
	f.comments = append(f.comments, domain.Comment{ID: "c", Body: text})
	return "c", nil
}

func (f *fakeTracker) TransitionIssue(_ context.Context, _, target string) error {
	f.onWrite()
	if f.transitionErr != nil {
		return f.transitionErr
	}
	f.issue.State = target
	return nil
}

// scene is a repository with a staging branch on a local remote, and the
// worktree of issue PROJ-1 holding uncommitted work.
type scene struct {
	t                      *testing.T
	remote, repo, worktree string
	tracker                *fakeTracker
	publisher              Publisher
	start                  string // staging on the remote before the publish
}

func newScene(t *testing.T, commands ...any) *scene {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+role+"_NAME", "test")
		t.Setenv("GIT_"+role+"_EMAIL", "test@example.test")
	}
	root := t.TempDir()
	s := &scene{t: t, remote: filepath.Join(root, "remote.git"), repo: filepath.Join(root, "repo"), worktree: filepath.Join(root, "work", "PROJ-1")}
	s.git(root, "init", "--quiet", "--bare", "-b", "staging", s.remote)
	s.git(root, "init", "--quiet", "-b", "staging", s.repo)
	s.write(s.repo, "app.txt", "one\n")
	s.git(s.repo, "add", ".")
	s.git(s.repo, "commit", "--quiet", "-m", "init")
	s.git(s.repo, "remote", "add", "origin", s.remote)
	s.git(s.repo, "push", "--quiet", "origin", "staging")
	s.git(s.repo, "worktree", "add", "--quiet", "-b", "task/PROJ-1", s.worktree)
	s.write(s.worktree, "app.txt", "one\ntwo\n")
	s.write(s.worktree, "new.txt", "new\n")
	s.write(s.worktree, ".sortie/status", "needs-human-review\n")
	s.write(s.worktree, ".atl/registry.md", "local\n")
	s.start = s.staging()

	if len(commands) == 0 {
		commands = []any{"test -f new.txt"}
	}
	cfg, err := ParseConfig(map[string]any{
		"branch": "staging", "target_state": "Revisión | BACKEND", "commands": commands,
		"comment": "Publicado en {{ .branch }}: {{ .merge }}",
	}, testStates)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	s.tracker = &fakeTracker{issue: domain.Issue{ID: "1", Identifier: "PROJ-1", Title: "Add two", State: "Approval"}, onWrite: func() {
		if s.staging() == s.start {
			t.Error("the tracker was written before the push")
		}
	}}
	s.publisher = Publisher{Config: cfg, Tracker: s.tracker, WorkspaceRoot: filepath.Dir(s.worktree)}
	return s
}

func (s *scene) git(dir string, args ...string) string {
	s.t.Helper()
	out, err := new(job).git(s.t.Context(), dir, args...)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *scene) write(dir, name, content string) {
	s.t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *scene) staging() string { return s.git(s.remote, "rev-parse", "staging") }

func (s *scene) files() string {
	return strings.ReplaceAll(s.git(s.remote, "ls-tree", "-r", "--name-only", "staging"), "\n", " ")
}

// wantUntouched checks that a refused publish changed nothing outside the
// worktree and kept the work.
func (s *scene) wantUntouched(err error, wantErr string) {
	s.t.Helper()
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		s.t.Errorf("error = %v, want it to contain %q", err, wantErr)
	}
	if got := s.staging(); got != s.start {
		s.t.Errorf("staging moved to %s", got)
	}
	if len(s.tracker.comments) != 0 {
		s.t.Errorf("comments = %+v, want none", s.tracker.comments)
	}
	if content, err := os.ReadFile(filepath.Join(s.worktree, "new.txt")); err != nil || string(content) != "new\n" {
		s.t.Errorf("work in the worktree = %q, %v, want it kept", content, err)
	}
	if trees := s.git(s.repo, "worktree", "list"); strings.Contains(trees, "sortie-publish") {
		s.t.Errorf("temporary worktree left behind:\n%s", trees)
	}
}

func TestPublish(t *testing.T) {
	s := newScene(t)
	s.write(s.repo, ".git/info/exclude", ".sortie/\n")
	s.git(s.worktree, "add", "--force", ".sortie/status")

	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	if got, want := s.files(), "app.txt new.txt"; got != want {
		t.Errorf("published files = %q, want %q", got, want)
	}
	if got, want := s.git(s.remote, "log", "--topo-order", "--format=%s", "staging"), "Merge task/PROJ-1 into staging\nfeat: Add two (PROJ-1)\ninit"; got != want {
		t.Errorf("history = %q, want %q", got, want)
	}
	if len(s.tracker.comments) != 1 || s.tracker.comments[0].Body != "Publicado en staging: "+short(s.staging()) {
		t.Errorf("comments = %+v", s.tracker.comments)
	}
	if s.tracker.issue.State != "Revisión | BACKEND" {
		t.Errorf("state = %q", s.tracker.issue.State)
	}
	if _, err := os.Stat(s.worktree); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree still there: %v", err)
	}
	if got := s.git(s.repo, "branch", "--list", "task/PROJ-1"); got != "" {
		t.Errorf("local branch still there: %q", got)
	}
}

func TestPublish_FailedCheck(t *testing.T) {
	s := newScene(t, "true", "echo broken test; exit 3")
	err := s.publisher.Publish(t.Context(), "PROJ-1")
	s.wantUntouched(err, "broken test")
	if s.tracker.issue.State != "Approval" {
		t.Errorf("state = %q", s.tracker.issue.State)
	}
}

// The checks install dependencies and build, which can fill a small /tmp.
func TestPublish_ChecksRunNextToTheWorkspaces(t *testing.T) {
	where := filepath.Join(t.TempDir(), "where")
	s := newScene(t, "pwd -P > '"+where+"'")
	root := s.publisher.WorkspaceRoot
	abandoned, current, foreign := filepath.Join(root, "sortie-publish~old"), filepath.Join(root, "sortie-publish~new"), filepath.Join(root, "sortie-publish~other")
	s.write(abandoned, "tree/app.txt", "left behind\n")
	s.write(current, "tree/app.txt", "in use\n")
	s.git(s.repo, "worktree", "add", "--quiet", "--detach", foreign)
	past := time.Now().Add(-25 * time.Hour)
	for _, dir := range []string{abandoned, foreign} {
		if err := os.Chtimes(dir, past, past); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	got, err := os.ReadFile(where)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), filepath.Join(resolved, "sortie-publish~")) {
		t.Errorf("checks ran in %q, want a directory of %s", got, resolved)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != filepath.Base(current) || entries[1].Name() != filepath.Base(foreign) {
		t.Errorf("left in the workspace root: %v, want the publish that may still run and the worktree that is not a publish", entries)
	}
}

func TestPublish_Conflict(t *testing.T) {
	s := newScene(t)
	s.write(s.repo, "app.txt", "one\nother\n")
	s.git(s.repo, "commit", "--quiet", "-am", "other")
	s.git(s.repo, "push", "--quiet", "origin", "staging")
	s.start = s.staging()
	s.wantUntouched(s.publisher.Publish(t.Context(), "PROJ-1"), "conflicts with staging in app.txt")
}

func TestPublish_IssueLeavesStateDuringChecks(t *testing.T) {
	s := newScene(t)
	s.publisher.Progress = func(line string) {
		if strings.HasPrefix(line, "passed") {
			s.tracker.issue.State = "To Do"
		}
	}
	s.wantUntouched(s.publisher.Publish(t.Context(), "PROJ-1"), "left \"Approval\"")
}

func TestPublish_RemoteMovesDuringChecks(t *testing.T) {
	s := newScene(t)
	s.publisher.Progress = func(line string) {
		if strings.HasPrefix(line, "passed") {
			s.git(s.repo, "commit", "--quiet", "--allow-empty", "-m", "someone else")
			s.git(s.repo, "push", "--quiet", "origin", "staging")
			s.start = s.staging()
		}
	}
	s.wantUntouched(s.publisher.Publish(t.Context(), "PROJ-1"), "git push")

	s.publisher.Progress = nil
	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("second Publish: %v", err)
	}
	if got := s.git(s.remote, "log", "--format=%s", "staging"); !strings.Contains(got, "someone else") || !strings.Contains(got, "Add two") {
		t.Errorf("history = %q, want both works", got)
	}
}

func TestPublish_FinishesAfterTrackerFailure(t *testing.T) {
	s := newScene(t)
	s.tracker.transitionErr = errors.New("tracker down")
	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err == nil || !strings.Contains(err.Error(), "publish again to finish") {
		t.Fatalf("Publish = %v, want it to say the push is done", err)
	}
	if _, err := os.Stat(s.worktree); err != nil {
		t.Fatalf("worktree removed before the issue moved: %v", err)
	}

	s.git(s.repo, "pull", "--quiet", "--ff-only", "origin", "staging")
	s.git(s.repo, "commit", "--quiet", "--allow-empty", "-m", "later work")
	s.git(s.repo, "push", "--quiet", "origin", "staging")
	pushed := s.staging()

	s.tracker.transitionErr = nil
	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("second Publish: %v", err)
	}
	if s.staging() != pushed || len(s.tracker.comments) != 1 || s.tracker.issue.State != "Revisión | BACKEND" {
		t.Errorf("after the second run: moved = %v, comments = %+v, state = %q", s.staging() != pushed, s.tracker.comments, s.tracker.issue.State)
	}
}

// TestPublish_NamesDiscardedIgnoredFiles covers files the repository ignores.
// They go with the worktree, as with any Git worktree removal, so the person
// is told which ones.
func TestPublish_NamesDiscardedIgnoredFiles(t *testing.T) {
	s := newScene(t)
	s.write(s.worktree, ".gitignore", "*.log\ndeps/\n.atl/\n")
	s.write(s.worktree, "debug.log", "x")
	s.write(s.worktree, ".sortie/.gitignore", "*\n")
	s.write(s.worktree, ".sortie/state.json", "{}")
	s.write(s.worktree, "deps/a/b.js", "x")
	var lines []string
	s.publisher.Progress = func(line string) { lines = append(lines, line) }

	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if want := "discarding ignored files: debug.log, deps/"; !slices.Contains(lines, want) {
		t.Errorf("progress = %q, want a line %q", lines, want)
	}
}

func TestPublish_NestedPrivatePathsStayOut(t *testing.T) {
	s := newScene(t)
	s.write(s.worktree, "sub/.sortie/x.txt", "x")
	s.write(s.worktree, "sub/deep/.atl/y.txt", "x")
	s.write(s.worktree, "sub/kept.txt", "x")

	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got, want := s.files(), "app.txt new.txt sub/kept.txt"; got != want {
		t.Errorf("published files = %q, want %q", got, want)
	}
}

func TestPublish_Refusals(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(s *scene)
		wantErr string
	}{
		{"other state", func(s *scene) { s.tracker.issue.State = "To Do" }, "is not in \"Approval\""},
		{"committed private file", func(s *scene) {
			s.git(s.worktree, "add", "--force", ".sortie/status")
			s.git(s.worktree, "commit", "--quiet", "-m", "agent commit")
		}, ".sortie/status"},
		{"committed nested private file", func(s *scene) {
			s.write(s.worktree, "sub/.atl/x.txt", "x")
			s.git(s.worktree, "add", "sub/.atl/x.txt")
			s.git(s.worktree, "commit", "--quiet", "-m", "agent commit")
		}, "sub/.atl/x.txt"},
		{"on the shared branch", func(s *scene) {
			s.git(s.repo, "checkout", "--quiet", "--detach")
			s.git(s.worktree, "stash", "--quiet")
			s.git(s.worktree, "checkout", "--quiet", "staging")
		}, "on staging itself"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newScene(t)
			tt.arrange(s)
			s.wantUntouched(s.publisher.Publish(t.Context(), "PROJ-1"), tt.wantErr)
		})
	}

	t.Run("no work", func(t *testing.T) {
		s := newScene(t)
		s.git(s.worktree, "checkout", "--quiet", "--", ".")
		if err := os.Remove(filepath.Join(s.worktree, "new.txt")); err != nil {
			t.Fatal(err)
		}
		if err := s.publisher.Publish(t.Context(), "PROJ-1"); err == nil || !strings.Contains(err.Error(), "nothing to publish") {
			t.Errorf("Publish = %v, want nothing to publish", err)
		}
	})

	t.Run("workspace inside another repository", func(t *testing.T) {
		s := newScene(t)
		s.publisher.WorkspaceRoot = filepath.Join(s.repo, "nested")
		s.write(s.repo, "nested/PROJ-1/file.txt", "x")
		s.wantUntouched(s.publisher.Publish(t.Context(), "PROJ-1"), "not the root of a Git worktree")
	})
}

func TestParseConfig(t *testing.T) {
	valid := func(key string, value any) map[string]any {
		m := map[string]any{"branch": "staging", "target_state": "Review", "commands": []any{"make test"}}
		if key != "" {
			m[key] = value
		}
		return m
	}
	tests := []struct {
		name    string
		raw     any
		wantErr string
	}{
		{"valid", valid("", nil), ""},
		{"missing", nil, "missing"},
		{"unknown key", valid("force", true), "publish.force"},
		{"no checks", valid("commands", []any{}), "publish.commands"},
		{"option as branch", valid("branch", "--mirror"), "publish.branch"},
		{"terminal target", valid("target_state", "done"), "terminal"},
		{"active target", valid("target_state", "To Do"), "active"},
		{"active source", valid("from_state", "To Do"), "active"},
		{"same state", valid("target_state", "Approval"), "must differ"},
		{"comment without merge", valid("comment", "done"), ".merge"},
		{"unknown variable", valid("commit_message", "{{ .nope }}"), "publish.commit_message"},
		{"timeout", valid("timeout_ms", 0), "publish.timeout_ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := ParseConfig(tt.raw, testStates)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || cfg.FromState != "Approval" || cfg.Remote != "origin" || strings.Join(cfg.Exclude, " ") != ".atl" {
				t.Errorf("ParseConfig = %+v, %v", cfg, err)
			}
		})
	}
}
