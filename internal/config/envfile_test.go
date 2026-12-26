package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeEnvFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadEnvVar(t *testing.T) {
	t.Parallel()

	path := writeEnvFile(t, "\ufeffFIRST=1\r\n"+`# a comment
not an assignment
export JIRA_TOKEN = "me@example.com:a=b#c" # mine
SINGLE='x y'
PLAIN=abc#def # note
EMPTY=
TWICE=old
TWICE=new
exported=yes
`)
	for name, want := range map[string]string{
		"FIRST": "1", "JIRA_TOKEN": "me@example.com:a=b#c", "SINGLE": "x y", "PLAIN": "abc#def", "EMPTY": "", "TWICE": "new", "exported": "yes",
	} {
		if got, found, err := ReadEnvVar(path, name); got != want || !found || err != nil {
			t.Errorf("ReadEnvVar(%s) = %q, %v, %v, want %q", name, got, found, err, want)
		}
	}
	if names, err := EnvVarNames(path); err != nil || strings.Join(names, " ") != "FIRST JIRA_TOKEN SINGLE PLAIN TWICE exported" {
		t.Errorf("EnvVarNames = %q, %v", names, err)
	}
	if _, found, err := ReadEnvVar(path, "JIRA"); found || err != nil {
		t.Errorf("ReadEnvVar of an absent name = %v, %v", found, err)
	}
	if _, _, err := ReadEnvVar(path+".none", "FIRST"); err == nil {
		t.Error("ReadEnvVar of an absent file = nil error")
	}
}

func TestTrackerEnvFile(t *testing.T) {
	path := writeEnvFile(t, "MY_JIRA=from-file\nBLANK=\n")
	t.Setenv("MY_JIRA", "from-environment")
	t.Setenv("ONLY_ENVIRONMENT", "fallback")
	t.Setenv("BLANK", "")

	tests := []struct {
		name, key, file, want, problem string
	}{
		{"the file wins", "$MY_JIRA", path, "from-file", ""},
		{"part of a value", "me:${MY_JIRA}", path, "me:from-file", ""},
		{"environment as fallback", "$ONLY_ENVIRONMENT", path, "fallback", ""},
		{"no file", "$MY_JIRA", "", "from-environment", ""},
		{"blank", "$BLANK", path, "", "no value for BLANK"},
		{"absent file", "$MY_JIRA", path + ".none", "", "no such file"},
		{"relative", "$MY_JIRA", ".env", "", "absolute path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker := map[string]any{"kind": "jira", "api_key": tt.key}
			if tt.file != "" {
				tracker["env_file"] = tt.file
			}
			cfg, err := NewServiceConfig(map[string]any{"tracker": tracker})
			if tt.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tt.problem) || !strings.Contains(err.Error(), "tracker.env_file") || strings.Contains(err.Error(), "from-file") {
					t.Fatalf("error = %v, want tracker.env_file and %q", err, tt.problem)
				}
				return
			}
			if err != nil || cfg.Tracker.APIKey != tt.want {
				t.Errorf("api key = %q, %v, want %q", cfg.Tracker.APIKey, err, tt.want)
			}
		})
	}

	t.Run("an override needs no file", func(t *testing.T) {
		t.Setenv("SORTIE_TRACKER_API_KEY", "override")
		cfg, err := NewServiceConfig(map[string]any{"tracker": map[string]any{"kind": "jira", "api_key": "$MY_JIRA", "env_file": path + ".none"}})
		if err != nil || cfg.Tracker.APIKey != "override" {
			t.Errorf("api key = %q, %v", cfg.Tracker.APIKey, err)
		}
	})
}

func TestSetEnvVars(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), ".env")
	if err := SetEnvVars(path, map[string]string{"JIRA_API_TOKEN": "a=b", "JIRA_EMAIL": "me@example.com"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("new file: %v, %v", info, err)
	}

	// What else the file holds stays, and so do its permissions.
	before := "# app\r\nDB=x # note\r\nexport TOKEN=old\r\nLAST=1"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // the permissions a project gave its file
		t.Fatal(err)
	}
	if err := SetEnvVars(path, map[string]string{"TOKEN": "new #1", "MORE": "it's"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if want := "# app\r\nDB=x # note\r\nexport TOKEN='new #1'\r\nLAST=1\r\nMORE=\"it's\"\r\n"; err != nil || string(got) != want {
		t.Errorf("file = %q, %v\nwant   %q", got, err, want)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("changed file: %v, %v", info, err)
	}
	for name, want := range map[string]string{"TOKEN": "new #1", "MORE": "it's", "DB": "x"} {
		if value, _, err := ReadEnvVar(path, name); err != nil || value != want {
			t.Errorf("%s = %q, %v", name, value, err)
		}
	}

	link := filepath.Join(t.TempDir(), ".env")
	if err := os.Symlink("missing", link); err != nil {
		t.Fatal(err)
	}
	if err := SetEnvVars(link, map[string]string{"TOKEN": "x"}); err == nil {
		t.Error("a link to a missing file was replaced")
	}

	for name, value := range map[string]string{"NOT A NAME": "x", "QUOTES": `'top" secret`, "LINES": "top\nsecret"} {
		if err := SetEnvVars(path, map[string]string{name: value}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("SetEnvVars(%q) = %v", name, err)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(got) {
		t.Errorf("a refused value changed the file: %q", after)
	}
}
