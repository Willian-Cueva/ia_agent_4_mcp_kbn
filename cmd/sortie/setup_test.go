package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/project"
)

func setupBoard(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("setup wrote to the tracker: %s %s", r.Method, r.URL)
		}
		if strings.HasSuffix(r.URL.Path, "/user/assignable/search") {
			io.WriteString(w, `[{"accountId":"w","displayName":"Willian Cueva"}]`) //nolint:errcheck // test helper
			return
		}
		io.WriteString(w, `[{"statuses":[{"name":"Por hacer"},{"name":"En curso"},{"name":"En revisión"},{"name":"Bloqueado"},{"name":"Publicada"},{"name":"Hecha"}]}]`) //nolint:errcheck // test helper
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setupProject(t *testing.T, endpoint, token string) project.Settings {
	t.Helper()
	envFile := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envFile, []byte("JIRA_TOKEN="+token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return project.Settings{
		Kind: "jira", Endpoint: endpoint, Project: "KAN", EnvFile: envFile, TokenVar: "JIRA_TOKEN", QueryFilter: "assignee = currentUser()",
		States: []project.StateRole{
			{Name: "Por hacer", Role: project.RoleStart}, {Name: "En curso", Role: project.RoleWorking}, {Name: "En revisión", Role: project.RoleReview},
			{Name: "Bloqueado", Role: project.RoleQuestion}, {Name: "Publicada", Role: project.RolePublished}, {Name: "Hecha", Role: project.RoleDone},
		},
		Expert: "Willian Cueva", Branch: "staging", Checks: `for f in *.sh; do sh "$f"; done`, AtOnce: 2, Port: 7700,
		Publish: project.PublishCommand, Comment: "Done: {{ .merge }}",
	}
}

func clearTrackerEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "SORTIE_") {
			t.Setenv(name, "")
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
}

func TestInterfaceWritesAValidWorkflow(t *testing.T) {
	clearTrackerEnv(t)
	repo := t.TempDir()
	s := setupProject(t, setupBoard(t).URL, `"me@example.com:top-secret"`)

	tracker, err := connectProject(s)
	if err != nil {
		t.Fatalf("connectProject: %v", err)
	}
	if states, err := tracker.(domain.BoardReader).FetchBoardStates(t.Context()); err != nil || len(states) != len(s.States) {
		t.Errorf("states = %v, %v", states, err)
	}

	if err := project.Save(repo, s, checkRendered); err != nil {
		t.Fatalf("Save: %v", err)
	}
	path := project.WorkflowPath(repo)
	text, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(text), "top-secret") {
		t.Fatalf("workflow = %v\n%s", err, text)
	}

	// The commands find the workflow of the project they are run in.
	t.Chdir(repo)
	for _, args := range [][]string{{"validate"}, {"ui", "--check"}, {"setup", "--check", path}} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 0 || stderr.Len() > 0 {
			t.Errorf("sortie %v = %d, %s", args, code, stderr.String())
		}
	}
	if _, _, settings, err := loadForSetup(path); err != nil || !slices.Equal(settings.Repositories[0].Commands, []string{s.Checks}) {
		t.Errorf("publish.commands = %v, %v, want %q", settings.Repositories, err, s.Checks)
	}

	misspelled := filepath.Join(t.TempDir(), "WORKFLOW.md")
	broken := strings.NewReplacer(`["Hecha"]`, `["Echa"]`, `state: "Bloqueado"`, `state: "Bloqeado"`, `target_state: "Publicada"`, `target_state: "Publicda"`).Replace(string(text))
	if err := os.WriteFile(misspelled, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"ui", "--check", misspelled}, &stdout, &stderr)
	for _, want := range []string{`tracker.terminal_states: the board has no state "Echa"`, `questions.state: the board has no state "Bloqeado"`, `publish.target_state: the board has no state "Publicda"`, "Publicada"} {
		if code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("check = %d, %q, want 1 and %q", code, stderr.String(), want)
		}
	}
}

