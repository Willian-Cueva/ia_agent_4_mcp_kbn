package setup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/project"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/service"
)

type driver struct {
	t *testing.T
	m tea.Model

	quit bool
}

// send delivers msg, then everything its commands answer with.
func (d *driver) send(msg tea.Msg) {
	d.t.Helper()
	var cmd tea.Cmd
	d.m, cmd = d.m.Update(msg)
	d.run(cmd)
}

func (d *driver) run(cmd tea.Cmd) {
	d.t.Helper()
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.QuitMsg:
		d.quit = true
	case tea.BatchMsg:
		for _, cmd := range msg {
			d.run(cmd)
		}
	default:
		// The messages of tea.Sequence have a type of their own.
		if cmds := reflect.ValueOf(msg); cmds.Kind() == reflect.Slice {
			for i := range cmds.Len() {
				d.run(cmds.Index(i).Interface().(tea.Cmd))
			}
			return
		}
		d.send(msg)
	}
}

func (d *driver) press(codes ...rune) {
	d.t.Helper()
	for _, code := range codes {
		d.send(tea.KeyPressMsg{Code: code})
	}
}
func (d *driver) key(key string) {
	d.t.Helper()
	if letter, ok := strings.CutPrefix(key, "ctrl+"); ok {
		d.send(tea.KeyPressMsg{Code: rune(letter[0]), Mod: tea.ModCtrl})
		return
	}
	d.send(tea.KeyPressMsg{Code: rune(key[0]), Text: key})
}

// fill replaces the answer of a question of the open section.
func (d *driver) fill(key, value string) {
	d.t.Helper()
	m := d.m.(model)
	at := slices.IndexFunc(m.form.fields, func(f field) bool { return f.key == key })
	if at < 0 {
		d.t.Fatalf("no question %s on the screen:\n%s", key, m.View().Content)
	}
	if m.form.fields[at].advanced && !m.form.open {
		for d.m.(model).form.fields[d.m.(model).form.at].key != keyAdvanced || d.m.(model).navigation != 0 {
			d.press(tea.KeyDown)
		}
		d.press(tea.KeyEnter)
	}
	for d.m.(model).form.at != at || d.m.(model).navigation != 0 {
		d.press(tea.KeyDown)
	}
	d.key("ctrl+u")
	d.enter(value)
}

// pick changes a choice until it has value.
func (d *driver) pick(key, value string) {
	d.t.Helper()
	at := slices.IndexFunc(d.m.(model).form.fields, func(f field) bool { return f.key == key })
	if at < 0 {
		d.t.Fatalf("no question %s on the screen:\n%s", key, d.m.View().Content)
	}
	for d.m.(model).form.at != at || d.m.(model).navigation != 0 {
		d.press(tea.KeyDown)
	}
	for range d.m.(model).form.fields[at].choices {
		if d.m.(model).form.value(key) == value {
			return
		}
		d.press(tea.KeyRight)
	}
	d.t.Fatalf("%s cannot be %q", key, value)
}

func (d *driver) enter(text string) { d.t.Helper(); d.send(tea.PasteMsg{Content: text}) }
func (d *driver) shows(parts ...string) {
	d.t.Helper()
	view := d.m.View().Content
	for _, part := range parts {
		if !strings.Contains(view, part) {
			d.t.Fatalf("screen lacks %q:\n%s", part, view)
		}
	}
}

