package setup

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/project"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/service"
)

// Every color has one meaning, and always comes with a word or a symbol, so
// that the screen reads the same without colors.
var (
	titleStyle    = lipgloss.NewStyle().Bold(true)
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("14"))
	buttonStyle   = selectedStyle.Reverse(true)
	linkStyle     = lipgloss.NewStyle().Underline(true).UnderlineSpaces(true)
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errorStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	warnStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	goodStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	plainStyle    = lipgloss.NewStyle()
	roleStyles    = map[project.Role]lipgloss.Style{
		project.RoleNone:      dimStyle,
		project.RoleStart:     goodStyle,
		project.RoleWorking:   lipgloss.NewStyle().Foreground(lipgloss.Color("12")),
		project.RoleQuestion:  warnStyle,
		project.RoleReview:    lipgloss.NewStyle().Foreground(lipgloss.Color("13")),
		project.RolePublished: lipgloss.NewStyle().Foreground(lipgloss.Color("14")),
		project.RoleDone:      lipgloss.NewStyle().Foreground(lipgloss.Color("7")),
	}
)

const (
	widest     = 110 // longer lines are hard to read
	unmeasured = 400 // the width until the terminal says its own
	menuWidth  = 20
	menuFrom   = 84 // narrower or lower terminals get the menu in one line
	menuHeight = 22
	labelWidth = 20
	leastRows  = 4 // of the panel
)

// page is what a screen shows in its panel.
type page struct {
	title    string
	lines    []string
	from, to int // the selected lines, which stay in sight
	help     string
	keys     string
}

// add appends a label and its value, wrapped to width. The selected one is
// marked, and kept in sight.
func (p *page) add(selected bool, label, value string, style lipgloss.Style, width int) {
	marker, labelStyle := "  ", plainStyle
	if selected {
		marker, labelStyle, p.from = "> ", selectedStyle, len(p.lines)
	}
	column := min(max(labelWidth, lipgloss.Width(label)+1), max(10, width-24))
	label = cut(label, column-1)
	for i, line := range wrap(value, width-column-2) {
		if i > 0 {
			marker, label = "  ", ""
		}
		p.lines = append(p.lines, labelStyle.Render(marker+pad(label, column))+style.Render(line))
	}
	if selected {
		p.to = len(p.lines)
	}
}

// text appends wrapped lines under the values.
func (p *page) text(text string, indent int, style lipgloss.Style, width int) {
	for _, line := range wrap(text, width-indent) {
		p.lines = append(p.lines, strings.Repeat(" ", indent)+style.Render(line))
	}
}

func (p *page) heading(text string) {
	if len(p.lines) > 0 {
		p.lines = append(p.lines, "")
	}
	if text != "" {
		p.lines = append(p.lines, titleStyle.Render(strings.ToUpper(text)))
	}
}

func wrap(text string, width int) []string {
	return strings.Split(lipgloss.Wrap(strings.ReplaceAll(text, "\t", "  "), max(width, 8), ""), "\n")
}

func pad(text string, width int) string {
	return text + strings.Repeat(" ", max(0, width-lipgloss.Width(text)))
}

// cut shortens text to width.
func cut(text string, width int) string {
	if lipgloss.Width(text) <= width {
		return text
	}
	return lipgloss.NewStyle().MaxWidth(width-1).Render(text) + "…"
}

func button(label string, selected bool) string {
	if selected {
		return buttonStyle.Render("> " + label + "  ")
	}
	return "[ " + label + " ]"
}

// box draws a border with a title around lines of at most width-4.
func box(title string, lines []string, width int) []string {
	title = cut(title, width-6)
	out := []string{dimStyle.Render("╭─ ") + titleStyle.Render(title) + dimStyle.Render(" "+strings.Repeat("─", max(0, width-5-lipgloss.Width(title)))+"╮")}
	for _, line := range lines {
		out = append(out, dimStyle.Render("│ ")+pad(cut(line, width-4), width-4)+dimStyle.Render(" │"))
	}
	return append(out, dimStyle.Render("╰"+strings.Repeat("─", width-2)+"╯"))
}

