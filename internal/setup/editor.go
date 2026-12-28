package setup

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// editor is a text of several lines being written.
type editor struct {
	text  []rune
	at    int // the cursor is before this rune
	width int // of the lines it was last shown in
}

func newEditor(text string) editor {
	return editor{text: []rune(text), at: len([]rune(text))}
}

func (e editor) value() string { return strings.TrimSpace(string(e.text)) }

// lines returns where each shown line starts, broken after a space when it
// has one.
func (e editor) lines() []int {
	starts, width, space := []int{0}, 0, -1
	for i := 0; i < len(e.text); i++ {
		if e.text[i] == '\n' {
			starts, width, space = append(starts, i+1), 0, -1
			continue
		}
		width += lipgloss.Width(string(e.text[i]))
		if e.text[i] == ' ' {
			space = i
		} else if width > max(e.width, 8) {
			next := i
			if space >= 0 {
				next = space + 1
			}
			starts, width, space = append(starts, next), 0, -1
			i = next - 1
		}
	}
	return starts
}

// line returns the shown line the cursor is in.
func (e editor) line(starts []int) int {
	at, found := slices.BinarySearch(starts, e.at)
	if !found {
		at--
	}
	return at
}

// view returns the shown lines and the one with the cursor.
func (e editor) view() (lines []string, at int) {
	starts := e.lines()
	at = e.line(starts)
	for i, start := range starts {
		end := len(e.text)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		line := e.text[start:end]
		if i != at {
			lines = append(lines, strings.TrimRight(string(line), "\n"))
			continue
		}
		cursor, before, after := " ", string(e.text[start:e.at]), ""
		if e.at < end {
			after = strings.TrimRight(string(e.text[e.at+1:end]), "\n")
			if e.text[e.at] != '\n' {
				cursor = string(e.text[e.at])
			}
		}
		lines = append(lines, before+buttonStyle.Render(cursor)+after)
	}
	return lines, at
}

func (e *editor) insert(text string) {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	added := []rune(strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if r < ' ' && r != '\n' || r == 0x7f {
			return -1
		}
		return r
	}, text))
	e.text = slices.Insert(slices.Clone(e.text), e.at, added...)
	e.at += len(added)
}

func (e *editor) key(msg tea.KeyPressMsg) {
	starts := e.lines()
	line := e.line(starts)
	end := func(line int) int {
		if line+1 < len(starts) {
			return starts[line+1] - 1
		}
		return len(e.text)
	}
	switch msg.String() {
	case "left":
		e.at = max(0, e.at-1)
	case "right":
		e.at = min(len(e.text), e.at+1)
	case "home":
		e.at = starts[line]
	case "end":
		e.at = end(line)
	case "up", "down":
		to := line + map[string]int{"up": -1, "down": 1}[msg.String()]
		if to >= 0 && to < len(starts) {
			e.at = min(starts[to]+e.at-starts[line], end(to))
		}
	case "enter":
		e.insert("\n")
	case "backspace":
		if e.at > 0 {
			e.text = slices.Delete(slices.Clone(e.text), e.at-1, e.at)
			e.at--
		}
	case "delete":
		if e.at < len(e.text) {
			e.text = slices.Delete(slices.Clone(e.text), e.at, e.at+1)
		}
	case "ctrl+u":
		e.text, e.at = nil, 0
	default:
		e.insert(msg.Text)
	}
}
