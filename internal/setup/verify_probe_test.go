package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/project"
)

func mustWriteEnv(t *testing.T, repo, text string) string {
	t.Helper()
	p := project.EnvPath(repo)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
	return p
}
func envHash(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVerifyS1PrefillVariants(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Run("only site", func(t *testing.T) {
		repo := testRepository(t)
		mustWriteEnv(t, repo, "JIRA_SITE=https://only.example.com\nJIRA_API_TOKEN=x\n")
		d := start(t, testOptions(t, repo, &fakeServices{}))
		d.shows("https://only.example.com")
	})
	t.Run("only project", func(t *testing.T) {
		repo := testRepository(t)
		mustWriteEnv(t, repo, "JIRA_PROJECT=ONLYPROJ\nJIRA_API_TOKEN=x\n")
		d := start(t, testOptions(t, repo, &fakeServices{}))
		d.shows("ONLYPROJ")
	})
	t.Run("process env not read", func(t *testing.T) {
		t.Setenv("JIRA_SITE", "https://envsentinel.example.com")
		t.Setenv("JIRA_PROJECT", "ENVSENTINEL")
		repo := testRepository(t)
		mustWriteEnv(t, repo, "JIRA_API_TOKEN=x\n")
		d := start(t, testOptions(t, repo, &fakeServices{}))
		if strings.Contains(d.m.View().Content, "envsentinel") || strings.Contains(d.m.View().Content, "ENVSENTINEL") {
			t.Fatal("process env prefilled, want .env file only:\n" + d.m.View().Content)
		}
	})
}

func TestVerifyS1ReservedTokenVarBlocksWrite(t *testing.T) {
	for _, reserved := range []string{"JIRA_SITE", "JIRA_PROJECT"} {
		t.Run(reserved, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			repo := testRepository(t)
			file := mustWriteEnv(t, repo, "DB_PASSWORD=x\n")
			before := envHash(t, file)
			d := start(t, testOptions(t, repo, &fakeServices{}))
			d.fill(keyTokenVar, reserved)
			d.fill(keyEndpoint, "https://x.example.com/")
			d.fill(keyProject, "KAN")
			d.fill(keyToken, "secret")
			d.press(tea.KeyEnter)
			d.shows("reserved board variable: " + reserved)
			if after := envHash(t, file); after != before {
				t.Errorf(".env changed on rejected submit:\n%q", after)
			}
			if m := d.m.(model); m.screen != screenBoard {
				t.Errorf("advanced past Board on reserved var, screen=%v", m.screen)
			}
		})
	}
}

func TestVerifyS1WrongTokenLeavesFileUnchanged(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := testRepository(t)
	file := mustWriteEnv(t, repo, "JIRA_API_TOKEN=old\nJIRA_SITE=https://old.example.com\nJIRA_PROJECT=OLD\n")
	before := envHash(t, file)
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.fill(keyToken, "wrong")
	d.press(tea.KeyEnter)
	d.shows("bad token")
	if after := envHash(t, file); after != before {
		t.Errorf(".env changed after bad token:\n%q", after)
	}
}

func TestVerifyS1SavedPrecedenceOverwritesHandEdit(t *testing.T) {
	repo := savedProject(t)
	s, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.EnvFile = project.EnvPath(repo)
	if err := errors.Join(os.WriteFile(s.EnvFile, []byte("JIRA_TOKEN=me@example.com:old\nJIRA_SITE=https://hand.example.com\nJIRA_PROJECT=HAND\n"), 0o600), project.Save(repo, s, nil)); err != nil {
		t.Fatal(err)
	}
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.press(tea.KeyEnter)            // Board
	d.shows("https://x.example.com") // stored values, not HAND/hand
	for range 6 {
		d.press(tea.KeyDown)
	} // to Save
	d.press(tea.KeyEnter) // save unchanged
	d.shows("Saved.")
	text, _ := os.ReadFile(s.EnvFile)
	if !strings.Contains(string(text), "JIRA_SITE=https://x.example.com") || !strings.Contains(string(text), "JIRA_PROJECT=KAN") {
		t.Errorf("saved precedence not written back: %q", text)
	}
}

func TestVerifyS2PickerNoMatchAndCancel(t *testing.T) {
	repo := savedProject(t)
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyEnter) // Agent
	d.press(tea.KeyDown)                            // Model field
	before := d.m.(model).form.value(keyModel)
	d.press(tea.KeyEnter) // picker
	if d.m.(model).picker == nil {
		t.Fatal("picker did not open")
	}
	d.key("zzz")
	d.shows("No matches")
	d.press(tea.KeyEnter) // no-op
	if d.m.(model).picker == nil {
		t.Fatal("enter on no-match closed picker")
	}
	if got := d.m.(model).form.value(keyModel); got != before {
		t.Fatalf("no-match enter changed value %q -> %q", before, got)
	}
	d.press(tea.KeyEsc) // cancel
	if d.m.(model).picker != nil {
		t.Fatal("esc did not cancel picker")
	}
	if got := d.m.(model).form.value(keyModel); got != before {
		t.Fatalf("esc changed value %q -> %q", before, got)
	}
	// positive: search selects
	d.press(tea.KeyEnter)
	d.key("two")
	d.press(tea.KeyEnter)
	if got := d.m.(model).form.value(keyModel); got != "b/two" {
		t.Fatalf("picker search select = %q, want b/two", got)
	}
}

