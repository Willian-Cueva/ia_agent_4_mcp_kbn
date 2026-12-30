package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/project"
)

type fakeSystem struct {
	calls   []string
	answers map[string]string // by the start of the command
	fail    string
}

func (f *fakeSystem) run(_ context.Context, name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	if f.fail != "" && strings.HasPrefix(line, f.fail) {
		return "", errors.New("refused")
	}
	for start, answer := range f.answers {
		if strings.HasPrefix(line, start) {
			return answer, nil
		}
	}
	return "", nil
}

func TestOnAndOff(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("HOME", "/home/me")
	t.Setenv("SHELL", "")
	t.Setenv("PATH", "/usr/bin:relative:/opt/100%/bin:/usr/bin")
	repo := `/srv/a "b" $c`
	name := "sortie-" + project.ID(repo) + ".service"
	system := &fakeSystem{}
	m := Manager{Program: "/usr/local/bin/sortie", run: system.run}

	if err := m.Off(t.Context(), repo); err != nil || len(system.calls) != 0 {
		t.Errorf("Off of a project never on = %v, %q", err, system.calls)
	}
	note, err := m.On(t.Context(), repo)
	if err != nil || note != "" {
		t.Fatalf("On = %q, %v", note, err)
	}
	want := []string{"systemctl --user daemon-reload", "systemctl --user enable " + name, "systemctl --user restart " + name, "loginctl enable-linger"}
	if !slices.Equal(system.calls, want) {
		t.Errorf("commands = %q, want %q", system.calls, want)
	}
	path := filepath.Join(config, "systemd/user", name)
	text, err := os.ReadFile(path)
	for _, line := range []string{
		`ExecStart="/usr/local/bin/sortie" "/srv/a \"b\" $$c/.ia_agent_4_mcp_kbn/WORKFLOW.md"`,
		`WorkingDirectory=/srv/a "b" $c`,
		`Environment="PATH=/usr/bin:/opt/100%%/bin:/home/me/.opencode/bin:/home/me/.local/bin"`,
		"WantedBy=default.target",
	} {
		if err != nil || !strings.Contains(string(text), line+"\n") {
			t.Errorf("unit lacks %q (%v):\n%s", line, err, text)
		}
	}

	if err := m.Off(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(system.calls, "systemctl --user disable --now "+name) {
		t.Errorf("commands = %q", system.calls)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unit after Off: %v", err)
	}

	system.calls = nil
	if _, err := m.On(t.Context(), "/srv/a\nb"); err == nil || len(system.calls) != 0 {
		t.Errorf("On of a folder with a line break = %v, %q", err, system.calls)
	}

	system.fail = "loginctl"
	if note, err := m.On(t.Context(), repo); err != nil || !strings.Contains(note, "enable-linger") {
		t.Errorf("On without linger = %q, %v", note, err)
	}
	system.fail = "systemctl --user restart"
	if _, err := m.On(t.Context(), repo); err == nil {
		t.Error("On that cannot start = nil error")
	}
}

func TestOnTakesThePathOfTheLoginShell(t *testing.T) {
	const shell = "systemd-run --user"
	tests := []struct {
		name, answer, fail, want string
	}{
		{"shell first", "welcome\nSORTIE_PATH=/home/me/tools:/usr/bin\nbye\n", "", "/home/me/tools:/usr/bin:/opt/terminal"},
		{"no answer", "welcome\n", "", "/usr/bin:/opt/terminal"},
		{"shell fails", "", shell, "/usr/bin:/opt/terminal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("HOME", "/home/me")
			t.Setenv("SHELL", "/bin/zsh")
			t.Setenv("PATH", "/usr/bin:/opt/terminal")
			system := &fakeSystem{answers: map[string]string{shell: tt.answer}, fail: tt.fail}
			if _, err := (Manager{Program: "/bin/sortie", run: system.run}).On(t.Context(), "/srv/app"); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(system.calls[0], " /bin/zsh -lic ") {
				t.Errorf("first command = %q, want the login shell", system.calls[0])
			}
			path, err := unitPath("/srv/app")
			if err != nil {
				t.Fatal(err)
			}
			text, err := os.ReadFile(path)
			want := `Environment="PATH=` + tt.want + `:/home/me/.opencode/bin:/home/me/.local/bin"`
			if err != nil || !strings.Contains(string(text), want+"\n") {
				t.Errorf("unit lacks %q (%v):\n%s", want, err, text)
			}
		})
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()

	const show, journal = "systemctl --user show", "journalctl"
	tests := []struct {
		name, state, log string
		want             Status
	}{
		{"never on", "UnitFileState=\nActiveState=inactive\nSubState=dead\n", "", Status{}},
		{"working", "UnitFileState=enabled\nActiveState=active\nSubState=running\n", "", Status{On: true, Running: true}},
		{"starting", "UnitFileState=enabled\nActiveState=activating\nSubState=start\n", "", Status{On: true}},
		{"failing", "UnitFileState=enabled\nActiveState=activating\nSubState=auto-restart\n", "level=INFO msg=a\nlevel=ERROR msg=bad\nlevel=INFO msg=b\n", Status{On: true, Problem: "level=ERROR msg=bad"}},
		{"failing silently", "UnitFileState=enabled\nActiveState=failed\nSubState=failed\n", "", Status{On: true, Problem: "it stops as soon as it starts"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			system := &fakeSystem{answers: map[string]string{show: tt.state, journal: tt.log}}
			got, err := Manager{run: system.run}.Status(t.Context(), "/srv/app")
			if err != nil || got != tt.want {
				t.Errorf("Status = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func TestRestartAll(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	on, stopped, never := t.TempDir(), t.TempDir(), t.TempDir()
	for _, repo := range []string{on, stopped, never} {
		if err := project.Save(repo, project.Settings{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	system := &fakeSystem{answers: map[string]string{
		"systemctl --user show " + Unit(on):      "UnitFileState=enabled",
		"systemctl --user show " + Unit(stopped): "UnitFileState=disabled",
	}}
	m := Manager{Program: "/bin/sortie", run: system.run}
	for _, repo := range []string{on, stopped} {
		if _, err := m.On(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
	}
	system.calls = nil
	got, err := m.RestartAll(t.Context())
	if err != nil || !slices.Equal(got, []string{on}) || slices.Contains(system.calls, "systemctl --user restart "+Unit(stopped)) {
		t.Errorf("RestartAll = %q, %v, commands %q", got, err, system.calls)
	}
}
