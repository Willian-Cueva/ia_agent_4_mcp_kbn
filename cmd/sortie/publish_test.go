package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePublishWorkflow(t *testing.T, publish string) string {
	t.Helper()
	dir := t.TempDir()
	issues := filepath.Join(dir, "issues.json")
	if err := os.WriteFile(issues, []byte(`[{"id":"1","identifier":"PROJ-1","title":"t","state":"To Do"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "WORKFLOW.md")
	content := "---\ntracker:\n  kind: file\n  active_states: [To Do]\n  handoff_state: Approval\n  terminal_states: [Done]\nfile:\n  path: " + issues +
		"\nagent:\n  kind: mock\n" + publish + "---\nwork\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPublishCommand(t *testing.T) {
	const block = "publish:\n  branch: staging\n  target_state: Review\n  commands: [make test]\n"
	valid := writePublishWorkflow(t, block)
	closes := writePublishWorkflow(t, strings.Replace(block, "Review", "Done", 1))

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantOutput string
	}{
		{"help", []string{"publish", "--help"}, 0, "Running this command is the approval"},
		{"no issue", []string{"publish"}, 1, "name the issue"},
		{"no block", []string{"publish", "PROJ-1", writePublishWorkflow(t, "")}, 1, "publish: block is missing"},
		{"issue not approved", []string{"publish", "PROJ-1", valid}, 1, `PROJ-1 is not in "Approval"`},
		{"terminal target", []string{"publish", "PROJ-1", closes}, 1, "terminal state"},
		{"validate accepts the block", []string{"validate", valid}, 0, ""},
		{"validate rejects the block", []string{"validate", closes}, 1, "publish.target_state"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tt.args, &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tt.wantCode || !strings.Contains(output, tt.wantOutput) {
				t.Errorf("exit = %d, output = %q, want %d and %q", code, output, tt.wantCode, tt.wantOutput)
			}
		})
	}
}
