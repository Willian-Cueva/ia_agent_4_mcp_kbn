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
	deep := placeRepository(t, filepath.Join(eco, "a", "b", "c", "deep"))
	placeRepository(t, filepath.Join(eco, "1", "2", "3", "4", "5", "6", "7", "8", "too-deep"))
	if out, err := exec.Command("git", "-C", api, "worktree", "add", "-q", "--detach", filepath.Join(eco, "linked")).CombinedOutput(); err != nil { //nolint:gosec // fixed test arguments
		t.Fatalf("worktree: %v %s", err, out)
	}
	if got := detect(eco); !slices.Equal(got, []string{deep, api, web}) {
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

func TestProposedBranchWhenOriginHasOne(t *testing.T) {
	repo := testRepository(t)
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil { //nolint:gosec // fixed test arguments
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("update-ref", "refs/remotes/origin/release/18.0", "HEAD")
	run("update-ref", "-d", "refs/remotes/origin/staging")
	if got := proposed(t.Context(), repo, project.UseEdit).Branch; got != "release/18.0" {
		t.Errorf("branch = %q, want the only one", got)
	}
	run("update-ref", "refs/remotes/origin/other", "HEAD")
	if got := proposed(t.Context(), repo, project.UseEdit).Branch; got != "" {
		t.Errorf("branch = %q, want none among several", got)
	}
}

// The repositories nobody uses can be many, and take one line each.
func TestUnusedRepositoriesAreCompact(t *testing.T) {
	m := model{repo: "/p", list: []project.Repository{
		{Source: "/p", Use: project.UseEdit, Branch: "main", Checks: "make"},
		{Source: "/p/a", Use: project.UseNone}, {Source: "/p/b", Use: project.UseNone},
		{Source: "/p/c", Use: project.UseRead, Branch: "main"},
	}}
	var got []string
	for _, line := range m.repositoriesPage(60).lines {
		got = append(got, strings.Join(strings.Fields(sequence.ReplaceAllString(line, "")), " "))
	}
	want := []string{"> 1. /p editable", "main, checks: make", "", "- a not used", "- b not used", "", "- c read-only", "main", "", "[ Add another folder ]"}
	if !slices.Equal(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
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
	d.shows("Step 1 of 7: Board")
	d.press(tea.KeyDown, tea.KeyEnter)
	d.shows("Step 2 of 7: States")
	d.press(tea.KeyUp, tea.KeyUp, tea.KeyEnter)
	d.shows("Step 3 of 7: Agent")
	d.fill(keyModel, "two")
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("Step 4 of 7: Repositories")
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

	// Each repository gets its own suggestion, and nothing of it unasked.
	for i, name := range []string{"api", "", "web"} {
		if name == "" {
			continue
		}
		for d.m.(model).at != i || d.m.(model).navigation != 0 {
			d.press(tea.KeyDown)
		}
		d.press(tea.KeyEnter)
		if m := d.m.(model); m.screen != screenRepository || m.form.value(keyChecks) != "" {
			t.Fatalf("an agent was asked without a request:\n%s", m.View().Content)
		}
		d.button("Suggest with AI")
		d.shows("What the agent suggests", "npm test")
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

	d.shows("Step 5 of 7: Work")
	if view := d.m.View().Content; strings.Contains(view, "Checks") || strings.Contains(view, "Shared branch") {
		t.Errorf("Work asks what each repository already answered:\n%s", view)
	}
	d.button("Continue")
	d.shows("Step 6 of 7: Publish")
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
	d.shows("web to staging, api to staging, docs (read-only)", "CI of owner/web, then CI of owner/api")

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
	d.button("Suggest with AI")
	d.shows("no suggestion")
	d.fill(keyChecks, "make check")
	d.fill(keyRepository, "owner/lib")
	d.button("Accept")
	d.button("Save")
	d.shows("no CI has run on the shared branch of lib") // the project is on, so its publish would never end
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

// Start names every repository without CI at once, and opens the section where
// each can be answered.
func TestStartWithRepositoriesWithoutCI(t *testing.T) {
	repo := savedProject(t)
	root := t.TempDir()
	s, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.Branch, s.Checks, s.CIRepository = "", "", ""
	for _, name := range []string{"api", "web", "lib"} {
		s.Repositories = append(s.Repositories, project.Repository{Source: placeRepository(t, filepath.Join(root, name)), Use: project.UseEdit, Branch: "staging", Checks: "make test", CIRepository: "owner/" + name})
	}
	s.Repositories = append(s.Repositories, project.Repository{Source: repo, Use: project.UseNone})
	if err := project.Save(repo, s, nil); err != nil {
		t.Fatal(err)
	}
	opts := testOptions(t, repo, &fakeServices{})
	var asked []string
	opts.CheckCI = func(_ context.Context, s project.Settings) error {
		asked = append(asked, s.CIRepository)
		if s.CIRepository == "owner/web" {
			return nil
		}
		return ErrNoCI
	}
	d := start(t, opts)
	d.key("s")
	d.shows("Repositories", "no CI has run on the shared branch of api, lib")
	if text := d.text(); strings.Count(text, "! no CI on staging") != 2 {
		t.Fatalf("the repositories without CI are not marked:\n%s", text)
	}
	for _, i := range []int{0, 2} {
		for d.m.(model).at != i || d.m.(model).navigation != 0 {
			d.press(tea.KeyDown)
		}
		d.press(tea.KeyEnter)
		d.fill(keyConfirm, "only")
		d.hides("CI repository")
		d.button("Accept")
	}
	d.hides("no CI on staging")
	asked = nil
	d.button("Save")
	d.shows("Saved.", "Checks of api, then CI of owner/web, then Checks of lib")
	got, err := project.Load(repo)
	if err != nil || !got.Repositories[0].ChecksOnly || got.Repositories[1].ChecksOnly || !got.Repositories[2].ChecksOnly || got.Repositories[0].CIRepository != "owner/api" {
		t.Errorf("repositories = %+v, %v", got.Repositories, err)
	}
	d.key("s")
	d.shows("KAN-1")
	if slices.Contains(asked, "owner/api") || slices.Contains(asked, "owner/lib") {
		t.Errorf("CI was read of %q", asked)
	}
}

// A suggestion about one of several repositories fills its own question.
func TestSuggestHowARepositoryIsConfirmed(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "eco")
	api := placeRepository(t, filepath.Join(folder, "api"))
	placeRepository(t, filepath.Join(folder, "web"))
	fakeOpenCode(t, `echo '{"checks":"npm test","confirm":"checks","ci":"on: push"}'`)
	d := openRepositories(t, folder, nil)
	d.press(tea.KeyEnter)
	d.button("Suggest with AI")
	d.shows("CONFIRM WITH", confirmChecks, "clean environment")
	d.press(tea.KeyEnter)
	if got := d.m.(model).form.value(keyConfirm); got != confirmChecks {
		t.Errorf("confirm = %q", got)
	}
	d.button("Suggest with AI")
	d.press(tea.KeyRight, tea.KeyEnter)
	if got := d.m.(model).form.value(keyConfirm); got != confirmCI || !regular(filepath.Join(api, ciFile)) {
		t.Errorf("confirm = %q with a new CI file", got)
	}
}
