package setup

import (
	"maps"
	"path/filepath"
	"testing"
)

func TestParseVariables(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for text, want := range map[string]map[string]string{
		"":                                  nil,
		"A=1":                               {"A": "1"},
		"  A=1   B_2=x=y ":                  {"A": "1", "B_2": "x=y"},
		`A="two words" B='it "is"' C=`:      {"A": "two words", "B": `it "is"`, "C": ""},
		"P=~/back/prisma/schema.prisma":     {"P": filepath.Join(home, "back/prisma/schema.prisma")},
		`D=postgres://u:p@h/db?a=1&b=$HOME`: {"D": "postgres://u:p@h/db?a=1&b=$HOME"},
	} {
		got, err := parseVariables(text)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("parseVariables(%q) = %q, %v", text, got, err)
			continue
		}
		again, err := parseVariables(formatVariables(got))
		if err != nil || !maps.Equal(again, want) {
			t.Errorf("%q does not come back from %q: %q, %v", text, formatVariables(got), again, err)
		}
	}
	for _, text := range []string{
		"A", "=1", "A B=1", "1A=x", `A="open`, "A=1 A=2",
		"P=../back/schema.prisma", "PATH=/bin", "HOME=/x", "GIT_DIR=/x", "SORTIE_X=1", "OPENCODE_CONFIG=/x",
	} {
		if got, err := parseVariables(text); err == nil {
			t.Errorf("parseVariables(%q) = %q, want an error", text, got)
		}
	}
}
