package publish

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

// manyScene is a workspace that holds one worktree per repository: api and web
// can be changed, docs is read-only. Nothing is changed yet.
type manyScene struct {
	*scene
	workspace string
	publisher AutomaticPublisher
	ci        map[string]domain.CIStatus // by CI repository
	places    map[string]string          // in the workspace, by name
}

func newManyScene(t *testing.T, change func(block map[string]any)) *manyScene {
	t.Helper()
	return newPlacedScene(t, map[string]string{"api": "group/api", "web": "group/web", "docs": "group/docs"}, change)
}

// newPlacedScene is newManyScene with the repositories in other places.
func newPlacedScene(t *testing.T, places map[string]string, change func(block map[string]any)) *manyScene {
	t.Helper()
	single := newScene(t)
	root := t.TempDir()
	m := &manyScene{scene: single, workspace: filepath.Join(root, "work", "PROJ-1"), ci: map[string]domain.CIStatus{}, places: places}
	for _, name := range []string{"api", "web", "docs"} {
		m.git(root, "init", "--quiet", "--bare", "-b", "staging", m.remoteOf(name))
		m.git(root, "init", "--quiet", "-b", "staging", m.source(name))
		m.write(m.source(name), "base.txt", name+"\n")
		m.git(m.source(name), "add", ".")
		m.git(m.source(name), "commit", "--quiet", "-m", "init")
		m.git(m.source(name), "remote", "add", "origin", m.remoteOf(name))
		m.git(m.source(name), "push", "--quiet", "origin", "staging")
		if name == "docs" {
			m.git(m.source(name), "worktree", "add", "--quiet", "--detach", m.tree(name))
		} else {
			m.git(m.source(name), "worktree", "add", "--quiet", "-b", "task/PROJ-1", m.tree(name))
		}
	}
	m.write(m.workspace, "AGENTS.md", "general\n")
	block := map[string]any{
		"automatic": map[string]any{"ci": "github"},
		"repositories": []any{
			map[string]any{"path": places["api"], "branch": "staging", "commands": []any{"test -f ../web/base.txt"}, "repository": "acme/api"},
			map[string]any{"path": places["web"], "branch": "staging", "commands": []any{"test -f ../docs/base.txt"}, "repository": "acme/web"},
			map[string]any{"path": places["docs"], "branch": "staging", "read_only": true},
		},
	}
	if change != nil {
		change(block)
	}
	states := automaticStates
	if block["automatic"] == nil {
		states = testStates
	}
	cfg, err := ParseConfig(block, states)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	m.tracker.onWrite = func() {}
	if block["automatic"] != nil {
		m.tracker.issue.State = "To Do"
	}
	m.publisher = AutomaticPublisher{
		Publisher: Publisher{Config: cfg, Tracker: m.tracker, WorkspaceRoot: filepath.Dir(m.workspace)},
		FetchCI: func(_ context.Context, r Repository, _ string) (domain.CIResult, error) {
			return domain.CIResult{Status: m.ci[r.Repo], CheckRuns: []domain.CheckRun{{Name: "test", Conclusion: domain.CheckConclusionFailure}}}, nil
		},
	}
	return m
}

func (m *manyScene) remoteOf(name string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(m.workspace)), name+".git")
}

func (m *manyScene) source(name string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(m.workspace)), name)
}

func (m *manyScene) tree(name string) string { return filepath.Join(m.workspace, m.places[name]) }

// published says which repositories hold more than their first commit.
func (m *manyScene) published() string {
	var names []string
	for _, name := range []string{"api", "web", "docs"} {
		if m.git(m.remoteOf(name), "rev-list", "--count", "staging") != "1" {
			names = append(names, name)
		}
	}
	return strings.Join(names, " ")
}

func (m *manyScene) wantPublished(when, want string) {
	m.t.Helper()
	if got := m.published(); got != want {
		m.t.Fatalf("%s: published %q, want %q", when, got, want)
	}
}

func (m *manyScene) push(last string) string {
	m.t.Helper()
	merge, err := m.publisher.Push(m.t.Context(), m.tracker.issue, last)
	if err != nil {
		m.t.Fatalf("Push: %v", err)
	}
	return merge
}

func (m *manyScene) next(merge string) string {
	m.t.Helper()
	merge, err := m.publisher.Next(m.t.Context(), m.tracker.issue, merge)
	if err != nil {
		m.t.Fatalf("Next: %v", err)
	}
	return merge
}

