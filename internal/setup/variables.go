package setup

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sortie-ai/sortie/internal/config"
)

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseVariables reads NAME=value pairs separated by spaces. A value with
// spaces goes in quotes, as in a shell; nothing else in it is special but a
// leading ~/, which is the home folder. No error carries a value.
func parseVariables(text string) (map[string]string, error) {
	words, err := splitWords(text)
	if err != nil || len(words) == 0 {
		return nil, err
	}
	variables := make(map[string]string, len(words))
	for _, word := range words {
		name, value, ok := strings.Cut(word, "=")
		if !ok || !variableName.MatchString(name) {
			return nil, errors.New("write NAME=value, and put a value with spaces in quotes")
		}
		if _, twice := variables[name]; twice {
			return nil, fmt.Errorf("%s is there twice", name)
		}
		if name == "PATH" || name == "HOME" || strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "SORTIE_") || strings.HasPrefix(name, "OPENCODE_") {
			return nil, fmt.Errorf("%s cannot be set here: Sortie, Git, or OpenCode depends on it", name)
		}
		if strings.HasPrefix(value, "../") {
			return nil, fmt.Errorf("%s: write the full path, because each issue is worked on in another folder", name)
		}
		if strings.HasPrefix(value, "~/") {
			if value, err = config.ExpandPath(value, false); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		variables[name] = value
	}
	return variables, nil
}

// splitWords splits text at the spaces outside of quotes, and drops the quotes.
func splitWords(text string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	started := false
	for _, r := range text {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '"' || r == '\'':
			quote, started = r, true
		case unicode.IsSpace(r):
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if quote != 0 {
		return nil, errors.New("a quote is not closed")
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}

// formatVariables writes variables as parseVariables reads them.
func formatVariables(variables map[string]string) string {
	var words []string
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		value := variables[name]
		if strings.ContainsFunc(value, func(r rune) bool { return r == '"' || r == '\'' || unicode.IsSpace(r) }) {
			value = `"` + strings.ReplaceAll(value, `"`, `"'"'"`) + `"`
		}
		words = append(words, name+"="+value)
	}
	return strings.Join(words, " ")
}
