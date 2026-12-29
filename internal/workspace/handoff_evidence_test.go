package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func handoffEvidenceGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	// A throwaway fixture repository has no reason to sign its commits,
	// and signing makes the test depend on the developer's GPG agent and
	// on a usable TTY to enter the passphrase.
	cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func newHandoffEvidenceGitWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	handoffEvidenceGit(t, dir, "init")
	handoffEvidenceGit(t, dir, "config", "user.name", "Sortie Test")
	handoffEvidenceGit(t, dir, "config", "user.email", "sortie@example.test")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("initial\n"), 0o600); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	handoffEvidenceGit(t, dir, "add", "tracked.txt")
	handoffEvidenceGit(t, dir, "commit", "-m", "initial")
	return dir
}

func TestHandoffEvidenceBaselineNoChange(t *testing.T) {
	dir := newHandoffEvidenceGitWorkspace(t)
	baseline, err := CaptureHandoffEvidenceBaseline(context.Background(), dir)
	if err != nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline: %v", err)
	}

	change, err := CompareHandoffEvidenceBaseline(context.Background(), dir, baseline)
	if err != nil {
		t.Fatalf("CompareHandoffEvidenceBaseline: %v", err)
	}
	if change.CommitMoved || change.WorktreeChanged {
		t.Errorf("change = %+v, want no change", change)
	}
}

func TestHandoffEvidenceDetectsCommitMovement(t *testing.T) {
	dir := newHandoffEvidenceGitWorkspace(t)
	baseline, err := CaptureHandoffEvidenceBaseline(context.Background(), dir)
	if err != nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("committed\n"), 0o600); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	handoffEvidenceGit(t, dir, "add", "tracked.txt")
	handoffEvidenceGit(t, dir, "commit", "-m", "work")

	change, err := CompareHandoffEvidenceBaseline(context.Background(), dir, baseline)
	if err != nil {
		t.Fatalf("CompareHandoffEvidenceBaseline: %v", err)
	}
	if !change.CommitMoved {
		t.Errorf("change = %+v, want CommitMoved", change)
	}
	if change.WorktreeChanged {
		t.Errorf("change = %+v, clean tree should retain its clean-tree fingerprint", change)
	}
}

func TestHandoffEvidenceDetectsWorkingTreeChange(t *testing.T) {
	dir := newHandoffEvidenceGitWorkspace(t)
	baseline, err := CaptureHandoffEvidenceBaseline(context.Background(), dir)
	if err != nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("modified\n"), 0o600); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	change, err := CompareHandoffEvidenceBaseline(context.Background(), dir, baseline)
	if err != nil {
		t.Fatalf("CompareHandoffEvidenceBaseline: %v", err)
	}
	if !change.WorktreeChanged {
		t.Errorf("change = %+v, want WorktreeChanged", change)
	}
}

func TestHandoffEvidencePreexistingDirtyTreeNeedsFurtherChange(t *testing.T) {
	dir := newHandoffEvidenceGitWorkspace(t)
	path := filepath.Join(dir, "tracked.txt")
	if err := os.WriteFile(path, []byte("dirty before run\n"), 0o600); err != nil {
		t.Fatalf("write preexisting dirty file: %v", err)
	}
	baseline, err := CaptureHandoffEvidenceBaseline(context.Background(), dir)
	if err != nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline: %v", err)
	}

	unchanged, err := CompareHandoffEvidenceBaseline(context.Background(), dir, baseline)
	if err != nil {
		t.Fatalf("CompareHandoffEvidenceBaseline unchanged: %v", err)
	}
	if unchanged.CommitMoved || unchanged.WorktreeChanged {
		t.Errorf("unchanged dirty tree = %+v, want no run-local change", unchanged)
	}

	if err := os.WriteFile(path, []byte("dirty and changed during run\n"), 0o600); err != nil {
		t.Fatalf("update dirty file: %v", err)
	}
	changed, err := CompareHandoffEvidenceBaseline(context.Background(), dir, baseline)
	if err != nil {
		t.Fatalf("CompareHandoffEvidenceBaseline changed: %v", err)
	}
	if !changed.WorktreeChanged {
		t.Errorf("changed dirty tree = %+v, want WorktreeChanged", changed)
	}
}

