package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOwnerAndName(t *testing.T) {
	t.Parallel()

	for remote, want := range map[string]string{
		"git@github.com:owner/app.git":      "owner/app",
		"https://github.com/owner/app":      "owner/app",
		"ssh://git@host:22/group/owner/app": "owner/app",
		"app":                               "",
	} {
		if got := ownerAndName(remote); got != want {
			t.Errorf("ownerAndName(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestProposedVariable(t *testing.T) {
	t.Parallel()

	for want, names := range map[string][]string{
		"JIRA_API_KEY":   {"API_TOKEN_KEY", "JIRA_PROJECT_KEY", "JIRA_API_KEY"},
		"JIRA_API_TOKEN": {"DB_PASSWORD", "API_TOKEN", "JIRA_URL"}, // never a variable that is for something else
	} {
		if got := proposedVariable(names, "jira"); got != want {
			t.Errorf("proposedVariable(%q) = %q, want %q", names, got, want)
		}
	}
}

func TestKeepOutOfGit(t *testing.T) {
	t.Parallel()

	repo, other := testRepository(t), testRepository(t)
	path := filepath.Join(repo, ".env")
	for range 2 {
		if err := keepOutOfGit(t.Context(), repo, path); err != nil {
			t.Fatal(err)
		}
	}
	if text, err := os.ReadFile(filepath.Join(repo, ".gitignore")); err != nil || string(text) != "/.env\n" {
		t.Errorf(".gitignore = %q, %v", text, err)
	}
	if err := keepOutOfGit(t.Context(), repo, filepath.Join(t.TempDir(), ".env")); err != nil {
		t.Errorf("a file outside of Git: %v", err)
	}
	if err := keepOutOfGit(t.Context(), repo, filepath.Join(other, ".env")); err == nil {
		t.Error("a file another repository would commit was accepted")
	}

	tracked := filepath.Join(repo, "tracked.env")
	if err := os.WriteFile(tracked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := git(t.Context(), repo, "add", "tracked.env"); err != nil {
		t.Fatal(err)
	}
	if err := keepOutOfGit(t.Context(), repo, tracked); err == nil || !strings.Contains(err.Error(), "Git") {
		t.Errorf("a tracked file: %v", err)
	}
}

func fakeOpenCode(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // a program of the test
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestOpenCodeLists(t *testing.T) {
	fakeOpenCode(t, `if [ "$1" = models ]; then echo a/one; echo; echo b/two; else
echo '[{"id":"build","mode":"primary"},{"id":"title","mode":"primary","hidden":true},{"id":"helper","mode":"subagent"},{"id":"both","mode":"all"}]'; fi`)
	orchestrators, models, err := openCodeLists(t.Context())
	if err != nil || !slices.Equal(orchestrators, []string{"build", "both"}) || !slices.Equal(models, []string{"a/one", "b/two"}) {
		t.Errorf("lists = %q, %q, %v", orchestrators, models, err)
	}
	fakeOpenCode(t, "echo broken >&2; exit 1")
	if _, _, err := openCodeLists(t.Context()); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("error = %v", err)
	}
}

// The agent must see how the repository is built and nothing private.
func TestAdvise(t *testing.T) {
	repo := testRepository(t)
	for name, text := range map[string]string{"package.json": `{"scripts":{"test":"vitest"}}`, ".env": "TOKEN=top-secret", "src.ts": "source code"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(".env", filepath.Join(repo, "Makefile")); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "add", "package.json", "src.ts", "Makefile").CombinedOutput(); err != nil { //nolint:gosec // fixed test arguments
		t.Fatalf("git add: %v %s", err, out)
	}
	seen := filepath.Join(t.TempDir(), "seen")
	t.Setenv("SEEN", seen)
	fakeOpenCode(t, `printf '%s\n' "$@" "$OPENCODE_CONFIG_CONTENT" > "$SEEN"
printf '%s\n' 'Here it is: {"branch":"staging","install":"npm ci","checks":"npm test\nnpm run lint","reason":"r","ci":"on: push"}'`)

	got, err := advise(t.Context(), repo, "a/one")
	if err != nil || got != (Advice{Branch: "staging", Install: "npm ci", Checks: "npm test && npm run lint", Reason: "r", CI: "on: push"}) {
		t.Errorf("advice = %+v, %v", got, err)
	}
	data, err := os.ReadFile(seen)
	text := string(data)
	for _, want := range []string{"vitest", "src.ts", "Branches on origin: staging", "a/one", `"permission":{"*":"deny"}`} {
		if err != nil || !strings.Contains(text, want) {
			t.Errorf("the agent did not get %q (%v)", want, err)
		}
	}
	for _, private := range []string{"top-secret", "source code"} {
		if strings.Contains(text, private) {
			t.Errorf("the agent got %q", private)
		}
	}
	if _, err := parseAdvice("I cannot help"); err == nil {
		t.Error("parseAdvice of prose = nil error")
	}

	if err := writeCI(repo, "on: push\n\n"); err != nil {
		t.Fatal(err)
	}
	if text, _ := os.ReadFile(filepath.Join(repo, ciFile)); string(text) != "on: push\n" {
		t.Errorf("ci = %q", text)
	}
	if err := writeCI(repo, "other"); err == nil {
		t.Error("writeCI replaced a file")
	}
}
