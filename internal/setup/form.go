package setup

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type field struct {
	key, label, help string
	value            string
	optional         bool
	choices          []string // when set, value is one of them
	none             string   // how a choice with an empty value reads
	typed            string   // what is being looked for among the choices
	secret           bool     // the value is not shown
}

type form struct {
	fields []field
	at     int
}

func (f form) value(key string) string {
	for _, field := range f.fields {
		if field.key == key {
			return strings.TrimSpace(field.value)
		}
	}
	return ""
}

func (f *form) set(key, value string) {
	for i := range f.fields {
		if f.fields[i].key == key {
			f.fields[i].value = value
		}
	}
}

func (f form) problem() string {
	for _, field := range f.fields {
		if !field.optional && strings.TrimSpace(field.value) == "" {
			return field.label + ": fill in this field"
		}
	}
	return ""
}

func (f *form) move(step int) {
	f.fields[f.at].typed = ""
	f.at = (f.at + step + len(f.fields)) % len(f.fields)
}

func (f *form) edit(msg tea.Msg) {
	field := &f.fields[f.at]
	var text string
	switch msg := msg.(type) {
	case tea.PasteMsg:
		text = msg.Content
	case tea.KeyPressMsg:
		switch key := msg.String(); {
		case key == "ctrl+u":
			field.typed = ""
			if len(field.choices) == 0 {
				field.value = ""
			}
			return
		case len(field.choices) > 0 && (key == "left" || key == "right" || key == "space"):
			step := map[string]int{"left": -1, "right": 1, "space": 1}[key]
			at := slices.Index(field.choices, field.value) + step + len(field.choices)
			field.value, field.typed = field.choices[at%len(field.choices)], ""
			return
		case key == "backspace":
			target := &field.value
			if len(field.choices) > 0 {
				target = &field.typed
			}
			if runes := []rune(*target); len(runes) > 0 {
				*target = string(runes[:len(runes)-1])
			}
			return
		}
		text = msg.Text
	}
	text = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, text)
	if len(field.choices) == 0 {
		field.value += text
		return
	}
	// Typing goes to the first choice that contains it.
	wanted := strings.ToLower(field.typed + text)
	if i := slices.IndexFunc(field.choices, func(choice string) bool { return strings.Contains(strings.ToLower(choice), wanted) }); i >= 0 {
		field.value, field.typed = field.choices[i], wanted
	}
}

func (f form) view() (body, help string) {
	lines := make([]string, len(f.fields))
	for i, field := range f.fields {
		value := field.value
		if field.secret {
			value = strings.Repeat("*", min(len([]rune(value)), 24))
		}
		if value == "" && field.none != "" {
			value = field.none
		}
		marker, style := "  ", lipgloss.NewStyle()
		if i == f.at {
			marker, style, help = "> ", selectedStyle, field.help
			if len(field.choices) > 0 {
				value = "< " + value + " >"
				if field.typed != "" {
					value += "  (typed: " + field.typed + ")"
				}
			} else {
				value += "_"
			}
		}
		lines[i] = style.Render(fmt.Sprintf("%s%-18s %s", marker, field.label, value))
	}
	return strings.Join(lines, "\n"), help
}
