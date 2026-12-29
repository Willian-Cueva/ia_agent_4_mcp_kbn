package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sortie-ai/sortie/internal/agent/procutil"
	"github.com/sortie-ai/sortie/internal/workspacekit"
)

// ErrNotGitWorkspace identifies a workspace that is not in a Git work tree and
// holds none, so it cannot provide a Git baseline. Callers treat this as an undeterminable evidence verdict rather
// than as a worker failure.
var ErrNotGitWorkspace = errors.New("workspace is not a Git work tree")

// HandoffEvidenceBaseline captures the durable Git state immediately before
// the agent session starts. The working-tree fingerprint excludes Sortie's
// .sortie control directory; pushed commit and pull-request metadata from that
// directory is evaluated separately as a positive signal. For a workspace that
// holds several repositories, both fields cover all of them.
type HandoffEvidenceBaseline struct {
	Commit              string
	WorktreeFingerprint [sha256.Size]byte
}

// HandoffEvidenceChange describes the workspace differences that can
// independently establish work observed for a run.
type HandoffEvidenceChange struct {
	CommitMoved     bool
	WorktreeChanged bool
}

// CaptureHandoffEvidenceBaseline inspects a Git workspace without modifying
// its index or working tree.
func CaptureHandoffEvidenceBaseline(ctx context.Context, workspacePath string) (HandoffEvidenceBaseline, error) {
	commit, fingerprint, err := inspectHandoffEvidenceState(ctx, workspacePath, nil)
	if err != nil {
		return HandoffEvidenceBaseline{}, err
	}
	return HandoffEvidenceBaseline{
		Commit:              commit,
		WorktreeFingerprint: fingerprint,
	}, nil
}

// CompareHandoffEvidenceBaseline compares the current Git state with the
// run's frozen baseline.
func CompareHandoffEvidenceBaseline(ctx context.Context, workspacePath string, baseline HandoffEvidenceBaseline) (HandoffEvidenceChange, error) {
	commit, fingerprint, err := inspectHandoffEvidenceState(ctx, workspacePath, nil)
	if err != nil {
		return HandoffEvidenceChange{}, err
	}
	return HandoffEvidenceChange{
		CommitMoved:     commit != baseline.Commit,
		WorktreeChanged: fingerprint != baseline.WorktreeFingerprint,
	}, nil
}

// inspectHandoffEvidenceState leaves out the worktrees at inner, which are
// relative to workspacePath and counted on their own.
func inspectHandoffEvidenceState(ctx context.Context, workspacePath string, inner []string) (string, [sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	if workspacePath == "" {
		return "", zero, fmt.Errorf("workspace path is empty")
	}

	absPath, err := filepath.Abs(workspacePath)
	if err != nil {
		return "", zero, fmt.Errorf("resolve workspace path: %w", err)
	}
	if err := workspacekit.VerifyDir(absPath); err != nil {
		return "", zero, fmt.Errorf("verify workspace directory: %w", err)
	}
	absPath, err = filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", zero, fmt.Errorf("resolve workspace symlinks: %w", err)
	}

	inside, err := runGit(ctx, absPath, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(string(inside)) != "true" {
		return inspectNestedRepositories(ctx, absPath)
	}

	topRaw, err := runGit(ctx, absPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", zero, fmt.Errorf("resolve Git work-tree root: %w", err)
	}
	top := filepath.Clean(strings.TrimSpace(string(topRaw)))
	relWorkspace, err := filepath.Rel(top, absPath)
	if err != nil || relWorkspace == ".." || strings.HasPrefix(relWorkspace, ".."+string(filepath.Separator)) {
		return "", zero, fmt.Errorf("workspace %q is outside Git work-tree root %q", absPath, top)
	}

	commitRaw, commitErr := runGit(ctx, absPath, "rev-parse", "--verify", "--quiet", "HEAD")
	commit := strings.TrimSpace(string(commitRaw))
	if commitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(commitErr, &exitErr) || exitErr.ExitCode() != 1 {
			return "", zero, fmt.Errorf("inspect Git HEAD: %w", commitErr)
		}
		commit = ""
	}

	pathspecs := handoffEvidencePathspecs(relWorkspace)
	for _, rel := range inner {
		pathspecs = append(pathspecs, ":(top,exclude,literal)"+filepath.ToSlash(filepath.Join(relWorkspace, rel)))
	}
	hasher := sha256.New()
	for _, command := range [][]string{
		{"status", "--porcelain=v2", "-z", "--untracked-files=all", "--ignored=no", "--"},
		{"diff", "--binary", "--no-ext-diff", "--no-textconv", "--submodule=diff", "--"},
		{"diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv", "--submodule=diff", "--"},
	} {
		args := append(command, pathspecs...)
		output, cmdErr := runGit(ctx, absPath, args...)
		if cmdErr != nil {
			return "", zero, fmt.Errorf("inspect Git working tree: %w", cmdErr)
		}
		writeFingerprintPart(hasher, output)
	}

	untrackedArgs := append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--full-name", "--"}, pathspecs...)
	untrackedRaw, err := runGit(ctx, absPath, untrackedArgs...)
	if err != nil {
		return "", zero, fmt.Errorf("list untracked files: %w", err)
	}
	for pathBytes := range bytes.SplitSeq(untrackedRaw, []byte{0}) {
		if len(pathBytes) == 0 {
			continue
		}
		relPath := string(pathBytes)
		writeFingerprintPart(hasher, pathBytes)
		if err := hashUntrackedFile(hasher, filepath.Join(top, filepath.FromSlash(relPath))); err != nil {
			return "", zero, fmt.Errorf("inspect untracked file %q: %w", relPath, err)
		}
	}

	var fingerprint [sha256.Size]byte
	copy(fingerprint[:], hasher.Sum(nil))
	return commit, fingerprint, nil
}

