package setup

import (
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/project"
)

type picker struct {
	options []string
	query   string
	at      int
	roles   []project.Role
}

func (m *model) pick() {
	p := &picker{}
	if m.screen == screenStates {
		r := project.RoleNone
		for {
			p.roles = append(p.roles, r)
			p.options = append(p.options, r.String())
			r = r.Next(1)
			if r == project.RoleNone {
				break
			}
		}
		p.at = int(m.draft.States[m.at].Role)
	} else {
		f := m.form.fields[m.form.at]
		p.options = slices.Clone(f.choices)
		if f.key == keyModel {
			slices.Sort(p.options)
		}
		p.at = max(0, slices.Index(p.options, f.value))
		if len(p.options) > 0 && p.options[0] == "" {
			p.options[0] = f.none
		}
	}
	m.picker = p
}

func (p *picker) matches() []int {
	var results []int
	for i, v := range p.options {
		if strings.Contains(strings.ToLower(v), strings.ToLower(p.query)) {
			results = append(results, i)
		}
	}
	return results
}

func (m *model) pickKey(key, text string) {
	p := m.picker
	switch key {
	case "esc":
		m.picker = nil
	case "enter":
		matches := p.matches()
		if len(matches) == 0 {
			return
		}
		i := matches[p.at]
		m.picker = nil
		if p.roles != nil {
			m.draft.States = slices.Clone(m.draft.States)
			m.draft.States[m.at].Role = p.roles[i]
			return
		}
		f := &m.form.fields[m.form.at]
		kind := m.form.value(keyKind)
		oldVar, oldEmail := m.propose()
		f.value, f.typed = p.options[i], ""
		if i == 0 && f.none != "" {
			f.value = ""
		}
		if f.key == keyKind {
			m.refreshBoard(kind, oldVar, oldEmail)
		}
		if f.key == "sprint" && f.value != "Custom" {
			m.form.set(keyFilter, "")
		}
	case "down", "up":
		n := len(p.matches())
		if n > 0 {
			p.at = (p.at + n + map[string]int{"up": -1, "down": 1}[key]) % n
		}
	case "ctrl+u":
		p.query = ""
		p.at = 0
	case "backspace":
		r := []rune(p.query)
		if len(r) > 0 {
			p.query = string(r[:len(r)-1])
		}
		p.at = 0
	default:
		if text != "" {
			p.query += text
			p.at = 0
		}
	}
}

func (p *picker) view(height int) string {
	matches := p.matches()
	if len(matches) == 0 {
		return "No matches"
	}
	count := min(len(matches), max(1, height-9))
	if height == 0 {
		count = min(12, len(matches))
	}
	first := min(max(0, p.at-count/2), len(matches)-count)
	var lines []string
	for pos, i := range matches[first : first+count] {
		v := p.options[i]
		if pos+first == p.at {
			v = selectedStyle.Render("> " + v)
		} else {
			v = "  " + v
		}
		lines = append(lines, v)
	}
	return strings.Join(lines, "\n")
}
