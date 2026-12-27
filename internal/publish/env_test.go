package publish

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The hooks of the repository and the checks see the configured variables:
// a pre-commit hook may need a file that is not next to the worktree.
func TestPublish_Env(t *testing.T) {
	s := newScene(t, `test "$SCHEMA_PATH" = "/srv/my schema" && test "$SORTIE_ISSUE_IDENTIFIER" = PROJ-1`)
	t.Setenv("SCHEMA_PATH", "/from/the/shell")
	log := filepath.Join(t.TempDir(), "log")
	for _, name := range []string{"pre-commit", "commit-msg", "post-merge", "pre-push"} {
		script := "#!/bin/sh\necho \"" + name + " $SCHEMA_PATH\" >> '" + log + "'\ntest \"$SCHEMA_PATH\" = '/srv/my schema'\n"
		if err := os.WriteFile(filepath.Join(s.repo, ".git", "hooks", name), []byte(script), 0o700); err != nil { //nolint:gosec // a hook must be executable
			t.Fatal(err)
		}
	}

	s.wantUntouched(s.publisher.Publish(t.Context(), "PROJ-1"), "could not be committed")

	s.publisher.Config.Env = map[string]string{"SCHEMA_PATH": "/srv/my schema"}
	if err := s.publisher.Publish(t.Context(), "PROJ-1"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	text, err := os.ReadFile(log) //nolint:gosec // written by this test
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pre-commit", "commit-msg", "post-merge", "pre-push"} {
		if !strings.Contains(string(text), name+" /srv/my schema\n") {
			t.Errorf("%s did not get the variable:\n%s", name, text)
		}
	}
}

func TestParseConfig_Env(t *testing.T) {
	parse := func(env any) (Config, error) {
		return ParseConfig(map[string]any{"branch": "staging", "target_state": "Review", "commands": []any{"make test"}, "env": env}, testStates)
	}
	if cfg, err := parse(map[string]any{"A_1": "x=$y"}); err != nil || cfg.Env["A_1"] != "x=$y" {
		t.Errorf("env = %v, %v", cfg.Env, err)
	}
	for name, env := range map[string]any{
		"not a map": "A=1", "not text": map[string]any{"A": 1}, "bad name": map[string]any{"A B": "1"},
		"Git's own": map[string]any{"GIT_DIR": "/x"}, "Sortie's own": map[string]any{"SORTIE_ISSUE_ID": "1"},
	} {
		if _, err := parse(env); err == nil || !strings.Contains(err.Error(), "publish.env") {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}
