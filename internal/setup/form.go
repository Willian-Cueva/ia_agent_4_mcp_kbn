package setup

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/project"
)

type field struct {
	key, label, help string
	value            string
	optional         bool
	choices          []string // when set, value is one of them
	none             string   // how a choice with an empty value reads
	typed            string   // what is being looked for among the choices
	secret           bool     // the value is not shown

	group    string   // heading it goes under
	note     []string // lines that always follow it
	must     bool     // needed, but checked elsewhere
	button   bool     // it is pressed, and has no value
	advanced bool     // shown only when the person asks for it
	on       string   // key of the question that decides whether it is asked
	when     []string // values of that question for which it is
}

type form struct {
	fields []field
	at     int
	open   bool // the advanced questions are shown
}

// asked reports whether the other answers leave the question open. One that
// depends on a question that is not asked is not asked either.
func (f form) asked(q field) bool {
	if q.on == "" {
		return true
	}
	at := slices.IndexFunc(f.fields, func(other field) bool { return other.key == q.on })
	return at >= 0 && slices.Contains(q.when, f.value(q.on)) && f.asked(f.fields[at])
}

func (f form) shown(q field) bool { return f.asked(q) && (f.open || !q.advanced) }

func (f form) first() int { return max(0, slices.IndexFunc(f.fields, f.shown)) }

func (f form) last() int {
	for i := len(f.fields) - 1; i > 0; i-- {
		if f.shown(f.fields[i]) {
			return i
		}
	}
	return 0
}

// required reports whether the question needs an answer now.
func (f form) required(q field) bool {
	if q.key == keyChecks && f.value(keyUse) == project.UseRead {
		return false
	}
	return !q.optional || q.must
}

// about returns the question a problem is about, or -1.
func (f form) about(problem string) int {
	lower := strings.ToLower(problem)
	return slices.IndexFunc(f.fields, func(q field) bool {
		if q.button || !f.asked(q) {
			return false
		}
		label := strings.ToLower(q.label)
		return strings.HasPrefix(lower, label+": ") || lower == "fill in "+label || strings.Contains(lower, "schedule."+q.key) ||
			q.key == keyFilter && strings.HasPrefix(lower, "extra filter: ")
	})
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
		if !field.optional && f.asked(field) && strings.TrimSpace(field.value) == "" {
			return field.label + ": fill in this field"
		}
	}
	return ""
}

func (f *form) move(step int) {
	f.fields[f.at].typed = ""
	for range f.fields {
		if f.at = (f.at + step + len(f.fields)) % len(f.fields); f.shown(f.fields[f.at]) {
			return
		}
	}
}

func (f *form) edit(msg tea.Msg) {
	field := &f.fields[f.at]
	if field.button {
		return
	}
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
