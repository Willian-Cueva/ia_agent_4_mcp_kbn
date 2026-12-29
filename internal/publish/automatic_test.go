package publish

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

var automaticStates = domain.TrackerStates{Active: []string{"To Do"}, Terminal: []string{"Done"}, Handoff: "Review"}

func automaticBlock(automatic map[string]any) map[string]any {
	block := map[string]any{"ci": "github", "repository": "acme/shop"}
	maps.Copy(block, automatic)
	return map[string]any{"branch": "staging", "commands": []any{"test -f new.txt"}, "automatic": block}
}

func newAutomatic(t *testing.T, command string) (*scene, AutomaticPublisher) {
	t.Helper()
	s := newScene(t)
	block := automaticBlock(nil)
	block["commands"] = []any{command}
	cfg, err := ParseConfig(block, automaticStates)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	s.publisher.Config = cfg
	s.tracker.issue.State = "To Do"
	return s, AutomaticPublisher{Publisher: s.publisher, NoChangeState: "Unchanged"}
}

func wantRejection(t *testing.T, err error, summary, output string) {
	t.Helper()
	rejection, ok := errors.AsType[*Rejection](err)
	if !ok || !strings.Contains(rejection.Summary, summary) || !strings.Contains(rejection.Output, output) {
		t.Fatalf("error = %#v, want a rejection with summary %q and output %q", err, summary, output)
	}
}

func TestAutomatic_PushThenFinish(t *testing.T) {
	s, p := newAutomatic(t, "test -f new.txt")
	merge, err := p.Push(t.Context(), s.tracker.issue, "")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if merge != s.staging() || merge == s.start {
		t.Errorf("Push = %q, staging = %q", merge, s.staging())
	}
	if len(s.tracker.comments) != 0 || s.tracker.issue.State != "To Do" {
		t.Errorf("Push told the tracker: %+v, %q", s.tracker.comments, s.tracker.issue.State)
	}
	if again, err := p.Push(t.Context(), s.tracker.issue, ""); err != nil || again != merge || s.staging() != merge {
		t.Errorf("second Push = %q, %v; staging = %q, want one merge %q", again, err, s.staging(), merge)
	}

	issue := s.tracker.issue
	if err := p.Finish(t.Context(), issue, merge); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if len(s.tracker.comments) != 1 || !strings.Contains(s.tracker.comments[0].Body, short(merge)) || s.tracker.issue.State != "Review" {
		t.Errorf("comments = %+v, state = %q", s.tracker.comments, s.tracker.issue.State)
	}
	if _, err := os.Stat(s.worktree); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree still there: %v", err)
	}
}

func TestAutomatic_FixIsPublishedAsNewMerge(t *testing.T) {
	s, p := newAutomatic(t, "true")
	first, err := p.Push(t.Context(), s.tracker.issue, "")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	s.write(s.worktree, "new.txt", "fixed\n")
	second, err := p.Push(t.Context(), s.tracker.issue, first)
	if err != nil || second == first || second != s.staging() {
		t.Errorf("Push of the fix = %q, %v; first = %q, staging = %q", second, err, first, s.staging())
	}
}

func TestAutomatic_ConflictResolvedInWorktree(t *testing.T) {
	s, p := newAutomatic(t, "true")
	s.write(s.repo, "app.txt", "one\nother\n")
	s.git(s.repo, "commit", "--quiet", "-am", "other")
	s.git(s.repo, "push", "--quiet", "origin", "staging")
	s.start = s.staging()

	_, err := p.Push(t.Context(), s.tracker.issue, "")
	wantRejection(t, err, "conflicts with staging in app.txt", "")
	s.wantUntouched(err, "conflicts")

	// An agent resolves in the index and leaves the commit to Sortie. Taking
	// one side whole leaves nothing staged against HEAD.
	if _, err := new(job).git(t.Context(), s.worktree, "merge", "origin/staging"); err == nil {
		t.Fatal("merge did not conflict")
	}
	s.git(s.worktree, "checkout", "--ours", "app.txt")
	s.git(s.worktree, "add", "app.txt")
	merge, err := p.Push(t.Context(), s.tracker.issue, "")
	if err != nil || merge != s.staging() {
		t.Fatalf("Push after the resolution = %q, %v", merge, err)
	}
	if got := s.git(s.remote, "show", "staging:app.txt"); got != "one\ntwo" {
		t.Errorf("app.txt = %q", got)
	}
}

