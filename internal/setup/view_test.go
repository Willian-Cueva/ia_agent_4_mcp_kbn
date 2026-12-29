package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/project"
	"github.com/sortie-ai/sortie/internal/service"
	"github.com/sortie-ai/sortie/internal/waittest"
)

var sequence = regexp.MustCompile("\x1b\\[[0-9;:]*m|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)")

func plain(text string) string { return sequence.ReplaceAllString(text, "") }

// text is the screen without styles.
func (d *driver) text() string { return plain(d.m.View().Content) }

func (d *driver) hides(parts ...string) {
	d.t.Helper()
	for _, part := range parts {
		if text := d.text(); strings.Contains(text, part) {
			d.t.Fatalf("screen has %q:\n%s", part, text)
		}
	}
}

// Every screen fits the terminal, and the selected line and the buttons stay
// in sight, whatever its size.
func TestScreensFitTheTerminal(t *testing.T) {
	repo := savedProject(t)
	s, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.Checks = strings.Repeat("pnpm run a-long-command && ", 12) + "true"
	base := newModel(t.Context(), testOptions(t, repo, &fakeServices{}))
	base.busy, base.repo, base.saved, base.stored, base.draft = "", repo, true, s, s
	base.rows = []row{{repo: repo, settings: s, status: service.Status{On: true, Running: true}}, {repo: "/srv/other", err: errors.New("gone")}}
	base.list = []project.Repository{{Source: repo, Use: project.UseEdit, Branch: "staging", Checks: s.Checks}, {Source: "/srv/a/very/long/path/to/another/repository", Use: project.UseEdit}}
	base.advice = Advice{Branch: "staging", Install: "npm ci", Checks: s.Checks, Reason: "Because.", CI: strings.Repeat("- run: x\n", 40)}
	base.advised = screenWork
	for i := range 12 {
		base.rows[0].questions = append(base.rows[0].questions, question(fmt.Sprintf("KAN-%d", i), []string{waitsForApproval, waitsForOwner, waitsForExpert}[i%3], strings.Repeat("a long question ", 40)))
		base.work.Running = append(base.work.Running, Work{Issue: fmt.Sprintf("KAN-%d", i), Title: strings.Repeat("title ", 20), Status: "Running"})
	}
	base.question, base.action, base.editor = base.rows[0].questions[0], actionApprove, newEditor(strings.Repeat("a long question ", 40))
	for i := range 20 {
		base.ready = append(base.ready, domain.Issue{Identifier: fmt.Sprintf("KAN-%d", i), Title: strings.Repeat("title ", 6)})
	}

	for i, state := range base.draft.States {
		base.draft.States[i].Name = state.Name + strings.Repeat(" long", 8)
	}

	for _, size := range [][2]int{{40, 20}, {60, 20}, {80, 24}, {84, 22}, {120, 40}, {200, 60}} {
		for s := screenHome; s <= screenRelated; s++ {
			m := base
			m.screen, m.width, m.height = s, size[0], size[1]
			if s == screenFolder || s >= screenBoard && s != screenStates && s != screenRepositories {
				m.form.fields = m.fields(s)
				m.form.open = true
			}
			stops := 1
			switch {
			case s == screenHome:
				stops = len(m.rows) + 1
			case s == screenProject:
				stops = atDaemon + 1
			case s >= screenBoard || s == screenFolder:
				stops = 12
			}
			d := &driver{t: t, m: m}
			for range stops {
				text := d.text()
				lines := strings.Split(text, "\n")
				if len(lines) > size[1] {
					t.Fatalf("screen %d has %d lines in a terminal of %v:\n%s", s, len(lines), size, text)
				}
				for _, line := range lines {
					if lipgloss.Width(line) > size[0] {
						t.Fatalf("screen %d is wider than %v:\n%s", s, size, text)
					}
				}
				if s != screenStart && s != screenQuestion && s != screenWrite && s != screenIssues && s != screenComplete && s != screenAdvice && !strings.Contains(text, "> ") {
					t.Fatalf("screen %d hides what is selected at %v:\n%s", s, size, text)
				}
				for _, button := range d.m.(model).buttons() {
					if !strings.Contains(text, button) {
						t.Fatalf("screen %d hides %q at %v:\n%s", s, button, size, text)
					}
				}
				d.press(tea.KeyDown)
			}
		}
	}
}