func TestRepositories_PushedInOrderEachAfterTheCIOfTheOneBefore(t *testing.T) {
	m := newManyScene(t, nil)
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")

	first := m.push("")
	m.wantPublished("after Push", "api")
	m.ci["api"] = domain.CIStatusPending
	if passed, err := m.publisher.CheckCI(t.Context(), first); passed || err != nil {
		t.Errorf("CheckCI while api waits = %v, %v", passed, err)
	}
	m.ci["api"] = domain.CIStatusPassing
	if passed, err := m.publisher.CheckCI(t.Context(), first); !passed || err != nil {
		t.Errorf("CheckCI = %v, %v, want passed", passed, err)
	}

	both := m.next(first)
	m.wantPublished("after Next", "api web")
	if both == first {
		t.Fatal("Next did not report the second merge")
	}
	m.ci["web"] = domain.CIStatusFailing
	_, err := m.publisher.CheckCI(t.Context(), both)
	wantRejection(t, err, "group/web: CI failed for", "")
	m.ci["web"] = domain.CIStatusPassing
	if passed, err := m.publisher.CheckCI(t.Context(), both); !passed || err != nil {
		t.Errorf("CheckCI of both = %v, %v, want passed", passed, err)
	}
	if again := m.next(both); again != both {
		t.Errorf("Next with nothing left = %q, want %q", again, both)
	}

	if err := m.publisher.Finish(t.Context(), m.tracker.issue, both); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if m.tracker.issue.State != "Review" || len(m.tracker.comments) != 1 {
		t.Fatalf("state = %q, comments = %+v", m.tracker.issue.State, m.tracker.comments)
	}
	for _, name := range []string{"api", "web"} {
		if merge := short(m.git(m.remoteOf(name), "rev-parse", "staging")); !strings.Contains(m.tracker.comments[0].Body, "group/"+name+" "+merge) {
			t.Errorf("comment %q does not name %s %s", m.tracker.comments[0].Body, name, merge)
		}
	}
	if _, err := os.Stat(m.workspace); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace still there: %v", err)
	}
	for _, name := range []string{"api", "web", "docs"} {
		if trees := m.git(m.source(name), "worktree", "list"); strings.Contains(trees, "\n") {
			t.Errorf("%s keeps worktrees:\n%s", name, trees)
		}
		if branch := m.git(m.source(name), "branch", "--list", "task/*"); branch != "" {
			t.Errorf("%s keeps branch %q", name, branch)
		}
	}
}

func TestRepositories_NothingIsPushedWhenAnyCheckOrMergeFails(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		arrange    func(m *manyScene)
	}{
		{"check", `group/web: check "test -f ../docs/base.txt && false" failed`, func(*manyScene) {}},
		{"conflict", "group/web: task/PROJ-1 conflicts with staging in new.txt", func(m *manyScene) {
			m.write(m.source("web"), "new.txt", "other\n")
			m.git(m.source("web"), "add", ".")
			m.git(m.source("web"), "commit", "--quiet", "-m", "other")
			m.git(m.source("web"), "push", "--quiet", "origin", "staging")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newManyScene(t, func(block map[string]any) {
				if tt.name == "check" {
					block["repositories"].([]any)[1].(map[string]any)["commands"] = []any{"test -f ../docs/base.txt && false"}
				}
			})
			m.write(m.tree("api"), "new.txt", "api\n")
			m.write(m.tree("web"), "new.txt", "web\n")
			tt.arrange(m)
			_, err := m.publisher.Push(t.Context(), m.tracker.issue, "")
			wantRejection(t, err, tt.want, "")
			if strings.Contains(m.published(), "api") {
				t.Error("api was pushed")
			}
			for _, name := range []string{"api", "web", "docs"} {
				if trees := m.git(m.source(name), "worktree", "list"); strings.Contains(trees, "sortie-publish") {
					t.Errorf("%s keeps the temporary worktree:\n%s", name, trees)
				}
			}
		})
	}
}

