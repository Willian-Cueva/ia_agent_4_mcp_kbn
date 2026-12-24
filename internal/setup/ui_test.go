package setup

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/domain"
)

type driver struct {
	t *testing.T
	m tea.Model
}

// send delivers msg, then everything its commands answer with.
func (d *driver) send(msg tea.Msg) {
	d.t.Helper()
	var cmd tea.Cmd
	d.m, cmd = d.m.Update(msg)
	if cmd == nil {
		return
	}
	if next := cmd(); next != nil {
		if _, quit := next.(tea.QuitMsg); !quit {
			d.send(next)
		}
	}
}
func (d *driver) press(codes ...rune) {
	d.t.Helper()
	for _, code := range codes {
		d.send(tea.KeyPressMsg{Code: code})
	}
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
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil { //nolint:gosec // fixed test arguments
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func TestAssistant(t *testing.T) {
	t.Parallel()

	const token = "me@example.com:top-secret"
	board := fakeBoard{states: []domain.BoardState{
		{Name: "Por hacer", Category: domain.BoardWaiting}, {Name: "En revisión", Category: domain.BoardStarted},
		{Name: "Bloqueado", Category: domain.BoardWaiting}, {Name: "Publicada", Category: domain.BoardStarted},
		{Name: "Hecha", Category: domain.BoardDone}, {Name: "Otra", Category: domain.BoardStarted},
	}}
	var written Plan
	repository := testRepository(t)
	d := &driver{t: t, m: newModel(t.Context(), Options{
		Kind:     "jira",
		Endpoint: Setting{Value: "https://x.example.com", Source: "SORTIE_TRACKER_ENDPOINT"},
		Comment:  "Published {{ .merge }}",
		Connect: func(plan Plan) (domain.TrackerAdapter, error) {
			if plan.Token != token {
				return nil, errors.New("bad token")
			}
			return board, nil
		},
		Write: func(plan Plan) error { written = plan; return nil },
	})}

	// Connection: the endpoint comes from the environment and is not editable.
	d.shows("https://x.example.com", "SORTIE_TRACKER_ENDPOINT", "SORTIE_ENV_FILE")
	d.press(tea.KeyEnter)
	d.shows("Project: fill in this field")
	d.enter("KAN")
	d.press(tea.KeyDown)
	d.enter("wrong")
	d.press(tea.KeyEnter)
	d.shows("bad token", "*****")
	d.send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	d.enter(token + "\n")
	if strings.Contains(d.m.View().Content, "top-secret") {
		t.Fatal("the token is on the screen")
	}
	d.press(tea.KeyEnter)

	// States: take the review role away, see it demanded, give it back.
	d.shows("Por hacer", "Otra", RoleStart.String(), RolePublished.String())
	d.press(tea.KeyDown, tea.KeyRight)
	d.press(tea.KeyEnter)
	d.shows("needs a state", RoleReview.String())
	d.press(tea.KeyLeft, tea.KeyEnter)

	// Project details, each checked before the summary.
	d.enter("Nadie")
	d.press(tea.KeyDown)
	d.enter(repository)
	d.press(tea.KeyDown)
	d.enter("nope")
	d.press(tea.KeyDown)
	d.enter("make test")
	d.press(tea.KeyEnter)
	d.shows("nobody named Nadie")
	d.press(tea.KeyUp, tea.KeyUp, tea.KeyUp)
	d.send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	d.enter("Willian Cueva")
	d.press(tea.KeyEnter)
	d.shows("origin/nope")
	d.press(tea.KeyDown, tea.KeyDown)
	for range len("nope") {
		d.press(tea.KeyBackspace)
	}
	d.enter("staging")
	d.press(tea.KeyEnter)

	d.shows("Willian Cueva", "staging", "En revisión")
	if written.Project != "" {
		t.Fatal("the workflow was written before the summary was accepted")
	}
	d.press(tea.KeyEsc, tea.KeyEnter, tea.KeyEnter)
	if written.Project != "KAN" || written.QueryFilter != "mine" || written.Branch != "staging" || written.Repository != repository || !d.m.(model).done {
		t.Errorf("written = %+v, done = %v", written, d.m.(model).done)
	}
}

func TestAssistantOnlyMineCanBeTurnedOff(t *testing.T) {
	t.Parallel()

	m := newModel(t.Context(), Options{})
	m.board = fakeBoard{}
	m.states = []StateRole{{Name: "A", Role: RoleStart}}
	m.openDetails()
	for i, field := range m.form.fields {
		if field.key == keyOnlyMine {
			m.form.at = i
		}
	}
	d := &driver{t: t, m: m}
	d.press(tea.KeyRight)
	if got := d.m.(model).plan().QueryFilter; got != "" {
		t.Errorf("QueryFilter = %q, want empty", got)
	}
}

func TestAssistantReportsAFailedWriteAndCancels(t *testing.T) {
	t.Parallel()

	m := newModel(t.Context(), Options{Write: func(Plan) error { return errors.New("already exists") }})
	m.screen = screenSummary
	d := &driver{t: t, m: m}
	d.press(tea.KeyEnter)
	d.shows("already exists")
	d.send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if d.m.(model).done {
		t.Error("a cancelled assistant reports done")
	}
}

func TestLongBoardScrolls(t *testing.T) {
	t.Parallel()

	m := newModel(context.Background(), Options{})
	m.screen = screenStates
	for _, letter := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		m.states = append(m.states, StateRole{Name: "State " + string(letter)})
	}
	d := &driver{t: t, m: m}
	d.send(tea.WindowSizeMsg{Width: 60, Height: 20})
	d.press(tea.KeyUp)
	d.shows("State Z")
	if lines := strings.Count(d.m.View().Content, "\n") + 1; lines > 20 {
		t.Errorf("screen has %d lines in a terminal of 20", lines)
	}
}