func TestTheMenuFitsTheTerminal(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	d := start(t, testOptions(t, testRepository(t), &fakeServices{}))
	d.send(tea.WindowSizeMsg{Width: 120, Height: 40})
	d.shows("Sections", "Step 1 of 7: Board")
	for _, part := range []string{"▸ Board", "○ States", "○ Hours"} {
		if !strings.Contains(d.text(), part) {
			t.Errorf("menu lacks %q:\n%s", part, d.text())
		}
	}
	d.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	d.hides("Sections")
	if !strings.Contains(d.text(), "▸ Board  ○ States") {
		t.Errorf("no menu in one line:\n%s", d.text())
	}
	d.send(tea.WindowSizeMsg{Width: 40, Height: 24})
	if !strings.Contains(d.text(), "▸ ○ ○ ○ ○ ○ ○  Board") {
		t.Errorf("no short menu:\n%s", d.text())
	}

	// A section that was answered keeps its mark when the person goes back.
	m := d.m.(model)
	m.reached, m.screen = screenAgent, screenStates
	if marks := strings.Join(m.menu(), " "); !strings.Contains(plain(marks), "✓ Board ▸ States ○ Agent") {
		t.Errorf("menu = %s", plain(marks))
	}
}

func TestProblemNextToItsQuestion(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	d := start(t, testOptions(t, testRepository(t), &fakeServices{}))
	d.shows("Site *", "Project *", "Token *", "* required", "YOUR BOARD", "ACCESS")
	d.button("Continue")
	lines := strings.Split(d.text(), "\n")
	at := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "> Site *") })
	if at < 0 || !strings.Contains(lines[at+1], "! Site: fill in this field") {
		t.Fatalf("the problem is not next to the question it selects:\n%s", d.text())
	}
	if strings.Count(d.text(), "fill in this field") != 1 {
		t.Errorf("the problem is shown twice:\n%s", d.text())
	}
	// A problem of a question that is folded unfolds it.
	d.fill(keyTokenVar, "")
	m := d.m.(model)
	m.form.open = false
	m.form.set(keyEndpoint, "https://x.example.com")
	m.form.set(keyProject, "KAN")
	d.m = m
	d.button("Continue")
	d.shows("> Token variable *")
}

func TestQuestionsThatDependOnAnother(t *testing.T) {
	repo := savedProject(t)
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("CI repository", "Advanced options: CI token command, Comment, Failure comment")
	d.hides("Published to")
	d.press(tea.KeyRight)
	d.hides("CI repository", "CI token command")
	d.button("Advanced options")
	d.shows("Published to", "Hide advanced options")
	d.press(tea.KeyEsc)

	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("Working hours")
	d.hides("Days", "Time zone")
	d.press(tea.KeyRight)
	d.shows("Days", "Time zone")
}

func TestHelp(t *testing.T) {
	repo := savedProject(t)
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.key("?")
	d.shows("KEYS", "SYMBOLS", "other key closes")
	d.send(tea.WindowSizeMsg{Width: 60, Height: 20})
	d.hides("Needs your attention")
	for range 20 {
		d.press(tea.KeyDown)
	}
	d.shows("Needs your attention")
	d.send(tea.WindowSizeMsg{})
	d.key("s")
	d.shows("Start daemon")
	if d.m.(model).screen != screenProject {
		t.Error("the key that closes the help did something else")
	}

	// In a text, ? is a letter.
	d.press(tea.KeyEnter, tea.KeyDown)
	d.key("?")
	if got := d.m.(model).form.value(keyEndpoint); got != "https://x.example.com?" {
		t.Errorf("site = %q", got)
	}
	d.press(tea.KeyF1)
	d.shows("KEYS")
	d.enter("lost")
	d.press(tea.KeyEsc)
	if got := d.m.(model).form.value(keyEndpoint); got != "https://x.example.com?" || d.m.(model).screen != screenBoard {
		t.Errorf("site = %q after the help", got)
	}
}

// openWork opens the Work section of a saved project.
func openWork(t *testing.T) (repo string, d *driver) {
	t.Helper()
	repo = savedProject(t)
	d = start(t, testOptions(t, repo, &fakeServices{}))
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	d.shows("Suggest with AI")
	return repo, d
}

func TestCancelTheSuggestion(t *testing.T) {
	_, d := openWork(t)
	fakeOpenCode(t, `echo '{"install":"late","checks":"late"}'`)
	// The command is held back, as if the agent were still working.
	next, pending := d.m.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	d.m = next
	d.shows("An agent is reading", "0:00 of at most 5:00", "Esc cancel")
	d.hides("[ Save ]")
	d.key("x")
	d.shows("An agent is reading")

	m := d.m.(model)
	m.since = time.Now().Add(-75 * time.Second)
	d.m = m
	d.shows("1:15")

	d.press(tea.KeyEsc)
	d.shows("Canceled", "Install", "make test")
	// The answer of the canceled agent arrives late, in the middle of another wait.
	next, other := d.m.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	d.m = next
	d.run(pending)
	d.shows("An agent is reading")
	d.run(other)
	d.shows("What the agent suggests", "late")
}

