package setup

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/redact"
)

// The lines of the summary, after the sections.
var (
	atQuestions = len(sectionNames)
	atIssues    = atQuestions + 1
	atDaemon    = atQuestions + 2
)

// yours reports whether the question waits for the person at the screen.
func (r row) yours(q Question) bool {
	return q.WaitsFor != waitsForExpert || r.settings.QuestionMode == config.QuestionsOwner
}

// count says how many questions wait, and whether some are for the person at
// the screen. It is empty when there are none.
func (r row) count() (text string, yours bool) {
	mine := 0
	for _, q := range r.questions {
		if r.yours(q) {
			mine++
		}
	}
	var parts []string
	if mine > 0 {
		parts = append(parts, fmt.Sprintf("%d for you", mine))
	}
	if others := len(r.questions) - mine; others > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting for the expert", others))
	}
	return strings.Join(parts, ", "), mine > 0
}

// questionGroups are the headings of the list, in order.
func (m model) questionGroups() []struct {
	title string
	list  []Question
} {
	r := m.current()
	groups := []struct {
		title string
		list  []Question
	}{{title: "Pending approval"}, {title: "For you"}, {title: "Waiting for the expert"}}
	for _, q := range r.questions {
		at := 2
		switch {
		case q.WaitsFor == waitsForApproval:
			at = 0
		case r.yours(q):
			at = 1
		}
		groups[at].list = append(groups[at].list, q)
	}
	return groups
}

// listed returns the questions as the list shows them.
func (m model) listed() []Question {
	var all []Question
	for _, group := range m.questionGroups() {
		all = append(all, group.list...)
	}
	return all
}

