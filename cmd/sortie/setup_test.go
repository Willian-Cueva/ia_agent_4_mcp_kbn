package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/setup"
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

func setupPlan(endpoint string) setup.Plan {
	return setup.Plan{
		Kind: "jira", Endpoint: endpoint, Project: "KAN", Token: "me@example.com:top-secret", QueryFilter: "assignee = currentUser()",
		States: []setup.StateRole{
			{Name: "Por hacer", Role: setup.RoleStart}, {Name: "En curso", Role: setup.RoleWorking}, {Name: "En revisión", Role: setup.RoleReview},
			{Name: "Bloqueado", Role: setup.RoleQuestion}, {Name: "Publicada", Role: setup.RolePublished}, {Name: "Hecha", Role: setup.RoleDone},
		},
		Expert: "Willian Cueva", Repository: "/srv/app", Branch: "staging", Checks: "make test", Comment: "Done: {{ .merge }}",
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

func TestSetupWritesAValidWorkflow(t *testing.T) {
	clearTrackerEnv(t)
	path := filepath.Join(t.TempDir(), "WORKFLOW.md")
	plan := setupPlan(setupBoard(t).URL)
	plan.Token = `"me@example.com:top-secret"`
	plan.Checks = `for f in *.sh; do sh "$f"; done`

	envFile, err := writeSetup(plan, path, true)
	if err != nil {
		t.Fatalf("writeSetup: %v", err)
	}
	info, err := os.Stat(envFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("env file = %v, %v, want mode 0600", info, err)
	}
	text, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(text), "top-secret") {
		t.Fatalf("workflow = %v\n%s", err, text)
	}

	t.Setenv("SORTIE_ENV_FILE", envFile)
	for _, args := range [][]string{{"validate", path}, {"setup", "--check", path}} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 0 || stderr.Len() > 0 {
			t.Errorf("sortie %v = %d, %s", args, code, stderr.String())
		}
	}

	if entries := config.DotEnvEntries(); !slices.Contains(entries, tokenVariable+"="+plan.Token) {
		t.Error("the saved token does not read back as typed")
	}
	if _, _, settings, err := loadForSetup(path); err != nil || !slices.Equal(settings.Commands, []string{plan.Checks}) {
		t.Errorf("publish.commands = %q, %v, want %q", settings.Commands, err, plan.Checks)
	}

	misspelled := filepath.Join(t.TempDir(), "WORKFLOW.md")
	broken := strings.NewReplacer(`["Hecha"]`, `["Echa"]`, `state: "Bloqueado"`, `state: "Bloqeado"`, `target_state: "Publicada"`, `target_state: "Publicda"`).Replace(string(text))
	if err := os.WriteFile(misspelled, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"setup", "--check", misspelled}, &stdout, &stderr)
	for _, want := range []string{`tracker.terminal_states: the board has no state "Echa"`, `questions.state: the board has no state "Bloqeado"`, `publish.target_state: the board has no state "Publicda"`, "Publicada"} {
		if code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("check = %d, %q, want 1 and %q", code, stderr.String(), want)
		}
	}
}

func TestSetupNeverOverwrites(t *testing.T) {
	clearTrackerEnv(t)
	path := filepath.Join(t.TempDir(), "WORKFLOW.md")
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan := setupPlan("https://x.example.com")
	if _, err := writeSetup(plan, path, true); err == nil {
		t.Error("writeSetup over a workflow = nil error")
	}
	if text, _ := os.ReadFile(path); string(text) != "mine" {
		t.Errorf("workflow = %q", text)
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".config/sortie/*")); len(left) > 0 {
		t.Errorf("a failed write left %q", left)
	}

	// Another project's or an older token is not replaced either.
	fresh := filepath.Join(t.TempDir(), "WORKFLOW.md")
	envFile, err := writeSetup(plan, fresh, true)
	if err != nil {
		t.Fatal(err)
	}
	plan.Token = "me@example.com:other"
	second := filepath.Join(t.TempDir(), "WORKFLOW.md")
	if _, err := writeSetup(plan, second, true); err == nil {
		t.Error("writeSetup over another token = nil error")
	}
	if text, _ := os.ReadFile(envFile); !strings.Contains(string(text), "top-secret") {
		t.Error("the saved token changed")
	}
	if _, err := os.Stat(second); err == nil {
		t.Error("a workflow was written without its token")
	}
}

func TestSetupRejectsAnUnusablePlan(t *testing.T) {
	clearTrackerEnv(t)
	path := filepath.Join(t.TempDir(), "WORKFLOW.md")
	plan := setupPlan("https://x.example.com")
	plan.Comment = "no commit named"
	if _, err := writeSetup(plan, path, true); err == nil || !strings.Contains(err.Error(), "publish.comment") {
		t.Errorf("writeSetup = %v, want a publish.comment error", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("an unusable workflow was written")
	}
}

func TestSetupCommand(t *testing.T) {
	clearTrackerEnv(t)
	existing := filepath.Join(t.TempDir(), "WORKFLOW.md")
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"help", []string{"setup", "-h"}, 0, "sortie setup [flags] [workflow-path]"},
		{"existing workflow", []string{"setup", existing}, 1, "already exists"},
		{"no terminal", []string{"setup", existing + ".new"}, 1, "needs a terminal"},
		{"tracker without a board", []string{"setup", "--check", writePublishWorkflow(t, "")}, 1, "cannot list its states"},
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
}