func TestHandoffEvidenceDetectsUntrackedContentChange(t *testing.T) {
	dir := newHandoffEvidenceGitWorkspace(t)
	path := filepath.Join(dir, "untracked.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o600); err != nil {
		t.Fatalf("write untracked file: %v", err)
	}
	baseline, err := CaptureHandoffEvidenceBaseline(context.Background(), dir)
	if err != nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline: %v", err)
	}
	if err := os.WriteFile(path, []byte("after\n"), 0o600); err != nil {
		t.Fatalf("update untracked file: %v", err)
	}

	change, err := CompareHandoffEvidenceBaseline(context.Background(), dir, baseline)
	if err != nil {
		t.Fatalf("CompareHandoffEvidenceBaseline: %v", err)
	}
	if !change.WorktreeChanged {
		t.Errorf("change = %+v, want WorktreeChanged", change)
	}
}

func TestHandoffEvidenceExcludesSortieControlFiles(t *testing.T) {
	dir := newHandoffEvidenceGitWorkspace(t)
	baseline, err := CaptureHandoffEvidenceBaseline(context.Background(), dir)
	if err != nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".sortie"), 0o700); err != nil {
		t.Fatalf("create .sortie: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".sortie", "state.json"), []byte(`{"turn":1}`), 0o600); err != nil {
		t.Fatalf("write control file: %v", err)
	}

	change, err := CompareHandoffEvidenceBaseline(context.Background(), dir, baseline)
	if err != nil {
		t.Fatalf("CompareHandoffEvidenceBaseline: %v", err)
	}
	if change.CommitMoved || change.WorktreeChanged {
		t.Errorf("change = %+v, want .sortie control files excluded", change)
	}
}

func TestHandoffEvidenceNonGitWorkspace(t *testing.T) {
	dir := t.TempDir()
	_, err := CaptureHandoffEvidenceBaseline(context.Background(), dir)
	if !errors.Is(err, ErrNotGitWorkspace) {
		t.Fatalf("CaptureHandoffEvidenceBaseline error = %v, want ErrNotGitWorkspace", err)
	}
}

func TestCaptureHandoffEvidenceBaseline_LinkedWorkspaceRefused(t *testing.T) {
	target := newHandoffEvidenceGitWorkspace(t)
	link := filepath.Join(t.TempDir(), "workspace-link")
	mustSymlink(t, target, link)

	_, err := CaptureHandoffEvidenceBaseline(context.Background(), link)
	if err == nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline(%q) error = nil, want non-nil", link)
	}
	if errors.Is(err, ErrNotGitWorkspace) {
		t.Errorf("CaptureHandoffEvidenceBaseline(%q) error = %v, want a verification error rather than ErrNotGitWorkspace", link, err)
	}
}

func TestGitCommand_LinkedWorkspaceRefused(t *testing.T) {
	target := newHandoffEvidenceGitWorkspace(t)
	link := filepath.Join(t.TempDir(), "workspace-link")
	mustSymlink(t, target, link)

	cmd, err := GitCommand(context.Background(), link, "status")
	if err == nil {
		t.Fatalf("GitCommand(%q) error = nil, want non-nil", link)
	}
	if cmd != nil {
		t.Errorf("GitCommand(%q) cmd = %v, want nil", link, cmd)
	}
}

func TestGitCommand_DisablesFilesystemMonitorOnlyOnWindows(t *testing.T) {
	dir := t.TempDir()
	cmd, err := GitCommand(context.Background(), dir, "status")
	if err != nil {
		t.Fatalf("GitCommand: %v", err)
	}

	if cmd.Dir != dir {
		t.Errorf("Dir = %q, want %q", cmd.Dir, dir)
	}

	var wantArgs []string
	if runtime.GOOS == "windows" {
		wantArgs = []string{"git", "-c", "core.fsmonitor=false", "status"}
	} else {
		wantArgs = []string{"git", "status"}
	}
	if !slices.Equal(cmd.Args, wantArgs) {
		t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
	}
}

