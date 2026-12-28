package setup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/project"
	"github.com/sortie-ai/sortie/internal/service"
)

// placeRepository moves a new repository to dir.
func placeRepository(t *testing.T, dir string) string {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(dir), 0o750), os.Rename(testRepository(t), dir)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFolderAndDetect(t *testing.T) {
	root := t.TempDir()
	eco := filepath.Join(root, "eco")
	api, web := placeRepository(t, filepath.Join(eco, "api")), placeRepository(t, filepath.Join(eco, "group", "web"))
	placeRepository(t, filepath.Join(eco, "node_modules", "dep"))
	placeRepository(t, filepath.Join(eco, ".cache", "x"))
	placeRepository(t, filepath.Join(api, "nested"))
	placeRepository(t, filepath.Join(eco, "a", "b", "c", "deep"))
	if out, err := exec.Command("git", "-C", api, "worktree", "add", "-q", "--detach", filepath.Join(eco, "linked")).CombinedOutput(); err != nil { //nolint:gosec // fixed test arguments
		t.Fatalf("worktree: %v %s", err, out)
	}
	if got := detect(eco); !slices.Equal(got, []string{api, web}) {
		t.Errorf("detect = %q", got)
	}
	for dir, want := range map[string]string{eco: eco, api: api, filepath.Join(eco, "group"): filepath.Join(eco, "group")} {
		if got, err := Folder(t.Context(), dir); err != nil || got != want {
			t.Errorf("Folder(%s) = %q, %v", dir, got, err)
		}
	}
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Folder(t.Context(), empty); err == nil {
		t.Error("a folder without repositories was accepted")
	}
	t.Setenv("HOME", eco)
	if got := detect(eco); got != nil {
		t.Errorf("the home folder was searched: %q", got)
	}
}

// openRepositories sets up the board, the states, and the agent of the project
// in folder.
func openRepositories(t *testing.T, folder string, change func(*Options)) *driver {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	mustWriteEnv(t, folder, "JIRA_PROJECT=KAN\nJIRA_SITE=https://x.example.com\nJIRA_API_TOKEN=secret\n")
	opts := testOptions(t, folder, &fakeServices{})
	if change != nil {
		change(&opts)
	}
	d := start(t, opts)
	d.shows("1 of 7: Board")
	d.press(tea.KeyDown, tea.KeyEnter)
	d.shows("2 of 7: States")
	d.press(tea.KeyUp, tea.KeyUp, tea.KeyEnter)
	d.shows("3 of 7: Agent")
	d.fill(keyModel, "two")
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("4 of 7: Repositories")
	return d
}

func (d *driver) button(label string) {
	d.t.Helper()
	for range 40 {
		if strings.Contains(d.m.View().Content, "> "+label) {
			d.press(tea.KeyEnter)
			return
		}
		d.press(tea.KeyDown)
	}
	d.t.Fatalf("no button %s:\n%s", label, d.m.View().Content)
}