func testRepository(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init"},
		{"update-ref", "refs/remotes/origin/staging", "HEAD"},
		{"remote", "add", "origin", "git@github.com:owner/app.git"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil { //nolint:gosec // fixed test arguments
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

type fakeServices struct {
	status service.Status
	calls  []string
}

func (f *fakeServices) Status(context.Context, string) (service.Status, error) { return f.status, nil }
func (f *fakeServices) On(context.Context, string) (string, error) {
	f.calls = append(f.calls, "on")
	f.status = service.Status{On: true, Running: true}
	return "", nil
}
func (f *fakeServices) Off(context.Context, string) error {
	f.calls = append(f.calls, "off")
	f.status = service.Status{}
	return nil
}

func testStates() []domain.BoardState {
	return []domain.BoardState{
		{Name: "Por hacer", Category: domain.BoardWaiting}, {Name: "En revisión", Category: domain.BoardStarted},
		{Name: "Bloqueado", Category: domain.BoardWaiting}, {Name: "Hecha", Category: domain.BoardDone}, {Name: "Otra", Category: domain.BoardStarted},
	}
}

// testOptions opens the interface on repo with a board, a CI, and services
// that work. The commands of OpenCode are not called.
func testOptions(t *testing.T, repo string, services *fakeServices) Options {
	t.Helper()
	return Options{
		Version:  "0.1.0",
		Trackers: []Tracker{{Kind: "clickup", TrackerSetup: registry.TrackerSetup{Endpoint: "https://click.example.com", TokenURL: "https://click.example.com/tokens"}}, {Kind: "jira", TrackerSetup: registry.TrackerSetup{ActiveSprint: "sprint in openSprints()", ProjectHelp: "Project key", TokenHelp: "An API token.", AccountHelp: "Its account.", TokenURL: "https://jira.example.com/tokens"}}},
		CIKinds:  []string{"github", "gitlab"},
		Repo:     repo,
		Connect: func(s project.Settings) (domain.TrackerAdapter, error) {
			credential := s.Credential
			if credential == "" && regular(s.EnvFile) {
				credential, _ = config.ResolveFromEnvFile(s.TokenReference(), s.EnvFile)
			}
			if strings.Contains(credential, "wrong") {
				return nil, errors.New("bad token")
			}
			return fakeBoard{states: testStates()}, nil
		},
		Check:    func(string) error { return nil },
		CheckCI:  func(context.Context, project.Settings) error { return nil },
		Services: services,
		Live:     &fakeLive{},
		Newer:    func(context.Context) (string, error) { return "", nil },
		Update:   func(context.Context, string) error { return nil },
	}
}

func start(t *testing.T, opts Options) *driver {
	t.Helper()
	m := newModel(t.Context(), opts)
	m.orchestrators, m.models, m.listsRead = []string{"build", "gentle-orchestrator"}, []string{"a/one", "b/two"}, true
	d := &driver{t: t, m: m}
	d.run(m.Init())
	return d
}

func TestSetUpAProject(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := testRepository(t)
	// The application's own .env is neither read nor written.
	const own = "DB_PASSWORD=x\nJIRA_SITE=https://own.example.com\nJIRA_TOKEN=own\n"
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	services := &fakeServices{}
	d := start(t, testOptions(t, repo, services))

	// Board: the token is typed, and goes to the folder of the project.
	env := func() string {
		text, err := os.ReadFile(project.EnvPath(repo))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(text)
	}
	d.shows("Step 1 of 7: Board", "jira", "Token variable")
	if got := d.m.(model).form.value(keyTokenVar); got != "JIRA_API_TOKEN" {
		t.Errorf("token variable = %q", got)
	}
	if strings.Contains(d.m.View().Content, "own.example.com") {
		t.Error("the board was filled in from the application's .env")
	}
	d.press(tea.KeyDown, tea.KeyEnter)
	d.shows("! Site: fill in this field")
	d.fill(keyEndpoint, "https://x.example.com/")
	d.fill(keyProject, "KAN\n")
	d.press(tea.KeyEnter)
	d.shows("Token: ")
	d.fill(keyEmail, "me@example.com")
	d.fill(keyToken, "wrong-secret")
	d.press(tea.KeyEnter)
	d.shows("bad token")
	if strings.Contains(d.m.View().Content, "wrong-secret") || env() != "" {
		t.Errorf("the token is on the screen, or a wrong one was saved: %q", env())
	}
	d.fill(keyToken, "top-secret")
	d.press(tea.KeyEnter)
	if want := "JIRA_API_TOKEN=top-secret\nJIRA_EMAIL=me@example.com\nJIRA_PROJECT=KAN\nJIRA_SITE=https://x.example.com\n"; env() != want {
		t.Errorf(".env = %q, want %q", env(), want)
	}
	if text, err := os.ReadFile(filepath.Join(repo, ".env")); err != nil || string(text) != own {
		t.Errorf("the application's .env = %q, %v", text, err)
	}
	if text, err := os.ReadFile(filepath.Join(repo, ".gitignore")); err != nil || string(text) != "/"+project.Dir+"/\n" {
		t.Errorf(".gitignore = %q, %v", text, err)
	}

	// Going back finds the token in the file.
	d.press(tea.KeyEsc)
	d.shows("already in the file", "me@example.com")
	d.press(tea.KeyDown, tea.KeyEnter)

	// States: take the review role away, see it demanded, give it back.
	d.shows("Step 2 of 7: States", "Por hacer", "Otra", project.RoleStart.String())
	d.press(tea.KeyDown, tea.KeyRight, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("needs a state", project.RoleReview.String())
	d.press(tea.KeyUp, tea.KeyUp, tea.KeyUp, tea.KeyLeft, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)

	fakeOpenCode(t, `case "$*" in
*'--model b/two'*) echo '{"install":"pnpm install","checks":"pnpm test"}' ;;
*) exit 1 ;;
esac`)
	d.shows("Step 3 of 7: Agent", "gentle-orchestrator", "the one gentle-ai or OpenCode set")
	d.fill(keyModel, "two")
	d.fill(keyAtOnce, "0")
	d.press(tea.KeyEnter)
	d.shows("write a number from 1")
	d.fill(keyAtOnce, "3")
	d.press(tea.KeyEnter)
	d.shows("Step 4 of 7: Repositories", "staging", "> Continue")
	d.press(tea.KeyEnter)

	// Nothing is asked of an agent until the person says so.
	d.shows("Step 5 of 7: Work", "manual", "staging", "Suggest with AI")
	d.button("Suggest with AI")
	d.shows("What the agent suggests", "pnpm install", "pnpm test")
	d.press(tea.KeyEsc)
	d.shows("Step 5 of 7: Work")
	if d.m.(model).form.value(keyChecks) != "" || d.m.(model).form.value(keyInstall) != "" {
		t.Fatal("rejected commands were applied")
	}
	d.key("ctrl+a")
	d.press(tea.KeyEnter)
	d.shows("pnpm install", "pnpm test")
	d.fill(keyChecks, "make test")
	d.press(tea.KeyEsc, tea.KeyEnter)
	d.shows("Step 5 of 7: Work", "make test")
	d.shows("I answer everything")
	d.hides("Expert")
	d.pick(keyQuestions, "Review first")
	d.fill(keyExpert, "Nadie")
	d.fill(keyChecks, "make test")
	d.press(tea.KeyEnter)
	d.shows("nobody named Nadie")
	d.fill(keyExpert, "Willian Cueva")
	d.fill(keyBranch, "nope")
	d.press(tea.KeyEnter)
	d.shows("origin/nope")
	d.fill(keyBranch, "staging")
	d.fill(keyInstall, "npm ci")
	d.fill(keyVariables, "SCHEMA_PATH=../back/schema.prisma")
	d.press(tea.KeyEnter)
	d.shows("project variables: SCHEMA_PATH", "full path")
	d.fill(keyVariables, `SCHEMA_PATH="/srv/the back/schema.prisma"`)
	d.press(tea.KeyEnter)

	// A person can go back and finds the answers there.
	d.shows("Step 6 of 7: Publish", "automatic", "owner/app")
	d.press(tea.KeyEsc)
	d.shows("make test")
	d.button("Continue")
	d.button("Continue")

	d.shows("Step 7 of 7: Hours")
	d.press(tea.KeyRight)
	d.fill(keyFrom, "8")
	d.press(tea.KeyEnter)
	d.shows("schedule.from")
	if _, err := project.Load(repo); err == nil {
		t.Fatal("the project was saved before the last section")
	}
	d.fill(keyFrom, "09:00")
	d.press(tea.KeyEnter)
	d.key("x")
	d.shows("Setup complete", "off")
	d.press(tea.KeyEnter)
	d.shows("Start daemon")
	d.shows("Saved in "+project.Dir, "off", "https://x.example.com")

	got, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	want := project.Settings{
		Kind: "jira", Endpoint: "https://x.example.com", Project: "KAN", EnvFile: project.EnvPath(repo), TokenVar: "JIRA_API_TOKEN", UserVar: "JIRA_EMAIL",
		States: got.States, OnlyMine: true, ExcludeLabel: "manual", QueryFilter: "mine without manual",
		Expert: "Willian Cueva", QuestionMode: "review", Branch: "staging", Install: "npm ci", Checks: "make test",
		Variables:    map[string]string{"SCHEMA_PATH": "/srv/the back/schema.prisma"},
		Orchestrator: "gentle-orchestrator", Model: "b/two", AtOnce: 3,
		Publish: project.PublishAutomatic, CI: "github", CIRepository: "owner/app", CITokenCommand: "gh auth token",
		Comment:  "Published to {{ .branch }} in commit {{ .merge }}.",
		Schedule: &project.Schedule{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "09:00", To: "18:00"}, Port: got.Port,
	}
	if !reflect.DeepEqual(got, want) || got.Port == 0 || project.StateFor(got.States, project.RoleReview) != "En revisión" {
		t.Errorf("settings = %+v\nwant %+v", got, want)
	}
	if len(services.calls) != 0 {
		t.Errorf("setting up switched something: %q", services.calls)
	}
	for _, name := range []string{"project.json", "WORKFLOW.md"} {
		if text, err := os.ReadFile(filepath.Join(repo, project.Dir, name)); err != nil || strings.Contains(string(text), "top-secret") {
			t.Errorf("%s: %v, or it holds the token", name, err)
		}
	}
}

func savedProject(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := testRepository(t)
	s := firstSettings(t.Context(), repo)
	s.Kind, s.Endpoint, s.Project, s.EnvFile, s.TokenVar = "jira", "https://x.example.com", "KAN", "/srv/.env", "JIRA_TOKEN"
	s.States, s.Checks, s.Port = project.Suggest(testStates()), "make test", 7700
	s.Expert = "Willian Cueva"
	if err := project.Save(repo, s, nil); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestChangeAndSwitchAProject(t *testing.T) {
	repo := savedProject(t)
	services := &fakeServices{}
	opts := testOptions(t, repo, services)
	ci := ErrNoCI
	opts.CheckCI = func(context.Context, project.Settings) error { return ci }
	d := start(t, opts)
	d.shows(filepath.Base(repo), "off", "KAN on https://x.example.com", "any time")

	// Switching on shows what would start, and demands the CI.
	d.key("s")
	d.shows("no CI has run", "Confirm with")
	if f := d.m.(model).form; f.fields[f.at].key != keyConfirm {
		t.Errorf("the selected question is %q", f.fields[f.at].key)
	}
	d.press(tea.KeyEsc)
	ci = nil
	d.key("s")
	d.shows("KAN-1", "First issue")
	if len(services.calls) != 0 {
		t.Fatal("the project was switched on before it was confirmed")
	}
	d.press(tea.KeyEsc)
	d.key("s")
	d.press(tea.KeyEnter)
	d.shows("The project is on")

	// A change to the agent needs no restart, a change of the work does.
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.fill(keyModel, "a/")
	d.press(tea.KeyDown, tea.KeyEnter)
	d.shows("Saved.", "a/one")
	if got, _ := project.Load(repo); got.Model != "a/one" || !slices.Equal(services.calls, []string{"on"}) {
		t.Errorf("model = %q, calls %q", got.Model, services.calls)
	}
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.fill(keyChecks, "make check")
	d.press(tea.KeyEsc)
	if got, _ := project.Load(repo); got.Checks != "make test" {
		t.Error("leaving a section without saving changed it")
	}
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("make test")
	d.fill(keyChecks, "make check")
	d.fill(keyFilter, "sprint")
	d.press(tea.KeyEnter)
	d.shows("started again")
	if got, _ := project.Load(repo); got.Checks != "make check" || got.QueryFilter != "mine without manual and sprint" || !slices.Equal(services.calls, []string{"on", "on"}) {
		t.Errorf("settings = %+v, calls %q", got, services.calls)
	}

	// A project that is on stays on the list.
	d.press(tea.KeyEsc)
	d.key("x")
	d.shows("Switch the project off")
	d.press(tea.KeyEnter)
	d.key("s")
	d.shows("The project is off")
	d.press(tea.KeyEsc)
	d.key("x")
	d.shows("No projects yet")
	d.key("a")
	d.enter(repo)
	d.press(tea.KeyEnter)
	d.shows("KAN on https://x.example.com")
	if list, _ := project.List(); !slices.Equal(list, []string{repo}) {
		t.Errorf("list = %q", list)
	}
}

// A project that is on gets a new token without any other change.
func TestReplaceTheToken(t *testing.T) {
	repo := savedProject(t)
	s, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.EnvFile, s.QueryFilter = project.EnvPath(repo), "mine without manual"
	if err := errors.Join(os.WriteFile(s.EnvFile, []byte("JIRA_TOKEN=me@example.com:old\n"), 0o600), project.Save(repo, s, nil)); err != nil {
		t.Fatal(err)
	}
	services := &fakeServices{status: service.Status{On: true, Running: true}}
	d := start(t, testOptions(t, repo, services))
	d.press(tea.KeyEnter, tea.KeyDown, tea.KeyEnter)
	d.shows("Saved.")
	if len(services.calls) != 0 {
		t.Errorf("nothing changed, calls %q", services.calls)
	}

	d.press(tea.KeyEnter)
	d.fill(keyEmail, "me@example.com")
	d.press(tea.KeyEnter)
	d.shows("clear Email")
	d.fill(keyEmail, "")
	d.fill(keyToken, "me@example.com:new")
	d.press(tea.KeyEnter)
	d.shows("started again")
	d.press(tea.KeyEnter)
	d.fill(keyToken, "wrong")
	d.press(tea.KeyEnter)
	d.shows("bad token")
	d.press(tea.KeyEsc)
	if text, _ := os.ReadFile(s.EnvFile); string(text) != "JIRA_TOKEN=me@example.com:new\nJIRA_PROJECT=KAN\nJIRA_SITE=https://x.example.com\n" || !slices.Equal(services.calls, []string{"on"}) {
		t.Errorf(".env = %q, calls %q", text, services.calls)
	}
}

// A variable with the account and the token keeps the account.
func TestReplaceTheTokenOfAnAccount(t *testing.T) {
	repo := savedProject(t)
	s, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.EnvFile = project.EnvPath(repo)
	if err := errors.Join(os.WriteFile(s.EnvFile, []byte("JIRA_TOKEN=me@example.com:old\n"), 0o600), project.Save(repo, s, nil)); err != nil {
		t.Fatal(err)
	}
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.press(tea.KeyEnter)
	d.fill(keyToken, "new")
	d.press(tea.KeyEnter)
	d.shows("Saved.")
	if text, _ := os.ReadFile(s.EnvFile); string(text) != "JIRA_TOKEN=me@example.com:new\nJIRA_PROJECT=KAN\nJIRA_SITE=https://x.example.com\n" {
		t.Errorf(".env = %q", text)
	}
}

// A project set up when the token was kept elsewhere takes its variables to its
// own folder as soon as it is opened, and the old file stays as it was.
func TestOpeningMovesTheVariables(t *testing.T) {
	const old = "DB_PASSWORD=x\nJIRA_API_TOKEN='top secret'\nJIRA_EMAIL=me@example.com\nJIRA_SITE=https://hand.example.com\n"
	const moved = "JIRA_API_TOKEN='top secret'\nJIRA_EMAIL=me@example.com\nJIRA_PROJECT=KAN\nJIRA_SITE=https://x.example.com\n"
	for name, on := range map[string]bool{"off": false, "on": true} {
		t.Run(name, func(t *testing.T) {
			repo := savedProject(t)
			s, err := project.Load(repo)
			if err != nil {
				t.Fatal(err)
			}
			s.EnvFile, s.TokenVar, s.UserVar = filepath.Join(repo, ".env"), "JIRA_API_TOKEN", "JIRA_EMAIL"
			if err := errors.Join(os.WriteFile(s.EnvFile, []byte(old), 0o600), project.Save(repo, s, nil)); err != nil {
				t.Fatal(err)
			}
			services := &fakeServices{status: service.Status{On: on, Running: on}}
			d := start(t, testOptions(t, repo, services))
			d.shows(project.EnvPath(repo), "JIRA_API_TOKEN, JIRA_EMAIL, JIRA_SITE in")

			want := s
			want.EnvFile = project.EnvPath(repo)
			if got, err := project.Load(repo); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("settings = %+v, %v\nwant %+v", got, err, want)
			}
			workflow, err := os.ReadFile(project.WorkflowPath(repo))
			if err != nil || !strings.Contains(string(workflow), project.EnvPath(repo)) {
				t.Errorf("the workflow does not name the new file: %v", err)
			}
			if text, _ := os.ReadFile(project.EnvPath(repo)); string(text) != moved {
				t.Errorf("new file = %q, want %q", text, moved)
			}
			if info, err := os.Stat(project.EnvPath(repo)); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("new file: %v, %v", info, err)
			}
			if text, _ := os.ReadFile(s.EnvFile); string(text) != old {
				t.Errorf("old file = %q", text)
			}
			if restarted := slices.Equal(services.calls, []string{"on"}); restarted != on {
				t.Errorf("calls = %q", services.calls)
			}

			// The next time there is nothing to move.
			d = start(t, testOptions(t, repo, services))
			if strings.Contains(d.m.View().Content, "moved") || len(services.calls) > 1 {
				t.Errorf("moved again, calls %q", services.calls)
			}
		})
	}
}

// A project whose variables cannot be moved still opens, unchanged.
func TestOpeningWithoutMoving(t *testing.T) {
	repo := savedProject(t)
	s, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.EnvFile = t.TempDir() // a folder cannot be read as a file
	if err := project.Save(repo, s, nil); err != nil {
		t.Fatal(err)
	}
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.shows("could not be moved", "Board")
	if got, _ := project.Load(repo); got.EnvFile != s.EnvFile {
		t.Errorf("env file = %q", got.EnvFile)
	}
}

// Each tracker has its own variable, and only some ask for an account.
func TestBoardQuestionsFollowTheTracker(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	d := start(t, testOptions(t, testRepository(t), &fakeServices{}))
	d.button("Advanced options")
	d.fill(keyKind, "jira")
	d.shows("Email", "JIRA_API_TOKEN", "\x1b]8;;https://jira.example.com/tokens", "Create your jira token here")
	d.press(tea.KeyLeft)
	d.shows("CLICKUP_API_TOKEN", "\x1b]8;;https://click.example.com/tokens")
	if strings.Contains(d.m.View().Content, "Email") {
		t.Error("ClickUp has no use for an email")
	}
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown)
	d.shows("> Token")
	d.fill(keyTokenVar, "MINE")
	d.fill(keyKind, "jira")
	d.shows("jira", "MINE")
}

func TestStatesKeepTheirUse(t *testing.T) {
	t.Parallel()

	known := []project.StateRole{{Name: "por hacer", Role: project.RoleDone}, {Name: "Gone", Role: project.RoleReview}}
	got := withRoles(testStates(), known)
	if got[0] != (project.StateRole{Name: "Por hacer", Role: project.RoleDone}) || got[1].Role != project.RoleNone {
		t.Errorf("roles = %+v", got)
	}
	if got := withRoles(testStates(), nil); got[0].Role != project.RoleStart {
		t.Errorf("suggested roles = %+v", got)
	}
}

func TestUpdateFromTheInterface(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	opts := testOptions(t, "", &fakeServices{})
	opts.Newer = func(context.Context) (string, error) { return "0.2.0", nil }
	refused := errors.New("no permission")
	opts.Update = func(_ context.Context, version string) error {
		if version != "0.2.0" {
			t.Errorf("version = %q", version)
		}
		return refused
	}
	d := start(t, opts)
	d.shows("Version 0.2.0 is available")
	d.key("u")
	d.shows("no permission")
	refused = nil
	d.key("u")
	if m := d.m.(model); m.updated != "0.2.0" || !d.quit {
		t.Errorf("updated = %q, quit %v", m.updated, d.quit)
	}
}

func TestRowState(t *testing.T) {
	t.Parallel()

	sunday := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	on := service.Status{On: true, Running: true}
	hours := project.Settings{Schedule: &project.Schedule{Days: []string{"mon"}, From: "08:00", To: "18:00", Timezone: "UTC"}}
	for want, r := range map[string]row{
		"off":                                   {},
		"on":                                    {status: on},
		"starting":                              {status: service.Status{On: true}},
		"cannot start: bad token":               {status: service.Status{On: true, Problem: "bad token"}},
		"on, outside its hours until Mon 08:00": {status: on, settings: hours},
		"error: gone":                           {err: errors.New("gone")},
	} {
		if got, _ := r.state(sunday); got != want {
			t.Errorf("state = %q, want %q", got, want)
		}
	}
}

func TestLongBoardScrolls(t *testing.T) {
	t.Parallel()

	m := newModel(t.Context(), Options{})
	m.screen, m.busy = screenStates, ""
	for _, letter := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		m.draft.States = append(m.draft.States, project.StateRole{Name: "State " + string(letter)})
	}
	d := &driver{t: t, m: m}
	d.send(tea.WindowSizeMsg{Width: 200, Height: 20})
	d.press(tea.KeyUp, tea.KeyUp, tea.KeyUp)
	d.shows("State Z")
	if lines := strings.Count(d.m.View().Content, "\n") + 1; lines > 20 {
		t.Errorf("screen has %d lines in a terminal of 20", lines)
	}
}
func TestWizardFeedback(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := testRepository(t)
	mustWriteEnv(t, repo, "JIRA_PROJECT=KAN\nJIRA_SITE=https://x.example.com\nJIRA_API_TOKEN=secret\n")
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.shows("KAN", "https://x.example.com", "Continue", "Back")
	d.press(tea.KeyDown, tea.KeyEnter, tea.KeyUp, tea.KeyUp, tea.KeyEnter, tea.KeyDown, tea.KeyEnter)
	d.shows("Search", "a/one", "b/two")
	d.key("two")
	d.press(tea.KeyEnter)
	d.shows("b/two")
	fakeOpenCode(t, "exit 1")
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("Step 4 of 7: Repositories")
	d.press(tea.KeyEnter)
	d.button("Suggest with AI")
	d.shows("no suggestion", "Try again")
	for m := d.m.(model); m.form.fields[m.form.at].key != "sprint"; m = d.m.(model) {
		d.press(tea.KeyUp)
	}
	d.press(tea.KeyEnter)
	d.shows("Active sprint")
	d.press(tea.KeyEsc)
	d.fill(keyChecks, "make test")
	d.fill(keyFilter, "openSprints()")
	d.press(tea.KeyEnter)
	if d.m.(model).draft.ExtraFilter != "sprint in openSprints()" {
		t.Fatal(d.m.View().Content)
	}
}

type scopedServices map[string]service.Status

func (s scopedServices) Status(_ context.Context, repo string) (service.Status, error) {
	return s[repo], nil
}
func (s scopedServices) On(_ context.Context, repo string) (string, error) {
	s[repo] = service.Status{On: true, Running: true}
	return "", nil
}
func (s scopedServices) Off(_ context.Context, repo string) error { delete(s, repo); return nil }

func TestDaemonActionOnlyTargetsOpenProject(t *testing.T) {
	repo := savedProject(t)
	other := testRepository(t)
	running := service.Status{On: true, Running: true}
	services := scopedServices{other: running}
	opts := testOptions(t, repo, &fakeServices{})
	opts.Services = services
	d := start(t, opts)
	d.press(tea.KeyUp, tea.KeyEnter)
	d.shows("First issue")
	if services[repo].On {
		t.Fatal("started before confirmation")
	}
	d.press(tea.KeyEnter)
	if services[repo] != running || services[other] != running {
		t.Fatal(services)
	}
	d.press(tea.KeyEnter)
	if services[repo].On || services[other] != running {
		t.Fatal(services)
	}
}

// A project of one repository without CI is published after its checks.
func TestPublishWithoutCI(t *testing.T) {
	repo := savedProject(t)
	opts := testOptions(t, repo, &fakeServices{})
	opts.CheckCI = func(context.Context, project.Settings) error { return ErrNoCI }
	d := start(t, opts)
	d.key("s")
	d.fill(keyConfirm, "only")
	d.hides("CI repository")
	d.button("Save")
	d.shows("Saved.", "Checks of "+filepath.Base(repo))
	if got, err := project.Load(repo); err != nil || !got.ChecksOnly || got.CIRepository != "owner/app" {
		t.Errorf("settings = %+v, %v", got, err)
	}
	d.key("s")
	d.shows("KAN-1")
}

func TestDeliveryGuide(t *testing.T) {
	repo := savedProject(t)
	opts := testOptions(t, repo, &fakeServices{})
	opts.CheckCI = func(context.Context, project.Settings) error { return ErrNoCI }
	d := start(t, opts)
	d.key("s") // opens the Publish section, for the CI
	d.shows("Delivery guide")
	d.fill(keyGuide, "Follow docs/delivery.md")
	d.button("Save")
	if got, err := project.Load(repo); err != nil || got.DeliveryGuide != "Follow docs/delivery.md" {
		t.Errorf("settings = %+v, %v", got, err)
	}
}
