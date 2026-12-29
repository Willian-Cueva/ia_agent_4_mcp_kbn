package setup

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/project"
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

	repo := testRepository(t)
	path := project.EnvPath(repo)
	if err := keepOutOfGit(t.Context(), filepath.Join(repo, "open.env")); err == nil {
		t.Error("a file Git would commit was accepted")
	}
	if err := project.MakeDir(repo); err != nil {
		t.Fatal(err)
	}
	if err := keepOutOfGit(t.Context(), path); err != nil {
		t.Error(err)
	}

	tracked := filepath.Join(repo, "tracked.env")
	if err := os.WriteFile(tracked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := git(t.Context(), repo, "add", "tracked.env"); err != nil {
		t.Fatal(err)
	}
	if err := keepOutOfGit(t.Context(), tracked); err == nil || !strings.Contains(err.Error(), "Git") {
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
printf '%s\n' 'Here it is: {"branch":"staging","install":"npm ci","checks":"npm test\nnpm run lint","reason":"r","confirm":"checks","ci":"on: push"}'`)

	got, err := advise(t.Context(), repo, "develop", "github", "a/one")
	if err != nil || got != (Advice{Branch: "staging", Install: "npm ci", Checks: "npm test && npm run lint", Reason: "r", Confirm: "checks", CI: "on: push"}) {
		t.Errorf("advice = %+v, %v", got, err)
	}
	data, err := os.ReadFile(seen)
	text := string(data)
	for _, want := range []string{"vitest", "src.ts", "Branches on origin: staging", "chosen so far: develop", "a/one", `"permission":{"*":"deny"}`} {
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

	if advice, err := parseAdvice(`{"confirm":"whatever"}`); err != nil || advice.Confirm != "" {
		t.Errorf("an unknown answer = %+v, %v", advice, err)
	}

	if path, err := writeCI(repo, "on: push\n\n"); err != nil || path != ciFile {
		t.Fatal(path, err)
	}
	if text, _ := os.ReadFile(filepath.Join(repo, ciFile)); string(text) != "on: push\n" {
		t.Errorf("ci = %q", text)
	}
	if path, err := writeCI(repo, "other"); err != nil || path == ciFile {
		t.Errorf("beside another CI: %q, %v", path, err)
	}
	if _, err := writeCI(repo, "third"); err == nil {
		t.Error("writeCI replaced a file")
	}
	if text, _ := os.ReadFile(filepath.Join(repo, ciFile)); string(text) != "on: push\n" {
		t.Errorf("ci = %q", text)
	}
}

func commitFiles(t *testing.T, repo string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := git(t.Context(), repo, "add", "--", name); err != nil {
			t.Fatal(err)
		}
	}
}

// With more documents than fit, the agent first says which ones it needs.
func TestAdviseGuideChoosesAmongManyDocuments(t *testing.T) {
	api, web := testRepository(t), testRepository(t)
	files := map[string]string{"equipo/cómo entregar.md": "write for the shop owner"}
	for i := range 20 {
		files[fmt.Sprintf("docs/%d.md", i)] = "filler " + strings.Repeat("x", guideFileLimit)
	}
	commitFiles(t, api, files)
	commitFiles(t, web, map[string]string{"NOTES.md": "of the other repository"})
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(web, "link.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := git(t.Context(), web, "add", "link.md"); err != nil {
		t.Fatal(err)
	}

	seen := t.TempDir()
	t.Setenv("SEEN", seen)
	first, second := filepath.Base(api)+"/equipo/cómo entregar.md", filepath.Base(web)+"/NOTES.md"
	t.Setenv("ANSWER", `{"files":["`+first+`","`+second+`","../../etc/passwd"]}`)
	fakeOpenCode(t, `n=$(ls "$SEEN" | wc -l); printf '%s\n' "$@" > "$SEEN/$n"
if [ "$n" -eq 0 ]; then printf '%s\n' "$ANSWER"; else echo '{"guide":"For the owner."}'; fi`)

	got, err := adviseGuide(t.Context(), deliveryGuide, []string{api, web}, "", "")
	if err != nil || got.Guide != "For the owner." {
		t.Fatalf("advice = %+v, %v", got, err)
	}
	names, _ := os.ReadFile(filepath.Join(seen, "0"))
	if !strings.Contains(string(names), first) || !strings.Contains(string(names), second) || strings.Contains(string(names), "filler") {
		t.Errorf("the first question = %.600s", names)
	}
	texts, _ := os.ReadFile(filepath.Join(seen, "1"))
	if !strings.Contains(string(texts), "write for the shop owner") || !strings.Contains(string(texts), "of the other repository") {
		t.Errorf("the second question = %.600s", texts)
	}
	for _, unwanted := range []string{"filler", "root:", "top-secret"} {
		if strings.Contains(string(names)+string(texts), unwanted) {
			t.Errorf("the agent got %q", unwanted)
		}
	}

	fakeOpenCode(t, `echo '{"guide":" "}'`)
	if _, err := adviseGuide(t.Context(), deliveryGuide, []string{web}, "", ""); err == nil {
		t.Error("an empty guide was taken as a suggestion")
	}
}
