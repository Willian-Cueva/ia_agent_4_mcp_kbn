// Package service runs one Sortie per project as a systemd service of the
// user. systemd is the only record of which projects are on.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sortie-ai/sortie/internal/agent/procutil"
	"github.com/sortie-ai/sortie/internal/project"
)

const commandTimeout = 90 * time.Second

// Status is what systemd knows about a project's service.
type Status struct {
	On      bool // starts with the machine
	Running bool
	Problem string // last thing a service that keeps failing said
}

// Manager controls the services of the projects.
type Manager struct {
	Program string // absolute path of the sortie program

	// run replaces the commands in tests.
	run func(ctx context.Context, name string, args ...string) (string, error)
}

// Unit returns the name of the project's service.
func Unit(repo string) string { return "sortie-" + project.ID(repo) + ".service" }

// Status reports on the service of the repository at repo.
func (m Manager) Status(ctx context.Context, repo string) (Status, error) {
	out, err := m.command(ctx, "systemctl", "--user", "show", Unit(repo), "--property=UnitFileState,ActiveState,SubState,NRestarts")
	if err != nil {
		return Status{}, err
	}
	values := map[string]string{}
	for line := range strings.Lines(out) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		values[key] = value
	}
	status := Status{
		On:      values["UnitFileState"] == "enabled",
		Running: values["ActiveState"] == "active",
	}
	// Between two attempts systemd reports a failing service as starting.
	if status.On && !status.Running && (values["SubState"] == "auto-restart" || values["ActiveState"] == "failed") {
		status.Problem = m.lastWords(ctx, repo)
	}
	return status, nil
}

// lastWords returns the last error the service logged, or its last line.
func (m Manager) lastWords(ctx context.Context, repo string) string {
	const unknown = "it stops as soon as it starts"
	out, err := m.command(ctx, "journalctl", "--user", "--unit="+Unit(repo), "--identifier=sortie", "--lines=20", "--output=cat", "--no-pager")
	if err != nil {
		return unknown
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, line := range slices.Backward(lines) {
		if strings.Contains(line, "level=ERROR") || strings.HasPrefix(line, "sortie: ") {
			return line
		}
	}
	if last := lines[len(lines)-1]; last != "" {
		return last
	}
	return unknown
}

// On starts the project's service now and with the machine. note is not empty
// when it will only start once the user logs in.
func (m Manager) On(ctx context.Context, repo string) (note string, err error) {
	path, err := unitPath(repo)
	if err != nil {
		return "", err
	}
	if strings.ContainsFunc(repo, unicode.IsControl) {
		return "", fmt.Errorf("systemd cannot run a project whose folder has a line break or another control character in its name: %q", repo)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(m.unitText(ctx, repo)), 0o600); err != nil {
		return "", err
	}
	for _, args := range [][]string{
		{"daemon-reload"},
		{"enable", Unit(repo)},
		{"restart", Unit(repo)},
	} {
		if _, err := m.command(ctx, "systemctl", append([]string{"--user"}, args...)...); err != nil {
			return "", err
		}
	}
	if _, err := m.command(ctx, "loginctl", "enable-linger"); err != nil {
		note = "It starts when you log in, not before. To start it with the computer, run: sudo loginctl enable-linger " + os.Getenv("USER")
	}
	return note, nil
}

// Off stops the project's service and keeps it from starting again.
func (m Manager) Off(ctx context.Context, repo string) error {
	path, err := unitPath(repo)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := m.command(ctx, "systemctl", "--user", "disable", "--now", Unit(repo)); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	_, err = m.command(ctx, "systemctl", "--user", "daemon-reload")
	return err
}

// RestartAll starts the services that are on again, so that they run the
// installed program, and returns their repositories.
func (m Manager) RestartAll(ctx context.Context) ([]string, error) {
	repos, err := project.List()
	if err != nil {
		return nil, err
	}
	var restarted []string
	var failures []error
	for _, repo := range repos {
		path, err := unitPath(repo)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		status, err := m.Status(ctx, repo)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !status.On {
			continue
		}
		if _, err := m.command(ctx, "systemctl", "--user", "restart", Unit(repo)); err != nil {
			failures = append(failures, err)
			continue
		}
		restarted = append(restarted, repo)
	}
	return restarted, errors.Join(failures...)
}

func unitPath(repo string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", Unit(repo)), nil
}

// unitText returns the unit file. A service gets none of the shell's settings,
// so the unit carries the PATH that agents, checks, and hooks need.
func (m Manager) unitText(ctx context.Context, repo string) string {
	return fmt.Sprintf(`# Written by Sortie. Change it with the command sortie.
[Unit]
Description=Sortie for %s
StartLimitIntervalSec=0

[Service]
ExecStart=%s %s
WorkingDirectory=%s
Environment=%s
SyslogIdentifier=sortie
Restart=always
RestartSec=30
KillMode=mixed
TimeoutStopSec=60

[Install]
WantedBy=default.target
`, specifiers(repo), argument(m.Program), argument(project.WorkflowPath(repo)), specifiers(repo), quoted("PATH="+m.searchPath(ctx)))
}

// searchPath is the PATH of the user's login shell, followed by that of the
// terminal the project was switched on from and the places OpenCode and
// gentle-ai install themselves in. A terminal can lack what the shell sets up,
// for example when a command over SSH opened it.
func (m Manager) searchPath(ctx context.Context) string {
	dirs := append(m.shellPath(ctx), filepath.SplitList(os.Getenv("PATH"))...)
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".opencode", "bin"), filepath.Join(home, ".local", "bin"))
	}
	var unique []string
	for _, dir := range dirs {
		if filepath.IsAbs(dir) && !slices.Contains(unique, dir) {
			unique = append(unique, dir)
		}
	}
	return strings.Join(unique, string(filepath.ListSeparator))
}

// shellPath returns the PATH that a new login shell of the user sets up, or
// nothing when it does not say. systemd runs it, so that it inherits nothing
// from this terminal, cannot take it over, and ends with all it started.
func (m Manager) shellPath(ctx context.Context) []string {
	const mark = "SORTIE_PATH="
	shell := os.Getenv("SHELL")
	if shell == "" {
		return nil
	}
	out, err := m.command(ctx, "systemd-run", "--user", "--pipe", "--wait", "--collect", "--quiet", "--property=RuntimeMaxSec=20",
		shell, "-lic", `printf "\n`+mark+`%s\n" "$PATH"`)
	if err != nil {
		return nil
	}
	for line := range strings.Lines(out) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), mark); ok {
			return filepath.SplitList(path)
		}
	}
	return nil
}

func specifiers(text string) string { return strings.ReplaceAll(text, "%", "%%") }

func quoted(text string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(specifiers(text)) + `"`
}

// argument quotes a word of ExecStart, where a dollar is a variable.
func argument(text string) string { return strings.ReplaceAll(quoted(text), "$", "$$") }

func (m Manager) command(ctx context.Context, name string, args ...string) (string, error) {
	if m.run != nil {
		return m.run(ctx, name, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // fixed programs of the system
	var stdout, stderr bytes.Buffer
	result, err := procutil.RunCapture(ctx, cmd, procutil.DefaultStopGrace, procutil.CaptureParams{Stdout: &stdout, Stderr: &stderr})
	if errors.Is(err, exec.ErrNotFound) {
		return "", fmt.Errorf("%s is not on this computer; a project can only be switched on where systemd runs", name)
	}
	if err = errors.Join(err, result.WaitErr); err != nil {
		if text := strings.TrimSpace(stderr.String()); text != "" {
			return "", fmt.Errorf("%s: %s", name, text)
		}
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return stdout.String(), nil
}