// TestRepositories_ChecksSeeTheOtherRepositoryAsItWillBePublished covers a
// check that reads a sibling: it must see the sibling's new work.
func TestRepositories_ChecksSeeTheOtherRepositoryAsItWillBePublished(t *testing.T) {
	m := newManyScene(t, func(block map[string]any) {
		block["repositories"].([]any)[0].(map[string]any)["commands"] = []any{`test "$(cat ../web/new.txt)" = web`}
	})
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	m.push("")
	m.wantPublished("after Push", "api")
}

func TestRepositories_OnlyChangedOnesArePublished(t *testing.T) {
	m := newManyScene(t, nil)
	m.write(m.tree("web"), "new.txt", "web\n")
	merge := m.push("")
	m.wantPublished("after Push", "web")
	if again := m.next(merge); again != merge {
		t.Errorf("Next = %q, want %q", again, merge)
	}
	if err := m.publisher.Finish(t.Context(), m.tracker.issue, merge); err != nil || m.tracker.issue.State != "Review" {
		t.Errorf("Finish = %v, state = %q", err, m.tracker.issue.State)
	}
}

func TestRepositories_NoWork(t *testing.T) {
	m := newManyScene(t, nil)
	m.publisher.NoChangeState = "Unchanged"
	if merge := m.push(""); merge != "" {
		t.Fatalf("Push = %q, want no merge", merge)
	}
	if err := m.publisher.Finish(t.Context(), m.tracker.issue, ""); err != nil || m.tracker.issue.State != "Unchanged" || len(m.tracker.comments) != 0 {
		t.Errorf("Finish = %v, state = %q, comments = %+v", err, m.tracker.issue.State, m.tracker.comments)
	}
}

// TestRepositories_ContinuesAfterAnInterruption covers a stop between a push
// and the write of its record: the push is found, not repeated, and its CI is
// waited for before the next one.
func TestRepositories_ContinuesAfterAnInterruption(t *testing.T) {
	m := newManyScene(t, nil)
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")

	first := m.push("")
	if again := m.push(""); again != first {
		t.Errorf("Push after the interruption = %q, want %q", again, first)
	}
	m.wantPublished("after the repeated Push", "api")

	both := m.next(first)
	api, web := m.git(m.remoteOf("api"), "rev-parse", "staging"), m.git(m.remoteOf("web"), "rev-parse", "staging")
	if again := m.next(first); again != both {
		t.Errorf("Next after the interruption = %q, want %q", again, both)
	}
	if m.git(m.remoteOf("api"), "rev-parse", "staging") != api || m.git(m.remoteOf("web"), "rev-parse", "staging") != web {
		t.Error("a push was repeated")
	}
}

func TestRepositories_AFixAfterAFailedCIIsPushedAlone(t *testing.T) {
	m := newManyScene(t, nil)
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	both := m.next(m.push(""))
	api := m.git(m.remoteOf("api"), "rev-parse", "staging")

	m.write(m.tree("web"), "new.txt", "fixed\n")
	fixed := m.next(m.push(both))
	if fixed == both || m.git(m.remoteOf("web"), "show", "staging:new.txt") != "fixed" {
		t.Errorf("the fix was not published: %q", fixed)
	}
	if m.git(m.remoteOf("api"), "rev-parse", "staging") != api {
		t.Error("api was pushed again")
	}
}

func TestRepositories_ReadOnlyChangesAreRejected(t *testing.T) {
	for _, committed := range []bool{false, true} {
		m := newManyScene(t, nil)
		m.write(m.tree("api"), "new.txt", "api\n")
		m.write(m.tree("docs"), "new.txt", "docs\n")
		if committed {
			m.git(m.tree("docs"), "add", ".")
			m.git(m.tree("docs"), "commit", "--quiet", "-m", "agent")
		}
		_, err := m.publisher.Push(t.Context(), m.tracker.issue, "")
		wantRejection(t, err, "group/docs: this repository is read-only", "")
		m.wantPublished("after the rejection", "")
	}
}

func TestRepositories_FinishRejectsWorkNobodyPublished(t *testing.T) {
	m := newManyScene(t, nil)
	m.write(m.tree("api"), "new.txt", "api\n")
	merge := m.push("")
	m.write(m.tree("web"), "late.txt", "late\n")
	wantRejection(t, m.publisher.Finish(t.Context(), m.tracker.issue, merge), "group/web: the worktree changed", "late.txt")
	if m.tracker.issue.State != "To Do" {
		t.Errorf("state = %q", m.tracker.issue.State)
	}
}