func TestVerifyS2BackLabelActsAsEsc(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := testRepository(t)
	mustWriteEnv(t, repo, "DB_PASSWORD=x\n")
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.shows("Continue", "Back")
	d.fill(keyTokenVar, "JIRA_API_TOKEN") // lands on last field
	d.press(tea.KeyDown)                  // Continue
	d.press(tea.KeyDown)                  // Back
	if m := d.m.(model); m.navigation != 2 {
		t.Fatalf("navigation=%d want 2 (Back)", m.navigation)
	}
	d.press(tea.KeyEnter)
	if m := d.m.(model); m.screen != screenHome {
		t.Fatalf("Back from new Board screen=%v want home", m.screen)
	}
}

func TestVerifyS3AdviceFailureHint(t *testing.T) {
	repo := testRepository(t)
	m := newModel(context.Background(), testOptions(t, repo, &fakeServices{}))
	m.screen, m.busy = screenWork, "An agent is reading how the repository is built. It can take some minutes..."
	d := &driver{t: t, m: m}
	d.send(resultMsg{err: errors.New("boom")})
	prob := d.m.(model).problem
	if !strings.Contains(prob, "boom") || !strings.Contains(prob, "(Ctrl+A to retry the proposal)") {
		t.Fatalf("problem=%q", prob)
	}
	m2 := newModel(context.Background(), testOptions(t, repo, &fakeServices{}))
	m2.screen, m2.busy = screenHours, "Saving..."
	d2 := &driver{t: t, m: m2}
	d2.send(resultMsg{err: errors.New("boom")})
	if strings.Contains(d2.m.(model).problem, "Ctrl+A") {
		t.Fatalf("non-advice failure got retry hint: %q", d2.m.(model).problem)
	}
}

func TestVerifyS3SprintAnyClearsPreset(t *testing.T) {
	repo := savedProject(t)
	s, err := project.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.EnvFile = project.EnvPath(repo)
	s.ExtraFilter = "sprint in openSprints()"
	if err := errors.Join(os.WriteFile(s.EnvFile, []byte("JIRA_TOKEN=x\n"), 0o600), project.Save(repo, s, nil)); err != nil {
		t.Fatal(err)
	}
	d := start(t, testOptions(t, repo, &fakeServices{}))
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter) // Work (index 4)
	d.shows("Active sprint")
	d.press(tea.KeyDown, tea.KeyDown, tea.KeyDown) // expert, only-mine, exclude -> sprint
	if got := d.m.(model).form.value("sprint"); got != "Active sprint" {
		t.Fatalf("sprint=%q want Active sprint; view:\n%s", got, d.m.View().Content)
	}
	d.press(tea.KeyEnter)            // picker
	d.press(tea.KeyUp, tea.KeyEnter) // Any sprint
	if got := d.m.(model).form.value("sprint"); got != "Any sprint" {
		t.Fatalf("sprint after pick=%q", got)
	}
	// Continue: down to last field, down to Continue, enter
	for range 6 {
		d.press(tea.KeyDown)
	}
	if m := d.m.(model); m.navigation != 1 {
		t.Fatalf("navigation=%d want 1 Continue; view:\n%s", m.navigation, d.m.View().Content)
	}
	d.press(tea.KeyEnter)
	d.shows("Saved.")
	got, _ := project.Load(repo)
	if got.ExtraFilter != "" {
		t.Fatalf("ExtraFilter=%q want cleared", got.ExtraFilter)
	}
}

func TestVerifyS4CompleteKeys(t *testing.T) {
	m := newModel(context.Background(), Options{})
	m.busy, m.screen, m.repo = "", screenComplete, "/tmp/repo"
	d := &driver{t: t, m: m}
	d.shows("Setup complete", "Daemon off")
	d.key("x")
	if d.m.(model).screen != screenComplete {
		t.Fatal("x left completion screen")
	}
	d.press(tea.KeyEnter)
	if mm := d.m.(model); mm.screen != screenProject || !strings.Contains(mm.notice, "Saved in") {
		t.Fatalf("enter: screen=%v notice=%q", mm.screen, mm.notice)
	}
	m3 := newModel(context.Background(), Options{})
	m3.busy, m3.screen, m3.repo = "", screenComplete, "/tmp/repo"
	d3 := &driver{t: t, m: m3}
	d3.press(tea.KeyEsc)
	if !d3.quit {
		t.Fatal("esc on completion did not quit")
	}
}

func TestVerifyProjectViewAlignment(t *testing.T) {
	s := project.Settings{
		Kind: "jira", Endpoint: "https://x.example.com", Project: "KAN", EnvFile: "/tmp/.env", TokenVar: "JIRA_TOKEN",
		States: project.Suggest(testStates()), Branch: "staging", Checks: "make check", Model: "b/two", AtOnce: 2,
		Publish: project.PublishAutomatic, CIRepository: "owner/app",
	}
	m := model{screen: screenProject, repo: "/tmp/repo", stored: s, at: 0, rows: []row{{repo: "/tmp/repo"}}}
	body, _ := m.projectView()
	for line := range strings.SplitSeq(body, "\n") {
		if strings.Contains(line, "Agent") && !strings.Contains(line, "at once") {
			t.Errorf("Agent row does not show agent values: %q", line)
		}
		if strings.Contains(line, "Work") && !strings.Contains(line, "checks:") {
			t.Errorf("Work row does not show work values: %q", line)
		}
	}
}