func (q Question) name() string {
	if q.Display != "" {
		return q.Display
	}
	return q.Issue
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

// off says why the running Sortie cannot be asked, or is empty.
func (r row) off() string {
	switch {
	case !r.status.On:
		return "The project is off. Start it to see this."
	case r.questionsErr != nil:
		return redact.Mask(r.questionsErr.Error())
	case !r.status.Running:
		return "The project is starting."
	}
	return ""
}

func (m model) questionsPage(width int) page {
	p := page{title: "Questions", keys: "↑↓ move   Enter open   Esc back   ? help"}
	if off := m.current().off(); off != "" {
		p.text(off, 0, warnStyle, width)
		return p
	}
	p.help = "The expert sees nothing of a question that is pending until you approve it. The other issues go on meanwhile."
	i := 0
	for _, group := range m.questionGroups() {
		if len(group.list) == 0 {
			continue
		}
		p.heading(fmt.Sprintf("%s (%d)", group.title, len(group.list)))
		for _, q := range group.list {
			p.add(i == m.at, q.name(), q.Title, plainStyle, width)
			first, _, _ := strings.Cut(strings.TrimSpace(q.Text), "\n")
			p.text(cut(first, width-4), 4, dimStyle, width)
			p.text("asked "+ago(time.Since(q.AskedAt)), 4, dimStyle, width)
			i++
		}
	}
	if i == 0 {
		p.text("No questions wait for an answer.", 0, plainStyle, width)
	}
	return p
}

func (m *model) questionsKey(key string) tea.Cmd {
	listed := m.listed()
	m.at = min(m.at, max(0, len(listed)-1))
	switch {
	case m.selected(key, len(listed)):
	case key == "enter" && len(listed) > 0:
		m.question, m.screen, m.navigation, m.scroll = listed[m.at], screenQuestion, 0, 0
	case key == "esc":
		m.screen, m.at = screenProject, atQuestions
	}
	return nil
}

// questionActions returns the buttons of the open question.
func (m model) questionActions() []string {
	switch {
	case m.question.WaitsFor == waitsForApproval:
		return []string{"Approve", "Edit", "Answer myself", "Reject", "Back"}
	case m.current().yours(m.question):
		return []string{"Answer", "Back"}
	}
	return []string{"Answer myself", "Back"}
}

func (m model) questionPage(width int) page {
	q := m.question
	p := page{title: q.name(), keys: "←→ move   Enter select   ↑↓ scroll   Esc back"}
	p.text(q.Title, 0, titleStyle, width)
	p.text("asked "+ago(time.Since(q.AskedAt)), 0, dimStyle, width)
	if q.URL != "" {
		p.text(q.URL, 0, dimStyle, width)
	}
	p.lines = append(p.lines, "")
	p.text(strings.TrimSpace(q.Text), 0, plainStyle, width)
	switch q.WaitsFor {
	case waitsForApproval:
		p.help = "Approve sends it to the expert in a comment, and Edit lets you change it first. Reject returns it to the agent with your guidance."
	case waitsForOwner:
		p.help = "Only you see this question. Your answer goes to the agent, not to the board."
	default:
		p.help = "It is in a comment on the issue, and can be answered there too."
	}
	return p
}

func (m *model) questionKey(key string) tea.Cmd {
	buttons := m.questionActions()
	switch key {
	case "up", "down":
		m.scrollBy(map[string]int{"up": -1, "down": 1}[key])
	case "right", "tab":
		m.navigation = m.navigation%len(buttons) + 1
	case "left", "shift+tab":
		m.navigation = (max(m.navigation, 1)-2+len(buttons))%len(buttons) + 1
	case "esc":
		m.screen, m.navigation = screenQuestions, 0
	case "enter":
		if m.navigation == 0 {
			return nil
		}
		switch buttons[m.navigation-1] {
		case "Approve":
			return m.resolve(actionApprove, "")
		case "Edit":
			m.write(actionApprove, m.question.Text)
		case "Reject":
			m.write(actionReject, "")
		case "Back":
			m.screen, m.navigation = screenQuestions, 0
		default:
			m.write(actionAnswer, "")
		}
	}
	return nil
}

// write opens the text that goes with an action.
func (m *model) write(action, text string) {
	m.action, m.editor, m.screen, m.navigation, m.scroll = action, newEditor(text), screenWrite, 0, 0
}

func (m model) writePage(width int) page {
	p := page{keys: "Enter new line   Tab to the buttons   Ctrl+U clear   Esc back   F1 help"}
	switch m.action {
	case actionApprove:
		p.title, p.help = "Edit the question", "Send approves the question in these words: the expert gets it in a comment."
	case actionReject:
		p.title, p.help = "Guidance for the agent", "The expert never sees the question. The agent continues with what you write here."
	default:
		p.title, p.help = "Your answer", "It goes to the agent, which continues with it."
		p.text(strings.TrimSpace(m.question.Text), 0, dimStyle, width)
		p.lines = append(p.lines, "")
	}
	e := m.editor
	e.width = width - 1
	lines, at := e.view()
	p.from = len(p.lines) + at
	p.to = p.from + 1
	p.lines = append(p.lines, lines...)
	return p
}

func (m *model) writeKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	switch {
	case key == "esc":
		m.screen, m.navigation = screenQuestion, 0
	case key == "tab":
		m.navigation = (m.navigation + 1) % 3
	case key == "shift+tab":
		m.navigation = (m.navigation + 2) % 3
	case m.navigation == 0:
		m.editor.width = m.panelWidth() - 1
		m.editor.key(msg)
	case key == "left" || key == "right":
		m.navigation = 3 - m.navigation
	case key == "up":
		m.navigation = 0
	case key == "enter" && m.navigation == 2:
		m.screen, m.navigation = screenQuestion, 0
	case key == "enter":
		text := m.editor.value()
		if text == "" {
			m.problem, m.navigation = "Write a text first.", 0
			return nil
		}
		return m.resolve(m.action, text)
	}
	return nil
}

func (m *model) resolve(action, text string) tea.Cmd {
	ctx, live, port, q := m.ctx, m.opts.Live, m.stored.Port, m.question
	return m.do("Sending...", func() (func(*model) tea.Cmd, error) {
		return func(m *model) tea.Cmd {
			m.screen, m.at, m.navigation = screenQuestions, 0, 0
			m.notice = q.name() + ": the answer is on its way to the agent."
			switch action {
			case actionApprove:
				m.notice = q.name() + ": approved. Sortie sends it to the expert now."
			case actionReject:
				m.notice = q.name() + ": rejected. The agent continues with your guidance."
			}
			return m.look
		}, live.Resolve(ctx, port, q, action, text)
	})
}

// workMsg is a new look at the issues of the project in repo.
type workMsg struct {
	repo  string
	state State
	err   error
}

// readWork asks the running Sortie for its issues.
func (m model) readWork() tea.Msg {
	state, err := m.opts.Live.State(m.ctx, m.stored.Port)
	return workMsg{m.repo, state, err}
}