func TestRepositories_LinkOutOfTheWorkspaceIsRefused(t *testing.T) {
	m := newManyScene(t, nil)
	outside := t.TempDir()
	if err := os.Rename(filepath.Join(m.workspace, "group"), filepath.Join(outside, "group")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "group"), filepath.Join(m.workspace, "group")); err != nil {
		t.Skip(err)
	}
	if _, err := m.publisher.Push(t.Context(), m.tracker.issue, ""); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("Push = %v, want a refusal", err)
	}
}

func TestRepositories_KeepOutputAndStop(t *testing.T) {
	m := newManyScene(t, nil)
	if err := m.publisher.KeepOutput(t.Context(), m.tracker.issue, "broken"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(m.workspace, FailurePath())); err != nil || string(got) != "broken\n" {
		t.Errorf("failure file = %q, %v", got, err)
	}
	m.write(m.tree("api"), "new.txt", "api\n")
	merge := m.push("")
	if _, err := m.publisher.Stop(t.Context(), m.tracker.issue, merge, "CI failed"); err != nil {
		t.Fatal(err)
	}
	if body := m.tracker.comments[0].Body; !strings.Contains(body, "Already pushed: group/api "+short(m.git(m.remoteOf("api"), "rev-parse", "staging"))) {
		t.Errorf("comment = %q, want it to name what is already pushed", body)
	}
}

func TestRepositories_ManualPublish(t *testing.T) {
	m := newManyScene(t, func(block map[string]any) {
		delete(block, "automatic")
		block["target_state"] = "Review"
		for _, r := range block["repositories"].([]any) {
			delete(r.(map[string]any), "repository")
		}
	})
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	if err := m.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	m.wantPublished("after Publish", "api web")
	if m.tracker.issue.State != "Review" || len(m.tracker.comments) != 1 {
		t.Errorf("state = %q, comments = %+v", m.tracker.issue.State, m.tracker.comments)
	}
	if _, err := os.Stat(m.workspace); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace still there: %v", err)
	}
}

func TestRepositories_ManualPublishContinuesAfterAFailedPush(t *testing.T) {
	m := newManyScene(t, func(block map[string]any) {
		delete(block, "automatic")
		block["target_state"] = "Review"
		for _, r := range block["repositories"].([]any) {
			delete(r.(map[string]any), "repository")
		}
	})
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	hook := filepath.Join(m.remoteOf("web"), "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // a hook must be executable
		t.Fatal(err)
	}
	err := m.publisher.Publish(t.Context(), "PROJ-1")
	if err == nil || !strings.Contains(err.Error(), "already pushed: group/api ") {
		t.Errorf("error = %v, want it to name what is already pushed", err)
	}
	m.wantPublished("after the failed push", "api")
	api := m.git(m.remoteOf("api"), "rev-parse", "staging")
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	if err := m.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("Publish again: %v", err)
	}
	m.wantPublished("after the second run", "api web")
	if m.git(m.remoteOf("api"), "rev-parse", "staging") != api {
		t.Error("api was pushed again")
	}
}

