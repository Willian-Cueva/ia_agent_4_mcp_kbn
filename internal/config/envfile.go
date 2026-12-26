package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ReadEnvVar returns the value that the .env file at path gives to name, and
// whether it gives one. The last assignment wins. Unlike the SORTIE_* override
// file, path may be the operator's own project file: a line that is not an
// assignment is skipped, and "export" before a name is accepted. No error
// carries a value from the file.
func ReadEnvVar(path, name string) (value string, found bool, err error) {
	data, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil {
		return "", false, err
	}
	for line := range strings.Lines(string(data)) {
		if key, text, ok := envFileEntry(line); ok && key == name {
			value, found = text, true
		}
	}
	return value, found, nil
}

// EnvVarNames returns the names the .env file at path gives a value to, in
// order.
func EnvVarNames(path string) ([]string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range strings.Lines(string(data)) {
		if name, value, ok := envFileEntry(line); ok && value != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// envFileEntry reads one line of the file. ok is false when it is not an
// assignment.
func envFileEntry(line string) (name, value string, ok bool) {
	line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
	if strings.HasPrefix(line, "#") {
		return "", "", false
	}
	if rest, found := strings.CutPrefix(line, "export"); found && strings.TrimLeft(rest, " \t") != rest {
		line = strings.TrimSpace(rest)
	}
	key, raw, ok := strings.Cut(line, "=")
	return strings.TrimSpace(key), envFileValue(strings.TrimSpace(raw)), ok
}

// envFileValue removes one pair of quotes, or from an unquoted value the
// comment after it.
func envFileValue(raw string) string {
	if raw == "" {
		return ""
	}
	if quote := raw[0]; quote == '"' || quote == '\'' {
		if end := strings.IndexByte(raw[1:], quote); end >= 0 {
			return raw[1 : 1+end]
		}
		return raw
	}
	for i := range len(raw) {
		if raw[i] == '#' && (i == 0 || raw[i-1] == ' ' || raw[i-1] == '\t') {
			return strings.TrimSpace(raw[:i])
		}
	}
	return raw
}

// SetEnvVars gives the variables in values their value in the .env file at
// path, which is created when it is not there, readable only by its owner. The
// rest of the file stays as it is. No error carries a value.
func SetEnvVars(path string, values map[string]string) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target // a link stays a link
	} else if _, statErr := os.Lstat(path); statErr == nil {
		return err // a link to nothing
	}
	data, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	newline := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		newline = "\r\n"
	}

	lines := slices.Collect(strings.Lines(string(data)))
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if !validKeyRe.MatchString(name) {
			return fmt.Errorf("%q cannot be the name of a variable", name)
		}
		text, err := quoteEnvValue(values[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		found := false
		for i, line := range lines {
			if key, _, ok := envFileEntry(line); ok && key == name {
				start, _, _ := strings.Cut(line, "=")
				lines[i], found = start+"="+text+line[len(strings.TrimRight(line, "\r\n")):], true
			}
		}
		if found {
			continue
		}
		if n := len(lines); n > 0 && !strings.HasSuffix(lines[n-1], "\n") {
			lines[n-1] += newline
		}
		lines = append(lines, name+"="+text+newline)
	}
	return replaceEnvFile(path, strings.Join(lines, ""), mode)
}

// quoteEnvValue writes value so that envFileValue, and the usual readers of
// .env files, return it unchanged.
func quoteEnvValue(value string) (string, error) {
	switch {
	case strings.ContainsAny(value, "\r\n"):
		return "", errors.New("the value has more than one line")
	case !strings.ContainsAny(value, " \t#'\"\\$`"):
		return value, nil
	case !strings.Contains(value, "'"):
		return "'" + value + "'", nil
	case !strings.ContainsAny(value, "\"\\$`"):
		return `"` + value + `"`, nil
	}
	return "", errors.New("the value mixes quotes that a .env file cannot hold")
}

// replaceEnvFile leaves the old content or the new one, never a part.
func replaceEnvFile(path, text string, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = os.Chmod(f.Name(), mode)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name()) // the write error is the one to report
	}
	return err
}

// ResolveFromEnvFile expands the variables in text from the .env file at path,
// which wins over the process environment: a project that names a file uses the
// credential in it whatever the shell that starts Sortie exports. The values
// are not exported, so agents do not inherit them.
func ResolveFromEnvFile(text, path string) (string, error) {
	file, err := ExpandPath(path, false)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(file) {
		return "", fmt.Errorf("%q must be an absolute path, or start with ~/", path)
	}
	var failure error
	resolved := os.Expand(text, func(name string) string {
		value, _, err := ReadEnvVar(file, name)
		if err != nil {
			failure = err
			return ""
		}
		if value == "" {
			value = os.Getenv(name)
		}
		if value == "" && failure == nil {
			failure = fmt.Errorf("%s has no value for %s", file, name)
		}
		return value
	})
	return resolved, failure
}