// fit returns the rows of lines that show the ones from first on, and says
// where there are more.
func fit(lines []string, first, rows int) []string {
	if rows <= 0 || len(lines) <= rows {
		return lines
	}
	first = min(max(first, 0), len(lines)-rows)
	out := slices.Clone(lines[first : first+rows])
	if first > 0 {
		out[0] = dimStyle.Render("↑ more")
	}
	if first+rows < len(lines) {
		out[rows-1] = dimStyle.Render("↓ more")
	}
	return out
}

func (m model) View() tea.View {
	content, _ := m.compose()
	view := tea.NewView(content)
	view.AltScreen = true
	return view
}

// layout returns the width of the screen, whether it is of a section, and
// whether the menu goes beside the panel.
func (m model) layout() (width int, inSection, side bool) {
	width = unmeasured
	if m.width > 0 {
		width = min(max(m.width, 30), widest)
	}
	inSection = m.screen >= screenBoard || m.screen == screenAdvice
	return width, inSection, inSection && !m.help && width >= menuFrom && (m.height == 0 || m.height >= menuHeight)
}

// panelWidth returns how long the lines of the panel can be.
func (m model) panelWidth() int {
	width, _, side := m.layout()
	if side {
		width -= menuWidth + 1
	}
	return width - 4
}

// compose lays the screen out for the size of the terminal. It also returns
// how far the panel can be scrolled.
func (m model) compose() (content string, most int) {
	width, inSection, side := m.layout()
	panel := m.panelWidth() + 4
	p := m.page(panel - 4)
	top := []string{m.header(width), ""}
	if inSection && !side && !m.help {
		top = append(top, m.steps(width), "")
	}
	bottom := []string{""}
	if buttons := m.buttons(); len(buttons) > 0 && m.picker == nil && !m.help && m.cancel == nil {
		var row []string
		for i, label := range buttons {
			row = append(row, button(label, m.navigation == i+1))
		}
		if line := "  " + strings.Join(row, "   "); lipgloss.Width(line) <= width {
			row = []string{line}
		} else {
			for i := range row {
				row[i] = "  " + row[i]
			}
		}
		bottom = append(bottom, row...)
		bottom = append(bottom, "")
	}
	var status []string
	switch {
	case m.busy != "" && m.cancel == nil:
		status = styled("… "+m.busy, selectedStyle, width)
	case m.problem != "" && !m.besideQuestion():
		status = styled("! "+m.problem, errorStyle, width)
	case m.notice != "":
		status = styled("✓ "+m.notice, goodStyle, width)
	}
	keys := hints(p.keys, width)
	help := styled(p.help, plainStyle, width)

	rows := 0
	if m.height > 0 {
		// The explanation makes room for the questions in a low terminal.
		for {
			rows = m.height - len(top) - 2 - len(bottom) - len(help) - len(status) - len(keys)
			if rows >= leastRows || len(help) == 0 {
				break
			}
			help = help[:len(help)-1]
		}
		rows = max(rows, leastRows)
		most = max(0, len(p.lines)-rows)
	}
	first := p.from - rows/3
	if p.to-first > rows {
		first = min(p.from-1, p.to-rows+1)
	}
	if m.help || m.screen == screenAdvice || m.screen == screenQuestion || m.screen == screenIssues {
		first = min(m.scroll, most)
	}
	body := box(p.title, fit(p.lines, first, rows), panel)
	if side {
		menu := m.menu()
		for len(menu) < len(body)-2 {
			menu = append(menu, "")
		}
		for len(body) < len(menu)+2 { // a short panel is as high as the menu
			body = slices.Insert(body, len(body)-1, dimStyle.Render("│ ")+pad("", panel-4)+dimStyle.Render(" │"))
		}
		for i, line := range box("Sections", menu, menuWidth) {
			body[i] = line + " " + body[i]
		}
	}
	return strings.Join(slices.Concat(top, body, bottom, help, status, keys), "\n"), most
}