func TestParseConfig_Repositories(t *testing.T) {
	entry := func(path string, change map[string]any) map[string]any {
		m := map[string]any{"path": path, "branch": "staging", "commands": []any{"true"}, "repository": "acme/" + filepath.Base(path)}
		for key, value := range change {
			if value == nil {
				delete(m, key)
			} else {
				m[key] = value
			}
		}
		return m
	}
	for _, tt := range []struct {
		name, wantErr string
		repositories  any
		top           map[string]any
	}{
		{"valid", "", []any{entry("api", nil), entry("web", nil)}, nil},
		{"not a list", "publish.repositories", "api", nil},
		{"empty", "publish.repositories", []any{}, nil},
		{"no path", "path", []any{entry("api", map[string]any{"path": nil})}, nil},
		{"outside", "path", []any{entry("../api", nil)}, nil},
		{"the workspace itself", "path", []any{entry(".", nil)}, nil},
		{"Sortie's directory", "path", []any{entry(".sortie/api", nil)}, nil},
		{"twice", "twice", []any{entry("api", nil), entry("./api", nil)}, nil},
		{"no branch", "branch", []any{entry("api", map[string]any{"branch": nil})}, nil},
		{"no checks", "commands", []any{entry("api", map[string]any{"commands": nil})}, nil},
		{"no CI repository", "repository", []any{entry("api", map[string]any{"repository": nil})}, nil},
		{"checks only with a CI repository", "checks_only", []any{entry("api", map[string]any{"checks_only": true})}, nil},
		{"checks only is no text", "checks_only", []any{entry("api", map[string]any{"checks_only": "yes"})}, nil},
		{"read-only with checks only", "read_only", []any{entry("api", nil), entry("web", map[string]any{"read_only": true, "checks_only": true, "commands": nil, "repository": nil})}, nil},
		{"checks only beside", "publish.automatic: checks_only", []any{entry("api", nil)}, map[string]any{"automatic": map[string]any{"ci": "github", "checks_only": true}}},
		{"no provider for a CI", "ci: required", []any{entry("api", map[string]any{"checks_only": true, "repository": nil}), entry("web", nil)}, map[string]any{"automatic": map[string]any{}}},
		{"unknown key", "force", []any{entry("api", map[string]any{"force": true})}, nil},
		{"only read-only", "at least one", []any{entry("api", map[string]any{"read_only": true, "commands": nil, "repository": nil})}, nil},
		{"read-only with checks", "read_only", []any{entry("api", nil), entry("web", map[string]any{"read_only": true})}, nil},
		{"branch beside", "publish.branch", []any{entry("api", nil)}, map[string]any{"branch": "staging"}},
		{"commands beside", "publish.commands", []any{entry("api", nil)}, map[string]any{"commands": []any{"true"}}},
		{"CI repository beside", "publish.automatic", []any{entry("api", nil)}, map[string]any{"automatic": map[string]any{"ci": "github", "repository": "acme/api"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			block := map[string]any{"automatic": map[string]any{"ci": "github"}, "repositories": tt.repositories}
			maps.Copy(block, tt.top)
			cfg, err := ParseConfig(block, automaticStates)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			paths := make([]string, 0, len(cfg.Repositories))
			for _, r := range cfg.Repositories {
				paths = append(paths, r.Path+"="+r.Owner+"/"+r.Repo)
			}
			if err != nil || !slices.Equal(paths, []string{"api=acme/api", "web=acme/web"}) {
				t.Errorf("ParseConfig = %q, %v", paths, err)
			}
		})
	}
}

func TestRepositories_FixOnSecondRepositoryAfterItsCIFailed(t *testing.T) {
	m := newManyScene(t, nil)
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	both := m.next(m.push(""))
	m.ci["api"], m.ci["web"] = domain.CIStatusPassing, domain.CIStatusFailing
	if _, err := m.publisher.CheckCI(t.Context(), both); err == nil {
		t.Fatal("the failed CI of web was not reported")
	}
	pushed := m.git(m.remoteOf("api"), "rev-parse", "staging")

	m.write(m.tree("web"), "new.txt", "webfix\n")
	m.ci["web"] = domain.CIStatusPassing
	again, err := m.publisher.Push(t.Context(), m.tracker.issue, both)
	if err != nil {
		t.Fatalf("Push of the fix: %v", err)
	}
	next, err := m.publisher.Next(t.Context(), m.tracker.issue, again)
	if err != nil {
		t.Fatalf("Next of the fix: %v", err)
	}
	if got := m.git(m.remoteOf("web"), "show", "staging:new.txt"); got != "webfix" {
		t.Errorf("web = %q, want the fix", got)
	}
	if got := m.git(m.remoteOf("api"), "rev-parse", "staging"); got != pushed {
		t.Error("api was pushed again")
	}
	if err := m.publisher.Finish(t.Context(), m.tracker.issue, next); err != nil {
		t.Fatalf("Finish: %v", err)
	}
}

// Databases of earlier versions hold the bare merge.
func TestRepositories_SingleMergeTextIsBare(t *testing.T) {
	s, p := newAutomatic(t, "true")
	merge, err := p.Push(t.Context(), s.tracker.issue, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(merge, " \n") {
		t.Errorf("merge = %q, want it bare", merge)
	}
	if next, err := p.Next(t.Context(), s.tracker.issue, merge); err != nil || next != merge {
		t.Errorf("Next = %q, %v, want %q", next, err, merge)
	}
}

// checksOnly makes the repository at the given places of the block need no CI.
func checksOnly(places ...int) func(map[string]any) {
	return func(block map[string]any) {
		for _, i := range places {
			r := block["repositories"].([]any)[i].(map[string]any)
			r["checks_only"] = true
			delete(r, "repository")
		}
	}
}

func TestRepositories_ChecksOnlyWaitsForNoCI(t *testing.T) {
	m := newManyScene(t, checksOnly(0))
	read := m.publisher.FetchCI
	m.publisher.FetchCI = func(ctx context.Context, r Repository, commit string) (domain.CIResult, error) {
		if r.ChecksOnly {
			t.Errorf("the CI of %s was read", r.Path)
		}
		return read(ctx, r, commit)
	}
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	first := m.push("")
	m.wantPublished("after Push", "api")
	if passed, err := m.publisher.CheckCI(t.Context(), first); !passed || err != nil {
		t.Fatalf("CheckCI of api = %v, %v, want passed", passed, err)
	}
	both := m.next(first)
	m.wantPublished("after Next", "api web")
	m.ci["web"] = domain.CIStatusPending
	if passed, err := m.publisher.CheckCI(t.Context(), both); passed || err != nil {
		t.Errorf("CheckCI while web waits = %v, %v", passed, err)
	}
	m.ci["web"] = domain.CIStatusPassing
	if passed, err := m.publisher.CheckCI(t.Context(), both); !passed || err != nil {
		t.Errorf("CheckCI of both = %v, %v, want passed", passed, err)
	}
	if err := m.publisher.Finish(t.Context(), m.tracker.issue, both); err != nil || m.tracker.issue.State != "Review" {
		t.Errorf("Finish = %v, state %q", err, m.tracker.issue.State)
	}
}

func TestRepositories_ChecksOnlyPushesNothingWhenTheyFail(t *testing.T) {
	m := newManyScene(t, func(block map[string]any) {
		checksOnly(0, 1)(block)
		block["automatic"] = map[string]any{} // no CI, so no provider
		block["repositories"].([]any)[1].(map[string]any)["commands"] = []any{"echo broken; exit 1"}
	})
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	_, err := m.publisher.Push(t.Context(), m.tracker.issue, "")
	wantRejection(t, err, "group/web: check", "broken")
	m.wantPublished("after the failed check", "")
}

func TestParseConfig_ChecksOnlyNeedsNoCIRepository(t *testing.T) {
	cfg, err := ParseConfig(map[string]any{
		"automatic": map[string]any{"ci": "github"},
		"repositories": []any{
			map[string]any{"path": "api", "branch": "staging", "commands": []any{"true"}, "checks_only": true},
			map[string]any{"path": "web", "branch": "staging", "commands": []any{"true"}, "checks_only": false, "repository": "acme/web"},
		},
	}, automaticStates)
	if err != nil {
		t.Fatal(err)
	}
	api, web := cfg.Repositories[0], cfg.Repositories[1]
	if !api.ChecksOnly || api.Repo != "" || web.ChecksOnly || web.Repo != "web" || !cfg.WaitsForCI() {
		t.Errorf("repositories = %+v, waits for CI = %v", cfg.Repositories, cfg.WaitsForCI())
	}
}

// newNestedScene has web and the read-only docs inside api, which does not
// ignore them.
func newNestedScene(t *testing.T) *manyScene {
	t.Helper()
	return newPlacedScene(t, map[string]string{"api": "app", "web": "app/src/[w]eb", "docs": "app/src/docs"}, func(block map[string]any) {
		list := block["repositories"].([]any)
		list[0].(map[string]any)["commands"] = []any{"test -f 'src/[w]eb/new.txt' && test -f src/docs/base.txt"}
		list[1].(map[string]any)["commands"] = []any{"test -f ../../new.txt"}
		block["repositories"] = []any{list[1], list[2], list[0]} // the inner one is published first
	})
}

func TestNestedRepositories_EachIsPublishedOnItsOwn(t *testing.T) {
	m := newNestedScene(t)
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("api"), "src/w/own.txt", "of api, though the name of web as a pattern matches it\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	m.ci["api"], m.ci["web"] = domain.CIStatusPassing, domain.CIStatusPassing

	first := m.push("")
	m.wantPublished("after Push", "web")
	both := m.next(first)
	m.wantPublished("after Next", "api web")
	for name, want := range map[string]string{"api": "base.txt\nnew.txt\nsrc/w/own.txt", "web": "base.txt\nnew.txt"} {
		if got := m.git(m.remoteOf(name), "ls-tree", "-r", "--name-only", "staging"); got != want {
			t.Errorf("%s holds %q, want %q", name, got, want)
		}
	}
	if err := m.publisher.Finish(t.Context(), m.tracker.issue, both); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if _, err := os.Stat(m.workspace); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace still there: %v", err)
	}
	for _, name := range []string{"api", "web", "docs"} {
		if trees := m.git(m.source(name), "worktree", "list"); strings.Contains(trees, "\n") {
			t.Errorf("%s keeps worktrees:\n%s", name, trees)
		}
	}
}

func TestNestedRepositories_WorkInTheInnerOneIsNotOfTheOuter(t *testing.T) {
	m := newNestedScene(t)
	m.write(m.tree("docs"), "new.txt", "docs\n")
	_, err := m.publisher.Push(t.Context(), m.tracker.issue, "")
	wantRejection(t, err, "app/src/docs: this repository is read-only", "")

	m = newNestedScene(t)
	if left, err := m.publisher.Unpublished(t.Context(), m.tracker.issue); left || err != nil {
		t.Errorf("Unpublished = %v, %v, want none", left, err)
	}
	m.git(m.tree("api"), "add", "src/docs")
	m.git(m.tree("api"), "commit", "--quiet", "-m", "agent")
	_, err = m.publisher.Push(t.Context(), m.tracker.issue, "")
	wantRejection(t, err, "app: commits on task/PROJ-1 hold files that must not be published: src/docs", "")
}

// Git deletes everything below a worktree with it, so the outer one has to
// stay for as long as one inside it does.
func TestNestedRepositories_TheOuterStaysWithAnInnerThatIsKept(t *testing.T) {
	m := newNestedScene(t)
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.tree("web"), "new.txt", "web\n")
	merge := m.next(m.push(""))
	m.tracker.onWrite = func() { m.write(m.tree("web"), "late.txt", "late\n") }
	if err := m.publisher.Finish(t.Context(), m.tracker.issue, merge); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if text, err := os.ReadFile(filepath.Join(m.tree("web"), "late.txt")); err != nil || string(text) != "late\n" {
		t.Errorf("late work = %q, %v", text, err)
	}
	if _, err := os.Stat(filepath.Join(m.tree("api"), "new.txt")); err != nil {
		t.Errorf("the outer worktree is gone: %v", err)
	}
}