// openIssues reads the issues from the running Sortie, and the finished ones
// from the board, where a person moves them on.
func (m *model) openIssues() tea.Cmd {
	ctx, connect, stored, on, read := m.ctx, m.opts.Connect, m.stored, m.current().status.On, m.readWork
	return m.do("Reading the issues...", func() (func(*model) tea.Cmd, error) {
		work := workMsg{}
		if on {
			work, _ = read().(workMsg)
		}
		var finished []domain.Issue
		tracker, err := connect(stored)
		if err == nil {
			finished, err = tracker.FetchIssuesByStates(ctx, []string{stored.Delivered()})
		}
		return func(m *model) tea.Cmd {
			m.work, m.workErr, m.finished, m.finishedErr = work.state, work.err, finished, err
			m.screen, m.scroll = screenIssues, 0
			return nil
		}, nil
	})
}

func (m *model) issuesKey(key string) tea.Cmd {
	switch key {
	case "up", "down":
		m.scrollBy(map[string]int{"up": -1, "down": 1}[key])
	case "r":
		return m.openIssues()
	case "esc":
		m.screen, m.at, m.scroll = screenProject, atIssues, 0
	}
	return nil
}

func (m model) issuesPage(width int) page {
	p := page{title: "Issues", keys: "↑↓ scroll   r read again   Esc back   ? help"}
	r := m.current()
	asked := make([]Work, 0, len(r.questions))
	seen := map[string]bool{}
	for _, q := range r.questions {
		who := "waits for the expert"
		switch {
		case q.WaitsFor == waitsForApproval:
			who = "waits for your approval, in Questions"
		case r.yours(q):
			who = "waits for your answer, in Questions"
		}
		asked = append(asked, Work{Issue: q.Issue, Display: q.Display, Title: q.Title, Status: who})
		seen[q.Issue] = true
	}
	var publishing, stopped []Work
	for _, w := range m.work.Parked {
		switch {
		case w.Reason == "publishing":
			publishing = append(publishing, w)
		case !seen[w.Issue]:
			stopped = append(stopped, w)
		}
	}
	finished := make([]Work, len(m.finished))
	for i, issue := range m.finished {
		finished[i] = Work{Issue: issue.Identifier, Display: issue.DisplayID, Title: issue.Title}
	}

	switch {
	case !r.status.On:
		p.text("The project is off: this is only what the board says.", 0, warnStyle, width)
	case m.workErr != nil:
		p.text(redact.Mask(m.workErr.Error()), 0, warnStyle, width)
	}
	const most = 30
	total := 0
	for _, group := range []struct {
		title string
		list  []Work
		style lipgloss.Style
	}{
		{"Working", slices.Concat(m.work.Running, m.work.Retrying, m.work.Between, m.work.Pending), goodStyle},
		{"Waiting for an answer", asked, warnStyle},
		{"Publishing", publishing, selectedStyle},
		{"Stopped", slices.Concat(stopped, m.work.Exhausted), errorStyle},
		{"Not started yet", m.work.Held, dimStyle},
		{"Finished, in " + m.stored.Delivered(), finished, plainStyle},
	} {
		if len(group.list) == 0 {
			continue
		}
		total += len(group.list)
		p.heading(fmt.Sprintf("%s (%d)", group.title, len(group.list)))
		for i, w := range group.list {
			if i == most {
				p.text(fmt.Sprintf("and %d more", len(group.list)-most), 2, dimStyle, width)
				break
			}
			name := w.Display
			if name == "" {
				name = w.Issue
			}
			p.add(false, name, w.Title, plainStyle, width)
			if w.Status != "" {
				p.text(w.Status, 4, group.style, width)
			}
			if why := cmp.Or(w.Setup, w.Missing); why != "" {
				p.text(why, 4, plainStyle, width)
				p.text("Then remove the label "+w.Label+" from the issue.", 4, dimStyle, width)
			}
		}
	}
	if m.finishedErr != nil {
		p.heading("")
		p.text("The finished ones could not be read: "+redact.Mask(m.finishedErr.Error()), 0, warnStyle, width)
	} else if total == 0 {
		p.text("No issue is at work, waits, or is finished.", 0, plainStyle, width)
	}
	return p
}

// readQuestions fills in what waits in a project that is running.
func (r *row) readQuestions(ctx context.Context, live Live) {
	if r.err == nil && r.status.On && r.status.Running {
		r.questions, r.questionsErr = live.Questions(ctx, r.settings.Port)
	}
}