func TestAutomatic_FailedCheckIsRejection(t *testing.T) {
	s, p := newAutomatic(t, "echo broken test; exit 3")
	_, err := p.Push(t.Context(), s.tracker.issue, "")
	wantRejection(t, err, "exit 3", "broken test")
	s.wantUntouched(err, "broken test")

	issue := s.tracker.issue
	if err := p.KeepOutput(t.Context(), issue, "broken test"); err != nil {
		t.Fatalf("KeepOutput: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(s.worktree, FailurePath())); err != nil || string(got) != "broken test\n" {
		t.Errorf("failure file = %q, %v", got, err)
	}
}

func TestAutomatic_NoWork(t *testing.T) {
	s, p := newAutomatic(t, "true")
	s.git(s.worktree, "checkout", "--quiet", "--", ".")
	if err := os.Remove(filepath.Join(s.worktree, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if merge, err := p.Push(t.Context(), s.tracker.issue, "earlier"); err != nil || merge != "earlier" {
		t.Errorf("Push = %q, %v, want the earlier merge", merge, err)
	}
	merge, err := p.Push(t.Context(), s.tracker.issue, "")
	if err != nil || merge != "" {
		t.Fatalf("Push = %q, %v, want no merge", merge, err)
	}
	s.tracker.onWrite = func() {}
	if err := p.Finish(t.Context(), s.tracker.issue, merge); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if len(s.tracker.comments) != 0 || s.tracker.issue.State != "Unchanged" {
		t.Errorf("comments = %+v, state = %q", s.tracker.comments, s.tracker.issue.State)
	}
}

func TestAutomatic_FinishRejectsWorkThatChangedAfterThePush(t *testing.T) {
	for _, committed := range []bool{false, true} {
		s, p := newAutomatic(t, "true")
		merge, err := p.Push(t.Context(), s.tracker.issue, "")
		if err != nil {
			t.Fatalf("Push: %v", err)
		}
		s.write(s.worktree, "late.txt", "late\n")
		if committed {
			s.git(s.worktree, "add", "late.txt")
			s.git(s.worktree, "commit", "--quiet", "-m", "late")
		}
		wantRejection(t, p.Finish(t.Context(), s.tracker.issue, merge), "changed after it was pushed", "")
		if len(s.tracker.comments) != 0 || s.tracker.issue.State != "To Do" {
			t.Errorf("committed %v: comments = %+v, state = %q", committed, s.tracker.comments, s.tracker.issue.State)
		}
	}
}

func TestAutomatic_FinishAcceptsABranchMovedToTheSharedOne(t *testing.T) {
	s, p := newAutomatic(t, "true")
	merge, err := p.Push(t.Context(), s.tracker.issue, "")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	s.git(s.worktree, "merge", "--quiet", "--ff-only", merge)
	if again, err := p.Push(t.Context(), s.tracker.issue, merge); err != nil || again != merge {
		t.Fatalf("Push = %q, %v, want %q", again, err, merge)
	}
	if err := p.Finish(t.Context(), s.tracker.issue, merge); err != nil || s.tracker.issue.State != "Review" {
		t.Errorf("Finish = %v, state = %q", err, s.tracker.issue.State)
	}
}

func TestAutomatic_FinishLeavesMovedIssueAlone(t *testing.T) {
	s, p := newAutomatic(t, "true")
	issue := s.tracker.issue
	merge, err := p.Push(t.Context(), issue, "")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	s.tracker.issue.State = "On hold"
	if err := p.Finish(t.Context(), issue, merge); err == nil || s.tracker.issue.State != "On hold" || len(s.tracker.comments) != 0 {
		t.Errorf("Finish = %v, state = %q, comments = %+v", err, s.tracker.issue.State, s.tracker.comments)
	}
}

func TestAutomatic_CheckCI(t *testing.T) {
	_, p := newAutomatic(t, "true")
	var result domain.CIResult
	var fetchErr error
	p.FetchCI = func(_ context.Context, _ Repository, commit string) (domain.CIResult, error) {
		if commit != "abc" {
			t.Errorf("CI read for %q", commit)
		}
		return result, fetchErr
	}
	result.Status = domain.CIStatusPending
	if passed, err := p.CheckCI(t.Context(), "abc"); passed || err != nil {
		t.Errorf("pending: %v, %v", passed, err)
	}
	result.Status = domain.CIStatusPassing
	if passed, err := p.CheckCI(t.Context(), "abc"); !passed || err != nil {
		t.Errorf("passing: %v, %v", passed, err)
	}
	result = domain.CIResult{Status: domain.CIStatusFailing, LogExcerpt: "2 tests failed", CheckRuns: []domain.CheckRun{
		{Name: "lint", Conclusion: domain.CheckConclusionSuccess},
		{Name: "test", Conclusion: domain.CheckConclusionFailure, DetailsURL: "https://ci.test/1"},
	}}
	_, err := p.CheckCI(t.Context(), "abc")
	wantRejection(t, err, "CI failed for abc on staging: test", "https://ci.test/1\n\n2 tests failed")

	fetchErr = errors.New("offline")
	if _, err := p.CheckCI(t.Context(), "abc"); !errors.Is(err, fetchErr) {
		t.Errorf("a failed read = %v", err)
	}
}

func TestAutomatic_StopComments(t *testing.T) {
	s, p := newAutomatic(t, "true")
	s.tracker.onWrite = func() {}
	id, err := p.Stop(t.Context(), s.tracker.issue, "", "CI failed")
	if err != nil || id != "c" || len(s.tracker.comments) != 1 || !strings.Contains(s.tracker.comments[0].Body, "CI failed") || s.tracker.issue.State != "To Do" {
		t.Errorf("Stop = %q, %v; comments = %+v; state = %q", id, err, s.tracker.comments, s.tracker.issue.State)
	}
}

func TestAutomatic_RefusesManualPublish(t *testing.T) {
	s, p := newAutomatic(t, "true")
	s.wantUntouched(p.Publish(t.Context(), "PROJ-1"), "publish.automatic")
}

func TestParseConfig_Automatic(t *testing.T) {
	tests := []struct {
		name    string
		change  func(block map[string]any)
		wantErr string
	}{
		{"valid", func(map[string]any) {}, ""},
		{"target is the handoff state", func(b map[string]any) { b["target_state"] = "review" }, ""},
		{"other target", func(b map[string]any) { b["target_state"] = "QA" }, "publish.target_state"},
		{"from_state", func(b map[string]any) { b["from_state"] = "Approval" }, "publish.from_state"},
		{"not a mapping", func(b map[string]any) { b["automatic"] = true }, "publish.automatic"},
		{"unknown key", func(b map[string]any) { b["automatic"].(map[string]any)["force"] = true }, "publish.automatic: force"},
		{"no ci", func(b map[string]any) { delete(b["automatic"].(map[string]any), "ci") }, "ci: required"},
		{"no repository", func(b map[string]any) { delete(b["automatic"].(map[string]any), "repository") }, "repository: required"},
		{"checks only with a CI repository", func(b map[string]any) { b["automatic"].(map[string]any)["checks_only"] = true }, "checks_only"},
		{"bad repository", func(b map[string]any) { b["automatic"].(map[string]any)["repository"] = "shop" }, "owner/name"},
		{"bad attempts", func(b map[string]any) { b["automatic"].(map[string]any)["max_attempts"] = 0 }, "max_attempts"},
		{"bad comment", func(b map[string]any) { b["automatic"].(map[string]any)["failure_comment"] = "{{ .nope }}" }, "failure_comment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			block := automaticBlock(nil)
			tt.change(block)
			cfg, err := ParseConfig(block, automaticStates)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !strings.EqualFold(cfg.TargetState, "Review") || cfg.Repositories[0].Owner != "acme" || cfg.Repositories[0].Repo != "shop" || cfg.Automatic.MaxAttempts != 3 || cfg.Automatic.TimeoutMS != 1800000 {
				t.Errorf("ParseConfig = %+v, %+v, %v", cfg, cfg.Automatic, err)
			}
		})
	}
}

func TestAutomatic_Unpublished(t *testing.T) {
	want := func(s *scene, p AutomaticPublisher, when string, want bool) {
		t.Helper()
		if got, err := p.Unpublished(t.Context(), s.tracker.issue); err != nil || got != want {
			t.Errorf("Unpublished %s = %v, %v, want %v", when, got, err, want)
		}
	}
	s, p := newAutomatic(t, "true")
	want(s, p, "with changes", true)
	s.git(s.worktree, "add", "app.txt", "new.txt")
	s.git(s.worktree, "commit", "--quiet", "-m", "work")
	want(s, p, "with a commit", true)
	if _, err := p.Push(t.Context(), s.tracker.issue, ""); err != nil {
		t.Fatal(err)
	}
	want(s, p, "after the push, with only excluded files", false)
}

func TestAutomatic_UnpublishedInSeveralRepositories(t *testing.T) {
	m := newManyScene(t, nil)
	want := func(when string, want bool) {
		t.Helper()
		if got, err := m.publisher.Unpublished(t.Context(), m.tracker.issue); err != nil || got != want {
			t.Errorf("Unpublished %s = %v, %v, want %v", when, got, err, want)
		}
	}
	want("without work", false)
	m.write(m.tree("web"), "new.txt", "web\n")
	want("with work in one", true)
}