func TestNestedRepositories_AKeptOneKeepsOnlyThoseAroundIt(t *testing.T) {
	for _, test := range []struct {
		name, late string
		places     map[string]string
		kept       string
	}{
		{"innermost of three", "docs", map[string]string{"api": "app", "web": "app/x", "docs": "app/x/y"}, "api web docs"},
		{"sibling with a similar name", "web", map[string]string{"api": "app", "web": "app-b", "docs": "app/x"}, "web"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := newPlacedScene(t, test.places, func(block map[string]any) {
				list := block["repositories"].([]any)
				list[0].(map[string]any)["commands"] = []any{"true"}
				list[1].(map[string]any)["commands"] = []any{"true"}
				block["repositories"] = []any{list[1], list[2], list[0]}
			})
			m.write(m.tree("api"), "new.txt", "api\n")
			m.write(m.tree("web"), "new.txt", "web\n")
			m.ci["api"], m.ci["web"] = domain.CIStatusPassing, domain.CIStatusPassing
			merge := m.next(m.push(""))
			m.tracker.onWrite = func() { m.write(m.tree(test.late), "late.txt", "late\n") }
			if err := m.publisher.Finish(t.Context(), m.tracker.issue, merge); err != nil {
				t.Fatalf("Finish: %v", err)
			}
			if _, err := os.Stat(filepath.Join(m.tree(test.late), "late.txt")); err != nil {
				t.Errorf("late work is gone: %v", err)
			}
			var kept []string
			for _, name := range []string{"api", "web", "docs"} {
				if _, err := os.Stat(filepath.Join(m.tree(name), "base.txt")); err == nil {
					kept = append(kept, name)
				}
			}
			if got := strings.Join(kept, " "); got != test.kept {
				t.Errorf("kept %q, want %q", got, test.kept)
			}
		})
	}
}