func TestInterfaceWritesAValidWorkflowForSeveralRepositories(t *testing.T) {
	clearTrackerEnv(t)
	repo := t.TempDir()
	s := setupProject(t, "https://x.example.com", "me@example.com:x")
	s.Branch, s.Checks, s.Publish, s.CI = "", "", project.PublishAutomatic, "github"
	s.States = slices.DeleteFunc(s.States, func(state project.StateRole) bool { return state.Role == project.RolePublished })
	s.Repositories = []project.Repository{
		{Source: filepath.Join(repo, "web"), Use: project.UseEdit, Branch: "staging", Install: "npm ci", Checks: "npm test", CIRepository: "o/web"},
		{Source: filepath.Join(repo, "docs"), Use: project.UseRead, Branch: "main"},
		{Source: filepath.Join(repo, "old"), Use: project.UseNone},
		{Source: filepath.Join(repo, "group", "api"), Use: project.UseEdit, Branch: "main", Checks: "make test", CIRepository: "o/api"},
	}
	if err := project.Save(repo, s, checkRendered); err != nil {
		t.Fatal(err)
	}
	_, _, settings, err := loadForSetup(project.WorkflowPath(repo))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range settings.Repositories {
		got = append(got, fmt.Sprintf("%s %s %v %s/%s %q", r.Path, r.Branch, r.ReadOnly, r.Owner, r.Repo, r.Commands))
	}
	if want := []string{`web staging false o/web ["npm ci" "npm test"]`, `docs main true / []`, `group/api main false o/api ["make test"]`}; !slices.Equal(got, want) {
		t.Errorf("repositories = %q, want %q", got, want)
	}

	s.Repositories[3].CIRepository = ""
	if err := project.Save(repo, s, checkRendered); err == nil || !strings.Contains(err.Error(), "group/api") {
		t.Errorf("Save without a CI repository = %v", err)
	}
}

func TestInterfaceRejectsUnusableSettings(t *testing.T) {
	clearTrackerEnv(t)
	repo := t.TempDir()
	s := setupProject(t, "https://x.example.com", "me@example.com:x")
	s.Comment = "no commit named"
	if err := project.Save(repo, s, checkRendered); err == nil || !strings.Contains(err.Error(), "publish.comment") {
		t.Errorf("Save = %v, want publish.comment error", err)
	}
	if _, err := os.Stat(project.WorkflowPath(repo)); err == nil {
		t.Error("an unusable workflow was written")
	}

	s.TokenVar = "ABSENT"
	if _, err := connectProject(s); err == nil || !strings.Contains(err.Error(), "ABSENT") {
		t.Errorf("connectProject without the variable = %v", err)
	}
	s.Credential = "me@example.com:typed"
	if _, err := connectProject(s); err != nil {
		t.Errorf("connectProject with a typed token = %v", err)
	}
	s.CIRepository = "app"
	if err := checkProjectCI(t.Context(), s); err == nil || !strings.Contains(err.Error(), "owner/name") {
		t.Errorf("checkProjectCI = %v", err)
	}
}

func TestInterfaceCommand(t *testing.T) {
	clearTrackerEnv(t)
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"help", []string{"ui", "-h"}, 0, "sortie ui [folder]"},
		{"earlier name", []string{"setup", "-h"}, 0, "sortie ui [folder]"},
		{"no terminal", []string{"ui"}, 1, "needs a terminal"},
		{"tracker without a board", []string{"ui", "--check", writePublishWorkflow(t, "")}, 1, "cannot list its states"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tt.args, &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tt.code || !strings.Contains(output, tt.want) {
				t.Errorf("exit = %d, output = %q, want %d and %q", code, output, tt.code, tt.want)
			}
		})
	}
	if opensInterface(nil, &bytes.Buffer{}) {
		t.Error("sortie alone opens the interface without a terminal")
	}
}
