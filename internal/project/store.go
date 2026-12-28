package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Dir is the folder in a repository that holds its settings, its workflow,
// and Sortie's state.
const Dir = ".ia_agent_4_mcp_kbn"

const (
	settingsFile = "project.json"
	workflowFile = "WORKFLOW.md"
	envFile      = ".env"
	firstPort    = 7700
)

// WorkflowPath returns where the workflow of the repository at repo is.
func WorkflowPath(repo string) string { return filepath.Join(repo, Dir, workflowFile) }

// EnvPath returns where the tracker's variables of the repository at repo are,
// apart from the .env its application may have.
func EnvPath(repo string) string { return filepath.Join(repo, Dir, envFile) }

// MakeDir creates the project folder of the repository at repo, readable only
// by its owner, and keeps it out of Git.
func MakeDir(repo string) error {
	if err := os.MkdirAll(filepath.Join(repo, Dir), 0o700); err != nil {
		return err
	}
	return ignore(repo)
}

// ID names the repository at the absolute path repo in files and services
// outside it. Two folders with the same name have different ids.
func ID(repo string) string {
	name := strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, filepath.Base(repo))
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(repo)) // never fails
	return fmt.Sprintf("%s-%08x", name, hash.Sum32())
}

// Load reads the settings of the repository at repo. The error is
// [os.ErrNotExist] when it has none.
func Load(repo string) (Settings, error) {
	var s Settings
	path := filepath.Join(repo, Dir, settingsFile)
	data, err := os.ReadFile(path) //nolint:gosec // the operator names the repository
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// Save writes the settings and the workflow made from them, keeps their folder
// out of Git, and adds the repository to the list. check, when set, receives
// the workflow before anything is written and can refuse it.
func Save(repo string, s Settings, check func(workflow string) error) error {
	text, err := s.Render(repo)
	if err != nil {
		return err
	}
	if check != nil {
		if err := check(text); err != nil {
			return err
		}
	}
	data, err := encode(s)
	if err != nil {
		return err
	}
	if err := MakeDir(repo); err != nil {
		return err
	}
	dir := filepath.Join(repo, Dir)
	// The settings go first: the workflow can always be written from them.
	if err := replaceFile(filepath.Join(dir, settingsFile), data); err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(dir, workflowFile), []byte(text)); err != nil {
		return err
	}
	return Remember(repo)
}

// Remember puts the repository on the list, when it is not there yet.
func Remember(repo string) error {
	return updateList(func(repos []string) []string {
		if slices.Contains(repos, repo) {
			return repos
		}
		return append(repos, repo)
	})
}

// Forget takes the repository off the list. Its files stay.
func Forget(repo string) error {
	return updateList(func(repos []string) []string {
		return slices.DeleteFunc(repos, func(r string) bool { return r == repo })
	})
}

// List returns the repositories of this machine, in the order they were added.
func List() ([]string, error) {
	path, err := listPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path) //nolint:gosec // derived from the user's configuration directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list struct{ Projects []string }
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return list.Projects, nil
}

// FreePort returns the lowest dashboard port that no listed project has and no
// program is using.
func FreePort() (int, error) {
	repos, err := List()
	if err != nil {
		return 0, err
	}
	used := map[int]bool{}
	for _, repo := range repos {
		if s, err := Load(repo); err == nil {
			used[s.Port] = true
		}
	}
	port := firstPort
	for ; port < 65535; port++ {
		if used[port] {
			continue
		}
		listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return port, listener.Close()
		}
	}
	return 0, errors.New("no free port for the dashboard")
}

func listPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sortie", "projects.json"), nil
}

func updateList(change func([]string) []string) error {
	repos, err := List()
	if err != nil {
		return err
	}
	path, err := listPath()
	if err != nil {
		return err
	}
	changed := change(slices.Clone(repos))
	if slices.Equal(repos, changed) {
		return nil
	}
	data, err := encode(map[string]any{"projects": changed})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return replaceFile(path, data)
}

// ignore adds the project folder to the repository's .gitignore. Outside of Git
// there is nothing to keep it out of.
func ignore(repo string) error {
	for dir := repo; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return Ignore(repo, "/"+Dir+"/")
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// Ignore adds a pattern to the repository's .gitignore, when it is not there.
func Ignore(repo, pattern string) error {
	path := filepath.Join(repo, ".gitignore")
	data, err := os.ReadFile(path) //nolint:gosec // the operator names the repository
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for line := range strings.Lines(string(data)) {
		if strings.Trim(strings.TrimSpace(line), "/") == strings.Trim(pattern, "/") {
			return nil
		}
	}
	newline := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		newline = "\r\n"
	}
	entry := pattern + newline
	if len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		entry = newline + entry
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // a .gitignore is not private
	if err != nil {
		return err
	}
	_, err = f.WriteString(entry)
	return errors.Join(err, f.Close())
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	err := encoder.Encode(v)
	return b.Bytes(), err
}

// replaceFile writes data at path, readable only by its owner, so that a
// reader finds the old content or the new one and never a part.
func replaceFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name()) // the write error is the one to report
	}
	return err
}