func TestCancelStopsTheAgent(t *testing.T) {
	repo := testRepository(t)
	started := filepath.Join(t.TempDir(), "started")
	fakeOpenCode(t, "echo $$ > '"+started+"'; exec sleep 600")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := advise(ctx, repo, "", "github", "")
		done <- err
	}()
	pid := waittest.PIDFile(t, started)
	cancel()
	if err := waittest.Receive(t, done, "the canceled agent"); err == nil {
		t.Error("a canceled agent gave an answer")
	}
	waittest.ProcessGone(t, pid)
}

func TestCompareTheSuggestion(t *testing.T) {
	repo, d := openWork(t)
	fakeOpenCode(t, `echo '{"install":"npm ci","checks":"make test","ci":"on: push","reason":"It uses npm."}'`)
	d.button("Suggest with AI")
	d.shows("It uses npm.", "(empty)", "npm ci", "the same", "nothing: your answer stays", "on: push", "Use it and create the CI file")
	d.press(tea.KeyLeft, tea.KeyEnter) // Keep mine
	d.shows("Your answers were kept")
	if got := d.m.(model).form.value(keyInstall); got != "" {
		t.Errorf("install = %q", got)
	}

	d.button("Suggest with AI")
	d.press(tea.KeyEnter)
	if f := d.m.(model).form; f.value(keyInstall) != "npm ci" || f.value(keyBranch) != "staging" {
		t.Errorf("answers = %+v", f.fields)
	}
	if regular(filepath.Join(repo, ciFile)) {
		t.Error("the CI file was created unasked")
	}
	if got, _ := project.Load(repo); got.Install != "" {
		t.Error("accepting the suggestion saved it")
	}

	// Publish asks how a push is confirmed, so the draft gets the answer.
	fakeOpenCode(t, `echo '{"confirm":"checks","ci":"on: push"}'`)
	d.button("Suggest with AI")
	d.shows("CONFIRM WITH", confirmChecks)
	d.press(tea.KeyEnter)
	if !d.m.(model).draft.ChecksOnly {
		t.Error("the accepted answer is not in the draft")
	}
	d.button("Suggest with AI")
	d.press(tea.KeyRight, tea.KeyEnter)
	if d.m.(model).draft.ChecksOnly {
		t.Error("a new CI file is not waited for")
	}
	if text, err := os.ReadFile(filepath.Join(repo, ciFile)); err != nil || string(text) != "on: push\n" {
		t.Errorf("CI = %q, %v", text, err)
	}
}

func TestAddAProjectFromTheButton(t *testing.T) {
	savedProject(t)
	d := start(t, testOptions(t, "", &fakeServices{}))
	d.shows("○ off", "KAN on https://x.example.com")
	d.press(tea.KeyDown, tea.KeyEnter)
	d.shows("Add a project", "Folder *")
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	if d.m.(model).screen != screenHome {
		t.Error("Back did not go back")
	}
}

func TestSuggestTheDeliveryGuide(t *testing.T) {
	repo := savedProject(t)
	commitFiles(t, repo, map[string]string{"team/entrega.md": "Tell QA in Spanish.", "main.go": "source code"})
	if err := os.WriteFile(filepath.Join(repo, "private.md"), []byte("not in Git"), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(t.TempDir(), "seen")
	t.Setenv("SEEN", seen)
	fakeOpenCode(t, `printf '%s\n' "$@" "$OPENCODE_CONFIG_CONTENT" > "$SEEN"
printf '%s\n' '{"guide":"En español,\npara QA.","reason":"From team/entrega.md."}'`)
	opts := testOptions(t, repo, &fakeServices{})
	opts.CheckCI = func(context.Context, project.Settings) error { return ErrNoCI }
	d := start(t, opts)
	d.key("s")
	d.fill(keyGuide, "Be brief")

	d.button("Suggest a guide with AI")
	d.shows("What the agent suggests", "From team/entrega.md.", "DELIVERY GUIDE", "Be brief", "En español, para QA.")
	d.hides("SHARED BRANCH", "INSTALL", "CHECKS")
	d.press(tea.KeyEsc)
	if got := d.m.(model).form.value(keyGuide); got != "Be brief" {
		t.Errorf("after keeping mine: guide = %q", got)
	}
	d.button("Suggest a guide with AI")
	d.press(tea.KeyEnter)
	d.shows("The suggestion is filled in")
	if got, _ := project.Load(repo); got.DeliveryGuide != "" {
		t.Error("accepting the suggestion saved it")
	}
	d.button("Save")
	if got, err := project.Load(repo); err != nil || got.DeliveryGuide != "En español, para QA." {
		t.Errorf("guide = %q, %v", got.DeliveryGuide, err)
	}

	text, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Tell QA in Spanish.", "Be brief", `"permission":{"*":"deny"}`} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the agent did not get %q", want)
		}
	}
	for _, private := range []string{"not in Git", "source code"} {
		if strings.Contains(string(text), private) {
			t.Errorf("the agent got %q", private)
		}
	}
}