// A general folder with several repositories, which is no repository itself.
func TestSetUpAGeneralFolder(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "eco")
	api, docs, web := placeRepository(t, filepath.Join(folder, "api")), placeRepository(t, filepath.Join(folder, "docs")), placeRepository(t, filepath.Join(folder, "web"))
	fakeOpenCode(t, `echo '{"install":"npm ci","checks":"npm test"}'`)
	var asked []string
	d := openRepositories(t, folder, func(opts *Options) {
		opts.CheckCI = func(_ context.Context, s project.Settings) error {
			asked = append(asked, s.CIRepository+"@"+s.Branch)
			return ErrNoCI
		}
	})
	d.shows("api", "docs", "web", "fill in Checks", "Add another folder")
	d.button("Continue")
	d.shows("api: fill in Checks")

	// Each repository gets its own proposal, and nothing of it unasked.
	d.press(tea.KeyDown, tea.KeyEnter)
	if d.m.(model).screen != screenAdvice {
		d.press(tea.KeyUp)
	}
	for _, name := range []string{"api", "web"} {
		m := d.m.(model)
		if m.screen != screenAdvice {
			at := slices.IndexFunc(m.list, func(r project.Repository) bool { return r.Name() == name })
			for d.m.(model).at != at || d.m.(model).navigation != 0 {
				d.press(tea.KeyDown)
			}
			d.press(tea.KeyEnter)
		}
		d.shows("What the agent proposes", "npm test")
		d.press(tea.KeyEnter)
		d.fill(keyRepository, "owner/"+name)
		if name == "web" {
			d.fill(keyBranch, "nope")
		}
		d.button("Accept")
	}
	for d.m.(model).at != 1 || d.m.(model).navigation != 0 {
		d.press(tea.KeyDown)
	}
	d.press(tea.KeyEnter)
	d.press(tea.KeyEsc) // the proposal
	d.shows("Repository "+docs, "staging")
	d.fill(keyUse, "read")
	d.button("Accept")
	d.button("Continue")
	d.shows("web: shared branch", "origin/nope")
	for d.m.(model).at != 2 || d.m.(model).navigation != 0 {
		d.press(tea.KeyDown)
	}
	d.key("u")
	d.key("u")
	d.press(tea.KeyEnter)
	d.fill(keyBranch, "staging")
	d.button("Accept")
	d.button("Continue")

	d.shows("5 of 7: Work")
	if view := d.m.View().Content; strings.Contains(view, "Checks") || strings.Contains(view, "Shared branch") {
		t.Errorf("Work asks what each repository already answered:\n%s", view)
	}
	d.fill(keyExpert, "Willian Cueva")
	d.button("Continue")
	d.shows("6 of 7: Publish")
	if strings.Contains(d.m.View().Content, "CI repository") {
		t.Error("Publish asks for one CI repository")
	}
	d.button("Continue")
	if !slices.Equal(asked, []string{"owner/web@staging", "owner/api@staging"}) {
		t.Errorf("CI asked for %q", asked)
	}
	d.button("Save")
	d.shows("Setup complete")
	d.press(tea.KeyEnter)
	d.shows("web to staging, api to staging, docs (read-only)", "owner/web, then owner/api")

	got, err := project.Load(folder)
	want := []project.Repository{
		{Source: web, Use: project.UseEdit, Branch: "staging", Install: "npm ci", Checks: "npm test", CIRepository: "owner/web"},
		{Source: api, Use: project.UseEdit, Branch: "staging", Install: "npm ci", Checks: "npm test", CIRepository: "owner/api"},
		{Source: docs, Use: project.UseRead, Branch: "staging", CIRepository: "owner/app"},
	}
	if err != nil || !slices.Equal(got.Repositories, want) || got.Branch != "" {
		t.Errorf("repositories = %+v, %v\nwant %+v", got.Repositories, err, want)
	}
	for _, source := range []string{api, docs, web} {
		if out, _ := git(t.Context(), source, "status", "--porcelain"); out != "" {
			t.Errorf("%s was changed: %s", source, out)
		}
	}

	// A repository that appears later is announced, and waits to be accepted.
	placeRepository(t, filepath.Join(folder, "mobile"))
	d = start(t, testOptions(t, folder, &fakeServices{}))
	d.shows("New in this folder: mobile")
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("mobile", project.UseNone)
	d.button("Save")
	if got, _ := project.Load(folder); len(got.Repositories) != 4 || got.Repositories[3].Use != project.UseNone {
		t.Errorf("repositories = %+v", got.Repositories)
	}
	d = start(t, testOptions(t, folder, &fakeServices{}))
	if strings.Contains(d.m.View().Content, "New in this folder") {
		t.Error("a repository that was answered is announced again")
	}
}

// A main project that needs another one from a different place.
func TestRelateARepositoryElsewhere(t *testing.T) {
	repo := savedProject(t)
	lib := placeRepository(t, filepath.Join(t.TempDir(), "lib"))
	fakeOpenCode(t, "exit 1")
	services := &fakeServices{status: service.Status{On: true, Running: true}}
	opts := testOptions(t, repo, services)
	opts.CheckCI = func(_ context.Context, s project.Settings) error {
		if s.CIRepository == "owner/lib" {
			return ErrNoCI
		}
		return nil
	}
	d := start(t, opts)
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("editable", "staging, checks: make test")
	d.press(tea.KeyUp, tea.KeyEnter)
	d.shows("Add another folder")
	d.enter(filepath.Join(lib, "nope"))
	d.button("Accept")
	d.shows("nope")
	d.fill(keyFolder, lib)
	d.button("Accept")
	d.shows(lib, "fill in Checks")
	d.press(tea.KeyEnter)
	d.shows("Ctrl+A to retry the proposal")
	d.fill(keyChecks, "make check")
	d.fill(keyRepository, "owner/lib")
	d.button("Accept")
	d.button("Save")
	d.shows("lib: no CI has run") // the project is on, so its publish would never end
	opts.CheckCI = func(context.Context, project.Settings) error { return nil }

	// Issues that are being worked on have only the old repository.
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, err := project.WorkspaceRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "KAN-9"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := d.m.(model)
	m.opts = opts
	d.m = m
	d.button("Save")
	d.shows("not saved: KAN-9")
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	d.button("Save")
	d.shows("started again", "lib to staging")
	got, err := project.Load(repo)
	want := []project.Repository{
		{Source: repo, Use: project.UseEdit, Branch: "staging", Checks: "make test", CIRepository: "owner/app"},
		{Source: lib, Use: project.UseEdit, Branch: "staging", Checks: "make check", CIRepository: "owner/lib"},
	}
	if err != nil || !slices.Equal(got.Repositories, want) || got.Checks != "" {
		t.Errorf("settings = %+v, %v", got, err)
	}

	// Taking it off again leaves a project of one repository.
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.press(tea.KeyDown, tea.KeyDown) // from the button to the first repository
	d.key("x")
	d.shows("choose " + project.UseNone)
	d.press(tea.KeyDown)
	d.key("x")
	d.button("Save")
	if got, _ := project.Load(repo); got.Repositories != nil || got.Checks != "make test" || got.Branch != "staging" || got.CIRepository != "owner/app" {
		t.Errorf("settings = %+v", got)
	}
}