// hints wraps the keys without parting one from what it does.
func hints(keys string, width int) []string {
	var lines []string
	line := ""
	for hint := range strings.SplitSeq(keys, "   ") {
		if line != "" && lipgloss.Width(line+"   "+hint) > width {
			lines, line = append(lines, dimStyle.Render(line)), ""
		}
		if line != "" {
			line += "   "
		}
		line += hint
	}
	return append(lines, dimStyle.Render(line))
}

func styled(text string, style lipgloss.Style, width int) []string {
	if text == "" {
		return nil
	}
	lines := wrap(text, width)
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return lines
}

// besideQuestion reports whether the problem is shown next to its question.
func (m model) besideQuestion() bool {
	return m.inForm() && m.picker == nil && !m.help && m.form.about(m.problem) >= 0
}

func (m model) header(width int) string {
	left := selectedStyle.Render("Sortie " + m.opts.Version)
	if m.screen == screenHome || m.screen == screenFolder {
		return left
	}
	left += "  " + titleStyle.Render(filepath.Base(m.repo))
	if !m.saved {
		return lipgloss.NewStyle().MaxWidth(width).Render(left + dimStyle.Render("  new project"))
	}
	r := m.current()
	text, style := r.state(time.Now())
	if r.err != nil || r.status.Problem != "" {
		text = "needs attention" // the summary says what is wrong
	}
	left += "  " + style.Render(r.mark()+" "+text)
	if count, yours := r.count(); yours {
		left += "  " + warnStyle.Render("Questions: "+count)
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(left)
}

// section returns the one the screen belongs to.
func (m model) section() screen {
	s := m.screen
	if s == screenAdvice {
		s = m.advised
	}
	if s > screenHours {
		return screenRepositories
	}
	return s
}

// step returns the symbol of a section: here, answered, or to be answered.
func (m model) step(s screen) (string, lipgloss.Style) {
	switch {
	case s == m.section():
		return "▸", selectedStyle
	case m.saved || s < m.reached:
		return "✓", goodStyle
	}
	return "○", dimStyle
}

func (m model) menu() []string {
	var lines []string
	for s := screenBoard; s <= screenHours; s++ {
		mark, style := m.step(s)
		name := sectionNames[s]
		if s == m.section() {
			name = selectedStyle.Render(name)
		}
		lines = append(lines, style.Render(mark)+" "+name)
	}
	return lines
}

// steps is the menu in one line.
func (m model) steps(width int) string {
	if line := strings.Join(m.menu(), "  "); lipgloss.Width(line) <= width {
		return line
	}
	var marks []string
	for s := screenBoard; s <= screenHours; s++ {
		mark, style := m.step(s)
		marks = append(marks, style.Render(mark))
	}
	return strings.Join(marks, " ") + "  " + selectedStyle.Render(sectionNames[m.section()])
}

// buttons returns the actions of the screen. The last one leaves it.
func (m model) buttons() []string {
	switch m.screen {
	case screenHome, screenProject, screenQuestions, screenIssues:
		return nil
	case screenQuestion:
		return m.questionActions()
	case screenWrite:
		return []string{"Send", "Back"}
	case screenComplete:
		return []string{"View summary", "Exit"}
	case screenStart:
		return []string{"Switch on", "Back"}
	case screenAdvice:
		if m.advice.CI != "" {
			return []string{"Use it", "Use it and create the CI file", "Keep mine"}
		}
		return []string{"Use it", "Keep mine"}
	case screenRepository, screenRelated:
		return []string{"Accept", "Back"}
	case screenFolder:
		return []string{"Continue", "Back"}
	}
	if m.saved || m.screen == screenHours {
		return []string{"Save", "Back"}
	}
	return []string{"Continue", "Back"}
}

func (m model) page(width int) page {
	switch {
	case m.help:
		return helpPage(width)
	case m.cancel != nil:
		return m.waitPage(width)
	case m.picker != nil:
		return m.picker.page()
	}
	var p page
	switch m.screen {
	case screenHome:
		p = m.homePage(width)
	case screenProject:
		p = m.projectPage(width)
	case screenComplete:
		p = page{title: "Setup complete", keys: "←→ move   Enter select   Esc exit"}
		p.text("✓ "+filepath.Base(m.repo)+": configuration saved.", 0, goodStyle, width)
		p.lines = append(p.lines, "")
		p.text("Daemon off. In the summary, choose Start daemon when you want Sortie to begin taking issues.", 0, plainStyle, width)
	case screenStart:
		p = m.startPage(width)
	case screenAdvice:
		p = m.advicePage(width)
	case screenQuestions:
		p = m.questionsPage(width)
	case screenQuestion:
		p = m.questionPage(width)
	case screenWrite:
		p = m.writePage(width)
	case screenIssues:
		p = m.issuesPage(width)
	case screenFolder:
		p = m.formPage(width)
		p.title = "Add a project"
	case screenStates:
		p = m.statesPage(width)
	case screenRepositories:
		p = m.repositoriesPage(width)
	default:
		p = m.formPage(width)
	}
	if m.screen >= screenBoard {
		p.title = m.sectionTitle()
		if !m.saved && m.screen <= screenHours {
			p.title = fmt.Sprintf("Step %d of %d: %s", m.screen-screenBoard+1, len(sectionNames), p.title)
		}
	}
	if m.navigation > 0 && m.screen != screenQuestion && m.screen != screenWrite && m.screen != screenComplete && m.screen != screenStart && m.screen != screenAdvice {
		p.keys, p.help = "↑↓ move   ←→ other button   Enter select   Esc back   ? help", ""
	}
	return p
}

func helpPage(width int) page {
	p := page{title: "Help", keys: "↑↓ scroll   Any other key closes this help"}
	p.heading("Keys")
	for _, line := range [][2]string{
		{"↑ ↓ or Tab", "Move between questions and buttons"},
		{"← →", "Change a choice"},
		{"Enter", "Open a choice, press a button, or go on from a text"},
		{"Ctrl+U", "Clear a text"},
		{"Esc", "Go back"},
		{"F1, or ?", "This help. In a text, ? is a letter: use F1"},
		{"Ctrl+C", "Leave Sortie. Projects that are on keep working"},
	} {
		p.add(false, line[0], line[1], plainStyle, width)
	}
	p.heading("Symbols")
	for _, line := range []struct {
		mark, text string
		style      lipgloss.Style
	}{
		{">", "Selected", selectedStyle}, {"✓", "Answered", goodStyle}, {"○", "To be answered, or off", dimStyle},
		{"●", "On", goodStyle}, {"*", "Required", warnStyle}, {"!", "Needs your attention", errorStyle},
	} {
		p.lines = append(p.lines, "  "+line.style.Render(line.mark)+"  "+line.text)
	}
	return p
}

// waitPage shows a wait that can be stopped.
func (m model) waitPage(width int) page {
	p := page{title: "Suggest with AI", keys: "Esc cancel"}
	reading, repository := "how the repository is built", filepath.Base(m.adviceRepo())
	if m.advisedGuide != "" {
		reading = "the documents of the project"
		var names []string
		for _, repo := range m.guideRepos() {
			names = append(names, filepath.Base(repo))
		}
		repository = strings.Join(names, ", ")
	}
	p.text("An agent is reading "+reading+". You can cancel at any time: nothing changes until you accept.", 0, plainStyle, width)
	p.lines = append(p.lines, "")
	chosen := m.draft.Model
	if chosen == "" {
		chosen = "the one of OpenCode"
	}
	waited := time.Since(m.since)
	p.add(false, "Repository", repository, plainStyle, width)
	p.add(false, "Model", chosen, plainStyle, width)
	p.add(false, "Time", fmt.Sprintf("%s of at most %s", clock(waited), clock(adviceTimeout)), selectedStyle, width)
	return p
}

func clock(d time.Duration) string {
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

func (p *picker) page() page {
	out := page{title: "Search: " + p.query + "_", keys: "Type to search   ↑↓ move   Enter select   Esc cancel"}
	matches := p.matches()
	if len(matches) == 0 {
		out.lines = []string{warnStyle.Render("No matches")}
		return out
	}
	for pos, i := range matches {
		if pos == p.at {
			out.from, out.to = pos, pos+1
			out.lines = append(out.lines, selectedStyle.Render("> "+p.options[i]))
		} else {
			out.lines = append(out.lines, "  "+p.options[i])
		}
	}
	return out
}

func (m model) formPage(width int) page {
	p := page{keys: "↑↓ move   Type to write   Ctrl+U clear   Enter continue   Esc back   F1 help"}
	wrong, group, required := -1, "", false
	if m.problem != "" {
		wrong = m.form.about(m.problem)
	}
	for i, q := range m.form.fields {
		if !m.form.shown(q) {
			continue
		}
		selected := i == m.form.at && m.navigation == 0
		if q.group != group || q.key == keyAdvanced {
			p.heading(q.group)
			group = q.group
		}
		if selected {
			p.help = q.help
		}
		if q.button {
			label := q.label
			if q.key == keyAdvanced {
				if label = m.form.foldLabel(); lipgloss.Width(label) > width-8 {
					label = "Advanced options"
				}
			}
			if selected {
				p.from, p.to = len(p.lines), len(p.lines)+1
				p.keys = "↑↓ move   Enter select   Esc back   ? help"
			}
			p.lines = append(p.lines, "  "+button(label, selected))
			continue
		}
		label, value, style := q.label, q.value, plainStyle
		if len(q.choices) == 0 && m.form.required(q) {
			label, required = label+" *", true
		}
		if q.secret {
			value = strings.Repeat("*", min(len([]rune(value)), 24))
		}
		if value == "" {
			if value, style = q.none, dimStyle; value == "" && !selected {
				value = "(empty)"
			}
		}
		if selected {
			style = selectedStyle
			if len(q.choices) > 0 {
				value = "< " + value + " >"
				if q.typed != "" {
					value += "  (typed: " + q.typed + ")"
				}
				p.keys = "↑↓ move   ←→ change   Enter see all   Esc back   ? help"
			} else {
				value += "_"
			}
		}
		p.add(selected, label, value, style, width)
		if i == wrong {
			p.text("! "+m.problem, 2, errorStyle, width)
			if selected {
				p.to = len(p.lines)
			}
		}
		for _, line := range q.note {
			p.text(line, 2, dimStyle, width)
		}
	}
	if required {
		p.lines = append(p.lines, "", dimStyle.Render("* required"))
	}
	return p
}

// foldLabel names the questions that are behind the button.
func (f form) foldLabel() string {
	if f.open {
		return "Hide advanced options"
	}
	var names []string
	for _, q := range f.fields {
		if q.advanced && f.asked(q) {
			names = append(names, q.label)
		}
	}
	return "Advanced options: " + strings.Join(names, ", ")
}

// mark is the symbol of the state.
func (r row) mark() string {
	switch {
	case r.err != nil || r.status.On && r.status.Problem != "":
		return "!"
	case !r.status.On:
		return "○"
	}
	return "●"
}

// state says in words how the project is doing.
func (r row) state(now time.Time) (string, lipgloss.Style) {
	switch {
	case r.err != nil:
		return "error: " + redact.Mask(r.err.Error()), errorStyle
	case !r.status.On:
		return "off", dimStyle
	case r.status.Problem != "":
		return "cannot start: " + redact.Mask(r.status.Problem), errorStyle
	case !r.status.Running:
		return "starting", selectedStyle
	}
	if hours, err := schedule(r.settings); err == nil && hours != nil && !hours.Open(now) {
		return "on, outside its hours until " + hours.NextOpen(now).Format("Mon 15:04"), warnStyle
	}
	return "on", goodStyle
}

func (m model) homePage(width int) page {
	p := page{title: "Your projects", keys: "↑↓ move   Enter open   a add   x take off the list   q quit   ? help"}
	if len(m.rows) == 0 && m.busy == "" {
		p.text("No projects yet. Add one, or open Sortie inside a repository.", 0, plainStyle, width)
	}
	for i, row := range m.rows {
		text, style := row.state(time.Now())
		p.add(i == m.at, filepath.Base(row.repo), row.mark()+" "+text, style, width)
		if count, yours := row.count(); yours {
			p.text("Questions: "+count, 2, warnStyle, width)
		}
		if row.settings.Project != "" {
			p.text(row.settings.Project+" on "+row.settings.Endpoint, 2, dimStyle, width)
		}
		p.lines = append(p.lines, "")
	}
	if len(p.lines) > 0 && len(m.rows) == 0 {
		p.lines = append(p.lines, "")
	}
	if m.at == len(m.rows) {
		p.from, p.to = len(p.lines), len(p.lines)+1
	}
	p.lines = append(p.lines, "  "+button("Add a project", m.at == len(m.rows)))
	if m.newer != "" {
		p.help = warnStyle.Render("Version " + m.newer + " is available. Press u to update: the projects that are on start again with it.")
		p.keys = "u update   " + p.keys
	}
	return p
}

func (m model) projectPage(width int) page {
	s, status := m.stored, m.current()
	p := page{
		title: "Summary",
		help:  "Changes to the agent and the hours apply to the next issue. Any other change starts Sortie again; an agent at work continues where it was.",
		keys:  "↑↓ move   Enter change   s start or stop   Esc all projects   q quit   ? help",
	}
	text, style := status.state(time.Now())
	p.add(false, "Status", status.mark()+" "+text, style, width)
	p.add(false, "Folder", m.repo, plainStyle, width)
	action := "Start daemon"
	if status.status.On {
		action = "Stop daemon"
		p.add(false, "Dashboard", fmt.Sprintf("http://127.0.0.1:%d", s.Port), plainStyle, width)
		p.add(false, "Log", "journalctl --user -f -u "+service.Unit(m.repo), plainStyle, width)
	}
	questions, questionsStyle := "none", plainStyle
	if count, yours := status.count(); count != "" {
		if questions = count; yours {
			questionsStyle = warnStyle
		}
	} else if status.off() != "" {
		questions, questionsStyle = "-", dimStyle
	}
	p.add(m.at == atQuestions, "Questions", questions, questionsStyle, width)
	p.add(m.at == atIssues, "Issues", "at work, waiting, stopped, finished", plainStyle, width)
	switch m.at {
	case atQuestions:
		p.help = "Questions the agents left: the ones you approve before the expert sees them, the ones only you answer, and the ones the expert has."
	case atIssues:
		p.help = "Every issue by what happens to it now."
	}
	p.lines = append(p.lines, "")
	if m.at == atDaemon {
		p.from, p.to = len(p.lines), len(p.lines)+1
		p.help = "Start shows the issues Sortie would take, and asks before it begins. Stop affects only this project."
	}
	p.lines = append(p.lines, "  "+button(action, m.at == atDaemon))

	for i, values := range m.summary() {
		if m.height == 0 || m.height >= 34 || i == 0 {
			p.lines = append(p.lines, "")
		}
		p.add(i == m.at, sectionNames[screenBoard+screen(i)], strings.Join(values, "\n"), plainStyle, width)
	}
	return p
}

// summary returns what each section of the saved project says.
func (m model) summary() [][]string {
	s := m.stored
	or := func(value, none string) string {
		if value == "" {
			return none
		}
		return value
	}
	hours := "any time"
	if s.Schedule != nil {
		hours = strings.TrimSpace(fmt.Sprintf("%s, %s to %s %s", strings.Join(s.Schedule.Days, " "), s.Schedule.From, s.Schedule.To, s.Schedule.Timezone))
	}
	publish := "with the command sortie publish"
	if s.Publish == project.PublishAutomatic {
		var names []string
		for _, r := range s.Published(m.repo) {
			if r.ChecksOnly {
				names = append(names, "Checks of "+r.Name())
			} else {
				names = append(names, "CI of "+or(r.CIRepository, s.CI))
			}
		}
		publish = "automatic, confirmed by " + strings.Join(names, ", then ")
	}
	issues := []string{"every issue"}
	if s.OnlyMine {
		issues[0] = "only my issues"
	}
	if s.ExcludeLabel != "" {
		issues = append(issues, "skips label "+s.ExcludeLabel)
	}
	work, repositories := []string{strings.Join(issues, ", ")}, "this one"
	if len(s.Repositories) > 0 {
		repositories = summary(s.Repositories)
	} else {
		work = append(work, "to "+s.Branch, "checks: "+s.Checks)
	}
	if project.StateFor(s.States, project.RoleQuestion) != "" {
		questions := "every question to " + s.Expert
		switch s.QuestionMode {
		case config.QuestionsOwner:
			questions = "you answer every question"
		case config.QuestionsReview:
			questions = "business questions to " + s.Expert + ", once you approve them"
		case config.QuestionsDirect:
			questions = "business questions to " + s.Expert + ", directly"
		}
		work = append(work, questions)
	}
	if len(s.Variables) > 0 {
		work = append(work, "variables: "+strings.Join(slices.Sorted(maps.Keys(s.Variables)), ", "))
	}
	return [][]string{
		{s.Project + " on " + s.Endpoint, "token " + s.TokenVar + " in " + s.EnvFile},
		{strings.Join(project.StatesFor(s.States, project.RoleStart, project.RoleWorking), ", ") + " to " + s.Delivered()},
		{or(s.Orchestrator, "default orchestrator") + ", " + fmt.Sprintf("%d at once", s.AtOnce), "model " + or(s.Model, "of the orchestrator")},
		{repositories},
		work,
		{publish},
		{hours},
	}
}

func (m model) startPage(width int) page {
	p := page{title: "Switch on " + filepath.Base(m.repo), keys: "←→ move   Enter select   Esc back"}
	if len(m.ready) == 0 {
		p.text("No issue is ready now. Sortie will wait for the first one.", 0, plainStyle, width)
		return p
	}
	most := 12
	if m.height > 0 {
		most = max(1, min(most, m.height-14))
	}
	p.text(fmt.Sprintf("Issues Sortie would take now, %d at once. One that depends on another waits for it:", m.stored.AtOnce), 0, plainStyle, width)
	p.lines = append(p.lines, "")
	for i, issue := range m.ready {
		if i == most {
			p.text(fmt.Sprintf("and %d more", len(m.ready)-most), 2, warnStyle, width)
			break
		}
		p.add(false, issue.Identifier, issue.Title, plainStyle, width)
	}
	return p
}

// advicePage compares the suggestion with the answers of the open questions.
func (m model) advicePage(width int) page {
	p := page{title: "What the agent suggests", keys: "←→ move   Enter select   Esc keep mine   ↑↓ scroll"}
	if m.advice.Reason != "" {
		p.text(m.advice.Reason, 0, dimStyle, width)
	}
	type answer struct{ key, label, value string }
	answers := []answer{{keyBranch, "Shared branch", m.advice.Branch}, {keyInstall, "Install", m.advice.Install}, {keyChecks, "Checks", m.advice.Checks}}
	switch m.advisedGuide {
	case keyGuide:
		answers = []answer{{keyGuide, "Delivery guide", m.advice.Guide}}
	case keyQuestionGuide:
		answers = []answer{{keyQuestionGuide, "Question guide", m.advice.Guide}}
	}
	for _, q := range answers {
		p.heading(q.label)
		now := m.form.value(q.key)
		suggested, style := q.value, goodStyle
		switch suggested {
		case "":
			suggested, style = "nothing: your answer stays", dimStyle
		case now:
			suggested, style = "the same", dimStyle
		}
		if now == "" {
			now = "(empty)"
		}
		p.add(false, "Now", now, plainStyle, width)
		p.add(false, "Suggested", suggested, style, width)
	}
	if suggested := m.advice.confirmation(); suggested != "" {
		p.heading("Confirm with")
		now, style := m.confirmed(), goodStyle
		if suggested == now {
			suggested, style = "the same", dimStyle
		}
		p.add(false, "Now", now, plainStyle, width)
		p.add(false, "Suggested", suggested, style, width)
		if m.advice.confirmation() == confirmChecks {
			p.text("No CI was found for the shared branch. The Checks run on this computer, which is no clean environment, so they are less safe than a CI.", 0, dimStyle, width)
		}
	}
	if m.advice.CI != "" {
		p.heading("")
		p.text("The agent also suggests a new CI. With it, a publish is confirmed by the CI:", 0, warnStyle, width)
		p.text(strings.TrimSpace(m.advice.CI), 2, dimStyle, width)
	}
	return p
}

func (m model) statesPage(width int) page {
	p := page{keys: "↑↓ move   ←→ change   Enter see all   Esc back   ? help"}
	column := labelWidth - 1
	for _, state := range m.draft.States {
		column = max(column, lipgloss.Width(state.Name))
	}
	for i, state := range m.draft.States {
		selected, use := i == m.at && m.navigation == 0, state.Role.String()
		if selected {
			use, p.help = "< "+use+" >", state.Role.Help()
		}
		p.add(selected, pad(state.Name, column), use, roleStyles[state.Role], width)
	}
	return p
}

func (m model) repositoriesPage(width int) page {
	p := page{
		help: "Each issue gets a copy of every repository in use, placed as they are on this computer. Sortie publishes the ones it changed in this order, each once the one before is confirmed: put first the one the others need.",
		keys: "↑↓ move   Enter open   u/d change the order   x take off the list   Esc back   ? help",
	}
	order := 0
	for i, r := range m.list {
		number := "-"
		if r.Use == project.UseEdit {
			order++
			number = fmt.Sprintf("%d.", order)
		}
		name := r.Source
		if rel, err := filepath.Rel(m.repo, r.Source); err == nil && filepath.IsLocal(rel) && rel != "." {
			name = rel
		} else if room := width - 28; lipgloss.Width(name) > room {
			name = "…/" + filepath.Base(name)
		}
		style := plainStyle
		if r.Use == project.UseNone {
			style = dimStyle
		}
		p.add(i == m.at && m.navigation == 0, number+" "+name, r.Use, style, width)
		switch problem := r.Problem(); {
		case r.Use == project.UseNone:
		case problem != "" && !m.single():
			p.text("! "+problem, 5, errorStyle, width)
		case m.noCI[r.Source]:
			p.text("! no CI on "+r.Branch+": open it and choose what confirms a publish", 5, errorStyle, width)
		default:
			where := r.Branch
			if r.Use == project.UseEdit && r.Checks != "" {
				where += ", checks: " + r.Checks
			}
			if r.Use == project.UseEdit && r.ChecksOnly {
				where += ", without CI"
			}
			p.text(where, 5, dimStyle, width)
		}
		if r.Use != project.UseNone || i+1 == len(m.list) || m.list[i+1].Use != project.UseNone {
			p.lines = append(p.lines, "") // unused ones can be many, and stay together
		}
	}
	selected := m.at == len(m.list) && m.navigation == 0
	if selected {
		p.from, p.to = len(p.lines), len(p.lines)+1
	}
	p.lines = append(p.lines, "  "+button("Add another folder", selected))
	return p
}
