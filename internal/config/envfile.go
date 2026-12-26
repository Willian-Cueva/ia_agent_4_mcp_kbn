package config

import (
	"fmt"
	"os"
	"path/filepath"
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
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if rest, ok := strings.CutPrefix(line, "export"); ok && strings.TrimLeft(rest, " \t") != rest {
			line = strings.TrimSpace(rest)
		}
		key, raw, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(key) == name {
			value, found = envFileValue(strings.TrimSpace(raw)), true
		}
	}
	return value, found, nil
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

// resolveFromEnvFile expands the variables in text from the .env file at path,
// which wins over the process environment: a project that names a file uses the
// credential in it whatever the shell that starts Sortie exports. The values
// are not exported, so agents do not inherit them.
func resolveFromEnvFile(text, path string) (string, error) {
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