// inspectNestedRepositories combines the state of the repositories that lie in
// absPath, which is not in a Git work tree itself. A linked worktree inside
// one of them is a repository of the workspace too. Any other repository in
// there is part of what the outer one holds, such as a submodule.
func inspectNestedRepositories(ctx context.Context, absPath string) (string, [sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	var found []string
	outer := "" // the repository the walk is in
	err := filepath.WalkDir(absPath, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && outer != "" && strings.HasPrefix(path, outer+string(filepath.Separator)) {
			return fs.SkipDir // Git reports on the repository, whose folders need not all be readable
		}
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		if name := entry.Name(); name == workspacekit.SortieDir || name == ".git" || name == "node_modules" {
			return fs.SkipDir // the last one is large, and never holds a repository of the project
		}
		if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
			return nil //nolint:nilerr // a folder without .git is only passed through
		}
		if outer != "" && strings.HasPrefix(path, outer+string(filepath.Separator)) {
			if !isLinkedWorktree(path) {
				return fs.SkipDir
			}
		} else {
			outer = path
		}
		if path == absPath {
			return ErrNotGitWorkspace // Git does not accept its .git
		}
		rel, err := filepath.Rel(absPath, path)
		if err != nil {
			return err
		}
		found = append(found, rel)
		return nil
	})
	if err != nil {
		return "", zero, fmt.Errorf("look for repositories in the workspace: %w", err)
	}
	if len(found) == 0 {
		return "", zero, ErrNotGitWorkspace
	}
	var commits strings.Builder
	hasher := sha256.New()
	for _, rel := range found {
		var inner []string
		for _, other := range found {
			if below, ok := strings.CutPrefix(other, rel+string(filepath.Separator)); ok {
				inner = append(inner, below)
			}
		}
		commit, fingerprint, err := inspectHandoffEvidenceState(ctx, filepath.Join(absPath, rel), inner)
		if err != nil {
			return "", zero, fmt.Errorf("%s: %w", rel, err)
		}
		fmt.Fprintf(&commits, "%s %s\n", commit, rel)
		writeFingerprintPart(hasher, []byte(rel))
		writeFingerprintPart(hasher, fingerprint[:])
	}
	var fingerprint [sha256.Size]byte
	copy(fingerprint[:], hasher.Sum(nil))
	return commits.String(), fingerprint, nil
}

// isLinkedWorktree reports whether dir was made by git worktree add. The .git
// of a submodule is a file as well, and names another place.
func isLinkedWorktree(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<16 {
		return false
	}
	text, err := os.ReadFile(filepath.Join(dir, ".git")) //nolint:gosec // a small regular file of the workspace
	if err != nil {
		return false
	}
	return filepath.Base(filepath.Dir(strings.TrimSpace(string(text)))) == "worktrees"
}

func handoffEvidencePathspecs(relWorkspace string) []string {
	relWorkspace = filepath.ToSlash(filepath.Clean(relWorkspace))
	dotSortie := workspacekit.SortieDir
	if relWorkspace != "." {
		dotSortie = relWorkspace + "/" + workspacekit.SortieDir
	}
	return []string{
		".",
		":(top,exclude)" + dotSortie,
		":(top,exclude)" + dotSortie + "/**",
	}
}

func writeFingerprintPart(dst io.Writer, value []byte) {
	_, _ = fmt.Fprintf(dst, "%d:", len(value))
	_, _ = dst.Write(value)
}

func hashUntrackedFile(dst io.Writer, path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	writeFingerprintPart(dst, []byte(info.Mode().String()))

	switch {
	case info.Mode().IsRegular():
		file, err := os.Open(path) //nolint:gosec // path comes from git ls-files under the inspected work tree
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		_, _ = fmt.Fprintf(dst, "%d:", info.Size())
		if _, err := io.Copy(dst, file); err != nil {
			return err
		}
		return nil
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		writeFingerprintPart(dst, []byte(target))
		return nil
	default:
		return fmt.Errorf("unsupported file mode %s", info.Mode())
	}
}

// GitCommand returns a git command for args that runs in dir, once dir
// verifies as a real, unswapped directory. On Windows it disables the
// filesystem monitor: a monitor daemon a query starts stays in the
// launch's process containment and ends at the reap, so it would answer
// no later query, and every later query would start another one for
// nothing. On Linux and macOS the monitor detaches from the launch and
// keeps running, so the operator's own setting is left alone there.
func GitCommand(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	if err := workspacekit.VerifyDir(dir); err != nil {
		return nil, fmt.Errorf("verify git working directory: %w", err)
	}

	argv := args
	if runtime.GOOS == "windows" {
		argv = append([]string{"-c", "core.fsmonitor=false"}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", argv...) //nolint:gosec // executable is the fixed git binary; only its argument vector varies
	cmd.Dir = dir
	return cmd, nil
}

func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd, err := GitCommand(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")

	var stdout, stderr bytes.Buffer
	result, startErr := procutil.RunCapture(ctx, cmd, procutil.DefaultStopGrace, procutil.CaptureParams{Stdout: &stdout, Stderr: &stderr})

	reportErr := startErr
	if reportErr == nil {
		reportErr = result.WaitErr
	}
	if reportErr != nil {
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return stdout.Bytes(), fmt.Errorf("git %s: %s: %w", args[0], message, reportErr)
		}
		return stdout.Bytes(), fmt.Errorf("git %s: %w", args[0], reportErr)
	}
	if !result.OutputComplete {
		return stdout.Bytes(), fmt.Errorf("git %s: output did not complete within %s", args[0], procutil.DefaultDrainGrace)
	}
	return stdout.Bytes(), nil
}
