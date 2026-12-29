package project

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
)

func manySettings(repositories ...Repository) Settings {
	s := fullSettings()
	s.Branch, s.Install, s.Checks = "", "", ""
	s.Publish, s.CI, s.Repositories = PublishAutomatic, "github", repositories
	return s
}

func TestPlacesKeepTheDistanceBetweenRepositories(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, folder, sources, want string }{
		{"children of a general folder", "/w/eco", "/w/eco/api /w/eco/group/web", "api group/web"},
		{"one child", "/w/eco", "/w/eco/api", "api"},
		{"a main project and one elsewhere", "/w/app", "/w/app /x/y/lib", "w/app x/y/lib"},
		{"a main project and its sibling", "/w/app", "/w/app /w/lib", "app lib"},
		{"a main project and those inside it", "/w/app", "/w/app/src/lib /w/app", "app/src/lib app"},
		{"children and one elsewhere", "/w/eco", "/w/eco/api /w/lib", "eco/api lib"},
	} {
		s := Settings{Repositories: []Repository{{Source: "/unused/elsewhere", Use: UseNone}}}
		for source := range strings.FieldsSeq(tt.sources) {
			s.Repositories = append(s.Repositories, Repository{Source: source, Use: UseEdit})
		}
		var places []string
		for _, r := range s.Places(tt.folder) {
			places = append(places, r.Path)
		}
		if got := strings.Join(places, " "); got != tt.want {
			t.Errorf("%s: places = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestRepositoriesProblem(t *testing.T) {
	t.Parallel()

	good := Repository{Source: "/w/api", Use: UseEdit, Branch: "staging", Checks: "true", CIRepository: "o/api"}
	with := func(change func(*Repository)) Repository { r := good; change(&r); return r }
	for _, tt := range []struct {
		name, want   string
		repositories []Repository
	}{
		{"valid", "", []Repository{good, {Source: "/w/docs", Use: UseRead, Branch: "main"}, {Source: "/w/old", Use: UseNone}}},
		{"nothing to change", "at least one", []Repository{{Source: "/w/docs", Use: UseRead, Branch: "main"}}},
		{"no branch", "api: fill in Shared branch", []Repository{with(func(r *Repository) { r.Branch = "" })}},
		{"no checks", "api: fill in Checks", []Repository{with(func(r *Repository) { r.Checks = "" })}},
		{"one inside another", "", []Repository{good, with(func(r *Repository) { r.Source = "/w/api/web" })}},
		{"twice", "twice", []Repository{good, good}},
	} {
		if got := RepositoriesProblem(tt.repositories); (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: problem = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestRenderRepositories(t *testing.T) {
	t.Parallel()

	s := manySettings(
		Repository{Source: "/srv/it's mine/app/web", Use: UseEdit, Branch: "staging", Install: "npm ci", Checks: "npm test && echo {{x}}", CIRepository: "o/web"},
		Repository{Source: "/srv/it's mine/app/api", Use: UseEdit, Branch: "main", Checks: "go test ./...", CIRepository: "o/api"},
		Repository{Source: "/srv/it's mine/app/docs", Use: UseRead, Branch: "main"},
		Repository{Source: "/srv/it's mine/app/old", Use: UseNone, Branch: "main"},
	)
	got, prompt := frontMatter(t, s)
	publish := got["publish"].(map[string]any)
	if text := fmt.Sprint(publish["repositories"]); text != "[map[branch:staging commands:[npm ci npm test && echo {{x}}] path:web repository:o/web] map[branch:main commands:[go test ./...] path:api repository:o/api] map[branch:main path:docs read_only:true]]" {
		t.Errorf("repositories = %s", text)
	}
	for _, key := range []string{"branch", "commands"} {
		if publish[key] != nil {
			t.Errorf("publish.%s = %v beside the repositories", key, publish[key])
		}
	}
	if text := fmt.Sprint(publish["automatic"]); text != "map[ci:github]" {
		t.Errorf("automatic = %s", text)
	}

	parsed, err := template.New("").Parse(prompt)
	var rendered strings.Builder
	if err == nil {
		err = parsed.Execute(&rendered, map[string]any{"issue": map[string]any{"identifier": "KAN-1", "title": "t", "description": "d"}, "park": nil})
	}
	for _, want := range []string{"- web\n", "- api\n", "- docs (read-only", "in web: npm test && echo {{x}}", "in api: go test ./..."} {
		if err != nil || !strings.Contains(rendered.String(), want) {
			t.Errorf("prompt lacks %q (%v):\n%s", want, err, rendered.String())
		}
	}
	if strings.Contains(rendered.String(), "- old") {
		t.Error("the prompt names a repository that is not used")
	}
}

func TestRenderChecksOnly(t *testing.T) {
	t.Parallel()

	s := manySettings(
		Repository{Source: "/srv/app/web", Use: UseEdit, Branch: "staging", Checks: "a", CIRepository: "o/web", ChecksOnly: true},
		Repository{Source: "/srv/app/api", Use: UseEdit, Branch: "main", Checks: "b", CIRepository: "o/api"},
	)
	got, _ := frontMatter(t, s)
	publish := got["publish"].(map[string]any)
	if text := fmt.Sprint(publish["repositories"], publish["automatic"]); text != "[map[branch:staging checks_only:true commands:[a] path:app/web] map[branch:main commands:[b] path:app/api repository:o/api]] map[ci:github]" {
		t.Errorf("publish = %s", text)
	}

	s.Repositories, s.Branch, s.Checks, s.CIRepository, s.ChecksOnly = nil, "staging", "a", "o/r", true
	got, _ = frontMatter(t, s)
	if text := fmt.Sprint(got["publish"].(map[string]any)["automatic"]); text != "map[checks_only:true ci:github]" {
		t.Errorf("automatic = %s", text)
	}
	if one := s.Published("/srv/app"); len(one) != 1 || !one[0].ChecksOnly {
		t.Errorf("Published = %+v", one)
	}
}

// hookScene runs the after_create of a project on real repositories.
type hookScene struct {
	*testing.T
	root string
}

func (s hookScene) git(dir string, args ...string) string {
	s.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-C", dir}, args...)...) //nolint:gosec // fixed test arguments
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s hookScene) repository(name string) string {
	s.Helper()
	dir, remote := filepath.Join(s.root, name), filepath.Join(s.root, "remotes", name)
	s.git(".", "init", "-q", "--bare", "-b", "staging", remote)
	s.git(".", "init", "-q", "-b", "staging", dir)
	s.git(dir, "commit", "-q", "--allow-empty", "-m", "init")
	s.git(dir, "remote", "add", "origin", remote)
	s.git(dir, "push", "-q", "origin", "staging")
	return dir
}

// run creates the workspace, and deletes it when the hook fails, as Sortie does.
func (s hookScene) run(settings Settings, folder string) (string, error) {
	s.Helper()
	text, err := settings.Render(folder)
	if err != nil {
		s.Fatal(err)
	}
	_, hook, _ := strings.Cut(text, "after_create: |\n")
	hook, _, _ = strings.Cut(hook, "\n  timeout_ms")
	workspace := filepath.Join(s.root, "work", "KAN-1")
	if err := os.MkdirAll(workspace, 0o750); err != nil {
		s.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", hook) //nolint:gosec // the generated script
	cmd.Dir, cmd.Env = workspace, append(os.Environ(), "SORTIE_ISSUE_IDENTIFIER=KAN-1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if err := os.RemoveAll(workspace); err != nil {
			s.Fatal(err)
		}
		return workspace, fmt.Errorf("%w: %s", err, out)
	}
	return workspace, nil
}

func TestHookMakesAWorktreePerRepository(t *testing.T) {
	t.Parallel()

	s := hookScene{T: t, root: t.TempDir()}
	folder := filepath.Join(s.root, "eco")
	related := manySettings(Repository{Source: s.repository("app"), Use: UseEdit, Branch: "staging", Checks: "true"}, Repository{Source: s.repository("lib"), Use: UseRead, Branch: "staging"})
	if err := os.WriteFile(filepath.Join(s.root, "app", "AGENTS.md"), []byte("of app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if workspace, err := s.run(related, filepath.Join(s.root, "app")); err != nil {
		t.Error(err)
	} else if entries, err := os.ReadDir(workspace); err != nil || len(entries) != 2 {
		t.Errorf("the workspace of a main project holds %v, %v, want its two repositories", entries, err)
	} else if err := os.RemoveAll(workspace); err != nil {
		t.Fatal(err)
	}

	settings := manySettings(
		Repository{Source: s.repository("eco/api"), Use: UseEdit, Branch: "staging", Checks: "true"},
		Repository{Source: s.repository("eco/group/web"), Use: UseEdit, Branch: "staging", Install: "test -e ../../docs/.git && touch installed", Checks: "true"},
		Repository{Source: s.repository("eco/docs"), Use: UseRead, Branch: "staging"},
	)
	if err := os.WriteFile(filepath.Join(folder, "AGENTS.md"), []byte("general\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace, err := s.run(settings, folder)
	if err != nil {
		t.Fatal(err)
	}
	for place, branch := range map[string]string{"api": "task/KAN-1", "group/web": "task/KAN-1", "docs": ""} {
		if got := s.git(filepath.Join(workspace, place), "branch", "--show-current"); got != branch {
			t.Errorf("%s is on %q, want %q", place, got, branch)
		}
	}
	if _, err := os.Stat(filepath.Join(workspace, "group/web/installed")); err != nil {
		t.Errorf("Install did not run in its repository: %v", err)
	}
	if text, err := os.ReadFile(filepath.Join(workspace, "AGENTS.md")); err != nil || string(text) != "general\n" {
		t.Errorf("AGENTS.md = %q, %v", text, err)
	}
}

// The outer repository has to be there first, whatever the order they are
// published in.
func TestHookNestsRepositories(t *testing.T) {
	t.Parallel()

	s := hookScene{T: t, root: t.TempDir()}
	app := s.repository("app")
	settings := manySettings(
		Repository{Source: s.repository("app/src/lib"), Use: UseEdit, Branch: "staging", Install: "test -e ../../.git", Checks: "true"},
		Repository{Source: s.repository("app/src/docs"), Use: UseRead, Branch: "staging"},
		Repository{Source: app, Use: UseEdit, Branch: "staging", Install: "test -e src/lib/.git", Checks: "true"},
	)
	workspace, err := s.run(settings, app)
	if err != nil {
		t.Fatal(err)
	}
	for place, branch := range map[string]string{"app": "task/KAN-1", "app/src/lib": "task/KAN-1", "app/src/docs": ""} {
		dir := filepath.Join(workspace, place)
		if got := s.git(dir, "branch", "--show-current"); got != branch {
			t.Errorf("%s is on %q, want %q", place, got, branch)
		}
		if top := s.git(dir, "rev-parse", "--show-prefix"); top != "" {
			t.Errorf("%s is no worktree of its own, but %q of another", place, top)
		}
	}
	const separate = "Some of them lie inside another one"
	if text, err := settings.Render(app); err != nil || !strings.Contains(text, separate) {
		t.Errorf("the prompt does not say that they are separate: %v", err)
	}
	settings.Repositories[2].Use = UseNone
	if text, err := settings.Render(app); err != nil || strings.Contains(text, separate) {
		t.Errorf("the prompt speaks of nested repositories without any: %v", err)
	}
}

// A failed hook must not keep the next try from working, and a branch with
// work is never replaced.
func TestHookStartsAgainAfterAFailure(t *testing.T) {
	t.Parallel()

	for _, many := range []bool{false, true} {
		s := hookScene{T: t, root: t.TempDir()}
		api, web := s.repository("eco/api"), s.repository("eco/web")
		folder := filepath.Join(s.root, "eco")
		settings := func(install string) Settings {
			if many {
				return manySettings(Repository{Source: api, Use: UseEdit, Branch: "staging", Checks: "true"}, Repository{Source: web, Use: UseEdit, Branch: "staging", Install: install, Checks: "true"})
			}
			folder = api
			one := fullSettings()
			one.Install = install
			return one
		}
		if _, err := s.run(settings("exit 3"), folder); err == nil {
			t.Fatal("a failed Install was not reported")
		}
		workspace, err := s.run(settings("true"), folder)
		if err != nil {
			t.Fatalf("many=%v: the second try failed: %v", many, err)
		}
		tree := workspace
		if many {
			tree = filepath.Join(workspace, "api")
		}
		s.git(tree, "commit", "-q", "--allow-empty", "-m", "work")
		work := s.git(tree, "rev-parse", "HEAD")
		if err := os.RemoveAll(workspace); err != nil {
			t.Fatal(err)
		}
		if _, err := s.run(settings("true"), folder); err == nil {
			t.Errorf("many=%v: a branch with work was replaced", many)
		}
		if got := s.git(api, "rev-parse", "task/KAN-1"); got != work {
			t.Errorf("many=%v: the work is gone", many)
		}
	}
}

// A branch that is taken fails the hook the same way on every try, so the hook
// says what a person has to do and leaves the other work alone.
func TestHookNamesWhatHoldsTheBranch(t *testing.T) {
	t.Parallel()

	for _, many := range []bool{false, true} {
		s := hookScene{T: t, root: t.TempDir()}
		api := s.repository("eco/api")
		folder, settings := api, fullSettings()
		settings.Install = ""
		if many {
			web := s.repository("eco/web")
			folder = filepath.Join(s.root, "eco")
			settings = manySettings(Repository{Source: web, Use: UseEdit, Branch: "staging", Checks: "true"}, Repository{Source: api, Use: UseEdit, Branch: "staging", Checks: "true"})
		}
		other := filepath.Join(s.root, "other project", "KAN-1")
		s.git(api, "worktree", "add", "-q", "-b", "task/KAN-1", other, "origin/staging")
		if err := os.WriteFile(filepath.Join(other, "draft"), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, err := s.run(settings, folder)
		if err == nil || !strings.Contains(err.Error(), "sortie-blocked: ") || !strings.Contains(err.Error(), "task/KAN-1") || !strings.Contains(err.Error(), other) {
			t.Errorf("many=%v: a branch open elsewhere gave %v", many, err)
		}
		if text, err := os.ReadFile(filepath.Join(other, "draft")); err != nil || string(text) != "mine" {
			t.Errorf("many=%v: the other folder changed: %q, %v", many, text, err)
		}

		s.git(other, "commit", "-q", "--allow-empty", "-m", "work")
		if err := os.RemoveAll(other); err != nil {
			t.Fatal(err)
		}
		if _, err := s.run(settings, folder); err == nil || !strings.Contains(err.Error(), "sortie-blocked: ") || !strings.Contains(err.Error(), "origin/staging") {
			t.Errorf("many=%v: a branch with unpublished commits gave %v", many, err)
		}

		s.git(api, "branch", "-m", "task/KAN-1", "backup/KAN-1")
		if _, err := s.run(settings, folder); err != nil {
			t.Errorf("many=%v: the hook failed once the branch was free: %v", many, err)
		}
	}
}