// TestHandoffEvidenceCoversEveryRepositoryInTheWorkspace covers a workspace
// that is a plain folder with one repository per project.
func TestHandoffEvidenceCoversEveryRepositoryInTheWorkspace(t *testing.T) {
	root := t.TempDir()
	web := filepath.Join(root, "group", "web")
	for _, dir := range []string{filepath.Join(root, "api"), web} {
		if err := os.MkdirAll(filepath.Dir(dir), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(newHandoffEvidenceGitWorkspace(t), dir); err != nil {
			t.Fatal(err)
		}
	}
	baseline, err := CaptureHandoffEvidenceBaseline(t.Context(), root)
	if err != nil {
		t.Fatalf("CaptureHandoffEvidenceBaseline: %v", err)
	}
	compare := func() HandoffEvidenceChange {
		t.Helper()
		change, err := CompareHandoffEvidenceBaseline(t.Context(), root, baseline)
		if err != nil {
			t.Fatalf("CompareHandoffEvidenceBaseline: %v", err)
		}
		return change
	}
	if change := compare(); change.CommitMoved || change.WorktreeChanged {
		t.Errorf("change = %+v, want none", change)
	}
	if err := os.WriteFile(filepath.Join(web, "new.txt"), []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if change := compare(); change.CommitMoved || !change.WorktreeChanged {
		t.Errorf("change = %+v, want only WorktreeChanged", change)
	}
	handoffEvidenceGit(t, web, "add", ".")
	handoffEvidenceGit(t, web, "commit", "-m", "work")
	if change := compare(); !change.CommitMoved || change.WorktreeChanged {
		t.Errorf("change = %+v, want only CommitMoved", change)
	}
}

// The worktree inside another one is ignored by it or not, and counts for
// itself in both cases.
func TestHandoffEvidenceCoversWorktreesInsideAnother(t *testing.T) {
	for _, ignored := range []bool{true, false} {
		root, lib := t.TempDir(), newHandoffEvidenceGitWorkspace(t)
		app := filepath.Join(root, "app")
		if err := os.Rename(newHandoffEvidenceGitWorkspace(t), app); err != nil {
			t.Fatal(err)
		}
		if ignored {
			if err := os.WriteFile(filepath.Join(app, ".git", "info", "exclude"), []byte("/src/\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Such as the data of a container, which belongs to another user.
		if err := errors.Join(os.Mkdir(filepath.Join(app, "data"), 0o750), os.Mkdir(filepath.Join(app, "data", "closed"), 0)); err != nil {
			t.Fatal(err)
		}
		inner := filepath.Join(app, "src", "lib")
		handoffEvidenceGit(t, lib, "worktree", "add", "-q", "-b", "task", inner)
		baseline, err := CaptureHandoffEvidenceBaseline(t.Context(), root)
		if err != nil {
			t.Fatalf("ignored=%v: CaptureHandoffEvidenceBaseline: %v", ignored, err)
		}
		for _, step := range []struct {
			dir  string
			want HandoffEvidenceChange
		}{{"", HandoffEvidenceChange{}}, {inner, HandoffEvidenceChange{WorktreeChanged: true}}, {app, HandoffEvidenceChange{WorktreeChanged: true}}} {
			if step.dir != "" {
				if err := os.WriteFile(filepath.Join(step.dir, "new.txt"), []byte("work\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			change, err := CompareHandoffEvidenceBaseline(t.Context(), root, baseline)
			if err != nil || change != step.want {
				t.Errorf("ignored=%v: after a file in %q: change = %+v, %v, want %+v", ignored, step.dir, change, err, step.want)
			}
			if step.dir != "" {
				if err := os.Remove(filepath.Join(step.dir, "new.txt")); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
