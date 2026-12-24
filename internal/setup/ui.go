package setup

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sortie-ai/sortie/internal/agent/procutil"
	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/redact"
)

// Setting is a value known before the assistant starts. One with a Value is
// shown with its Source and cannot be edited.
type Setting struct{ Value, Source string }

// Options configures the assistant.
type Options struct {
	Kind                     string
	Endpoint, Project, Token Setting
	Comment                  string // initial publish comment

	// Connect builds the tracker adapter for the plan's connection.
	Connect func(Plan) (domain.TrackerAdapter, error)
	// Write saves the accepted plan.
	Write func(Plan) error
}

// Run shows the assistant until the person accepts the summary and Write
// succeeds, which returns true, or cancels, which returns false.
func Run(ctx context.Context, opts Options) (bool, error) {
	final, err := tea.NewProgram(newModel(ctx, opts), tea.WithContext(ctx)).Run()
	if err != nil {
		if errors.Is(err, tea.ErrInterrupted) || ctx.Err() != nil {
			return false, nil
		}
		return false, err
	}
	m, ok := final.(model)
	return ok && m.done, nil
}

type screen int

const (
	screenConnection screen = iota
	screenStates
	screenDetails
	screenSummary
)

const (
	keyEndpoint   = "endpoint"
	keyProject    = "project"
	keyToken      = "token"
	keyExpert     = "expert"
	keyRepository = "repository"
	keyBranch     = "branch"
	keyChecks     = "checks"
	keyComment    = "comment"
	keyOnlyMine   = "only-mine"
	keyModel      = "model"
)

type field struct {
	key, label, help string
	value            string
	source           string // where a fixed value comes from
	secret           bool
	optional         bool
	toggle           bool // value is "yes" or "no"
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

func (f form) problem() string {
	for _, field := range f.fields {
		if !field.optional && strings.TrimSpace(field.value) == "" {
			return field.label + ": fill in this field"
		}
	}
	return ""
}

// move selects the next field that can be edited.
func (f *form) move(step int) {
	for range f.fields {
		f.at = (f.at + step + len(f.fields)) % len(f.fields)
		if f.fields[f.at].source == "" {
			return
		}
	}
}

func (f *form) edit(msg tea.Msg) {
	field := &f.fields[f.at]
	if field.source != "" {
		return
	}
	var text string
	switch msg := msg.(type) {
	case tea.PasteMsg:
		text = msg.Content
	case tea.KeyPressMsg:
		switch key := msg.String(); {
		case field.toggle && (key == "left" || key == "right" || key == "space"):
			field.value = map[string]string{"yes": "no", "no": "yes"}[field.value]
			return
		case key == "ctrl+u" && !field.toggle:
			field.value = ""
			return
		case key == "backspace" && !field.toggle:
			if runes := []rune(field.value); len(runes) > 0 {
				field.value = string(runes[:len(runes)-1])
			}
			return
		}
		text = msg.Text
	}
	if !field.toggle {
		field.value += strings.Map(func(r rune) rune {
			if r < ' ' || r == 0x7f {
				return -1
			}
			return r
		}, text)
	}
}

type board interface {
	domain.TrackerAdapter
	domain.BoardReader
}

type model struct {
	ctx        context.Context
	opts       Options
	screen     screen
	connection form
	form       form // project details
	board      board
	states     []StateRole
	at         int // selected state
	busy       string
	problem    string
	done       bool
	width      int
	height     int
}

type connectedMsg struct {
	board  board
	states []domain.BoardState
	err    error
}

type checkedMsg struct {
	repository string
	err        error
}

type writtenMsg struct{ err error }

func newModel(ctx context.Context, opts Options) model {
	fixed := func(key, label, help string, setting Setting) field {
		f := field{key: key, label: label, help: help, value: setting.Value}
		if setting.Value != "" {
			f.source = setting.Source
		}
		return f
	}
	m := model{ctx: ctx, opts: opts, connection: form{fields: []field{
		fixed(keyEndpoint, "Site", "Address of the tracker, for example https://your-team.atlassian.net", opts.Endpoint),
		fixed(keyProject, "Project", "Project key, the part before the dash in an issue number.", opts.Project),
		fixed(keyToken, "Token", "Jira Cloud: your email, a colon, and an API token. It is saved outside the workflow file.", opts.Token),
	}}}
	m.connection.fields[2].secret = true
	if m.connection.fields[0].source != "" {
		m.connection.move(1)
	}
	return m
}

func (m model) Init() tea.Cmd { return nil }

// openDetails builds the questions the chosen roles need, keeping the answers
// already given.
func (m *model) openDetails() {
	old := m.form
	m.form = form{}
	add := func(f field) {
		if i := slices.IndexFunc(old.fields, func(o field) bool { return o.key == f.key }); i >= 0 {
			f.value = old.fields[i].value
		}
		m.form.fields = append(m.form.fields, f)
	}
	if stateFor(m.states, RoleQuestion) != "" {
		add(field{key: keyExpert, label: "Expert", help: "Full name or email of the person who answers the agents' questions."})
	}
	add(field{key: keyRepository, label: "Repository", help: "Folder of your local clone. Each issue gets its own worktree of it."})
	add(field{key: keyBranch, label: "Shared branch", help: "Branch on origin that work starts from and is published to, for example staging."})
	if stateFor(m.states, RolePublished) != "" {
		add(field{key: keyChecks, label: "Checks", help: "Command that must pass before a publish, for example: npm ci && npm test"})
		add(field{key: keyComment, label: "Publish comment", help: "Comment left on the issue after a publish. Keep {{ .merge }}, the commit.", value: m.opts.Comment})
	}
	if m.board != nil && m.board.OwnIssuesFilter() != "" {
		add(field{key: keyOnlyMine, label: "Only my issues", help: "Work only on issues assigned to the owner of the token.", value: "yes", toggle: true})
	}
	add(field{key: keyModel, label: "Model", help: "Model id for OpenCode, for example anthropic/claude-sonnet-5. Empty uses its default.", optional: true})
	m.screen = screenDetails
}

func (m model) plan() Plan {
	plan := Plan{
		Kind:       m.opts.Kind,
		Endpoint:   strings.TrimRight(m.connection.value(keyEndpoint), "/"),
		Project:    m.connection.value(keyProject),
		Token:      m.connection.value(keyToken),
		States:     m.states,
		Expert:     m.form.value(keyExpert),
		Repository: m.form.value(keyRepository),
		Branch:     m.form.value(keyBranch),
		Checks:     m.form.value(keyChecks),
		Comment:    m.form.value(keyComment),
		Model:      m.form.value(keyModel),
	}
	if m.board != nil && m.form.value(keyOnlyMine) == "yes" {
		plan.QueryFilter = m.board.OwnIssuesFilter()
	}
	return plan
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case connectedMsg:
		m.busy = ""
		if msg.err != nil {
			m.problem = redact.Mask(msg.err.Error())
			break
		}
		m.board, m.states, m.at, m.screen = msg.board, Suggest(msg.states), 0, screenStates
	case checkedMsg:
		m.busy = ""
		if msg.err != nil {
			m.problem = redact.Mask(msg.err.Error())
			break
		}
		for i := range m.form.fields {
			if m.form.fields[i].key == keyRepository {
				m.form.fields[i].value = msg.repository
			}
		}
		m.screen = screenSummary
	case writtenMsg:
		m.busy = ""
		if msg.err != nil {
			m.problem = redact.Mask(msg.err.Error())
			break
		}
		m.done = true
		return m, tea.Quit
	case tea.PasteMsg:
		if form := m.currentForm(); form != nil && m.busy == "" {
			form.edit(msg)
		}
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		if m.busy == "" {
			m.problem = ""
			return m.key(msg)
		}
	}
	return m, nil
}

func (m *model) currentForm() *form {
	switch m.screen {
	case screenConnection:
		return &m.connection
	case screenDetails:
		return &m.form
	default:
		return nil
	}
}

func (m model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		return m.next()
	case "esc":
		if m.screen > screenConnection {
			m.screen--
		}
		return m, nil
	}

	if form := m.currentForm(); form != nil {
		switch msg.String() {
		case "up", "shift+tab":
			form.move(-1)
		case "down", "tab":
			form.move(1)
		default:
			form.edit(msg)
		}
		return m, nil
	}
	if m.screen == screenStates && len(m.states) > 0 {
		role := &m.states[m.at].Role
		switch msg.String() {
		case "up", "shift+tab":
			m.at = (m.at + len(m.states) - 1) % len(m.states)
		case "down", "tab":
			m.at = (m.at + 1) % len(m.states)
		case "left":
			*role = (*role + roleCount - 1) % roleCount
		case "right", "space":
			*role = (*role + 1) % roleCount
		}
	}
	return m, nil
}

// next leaves the current screen forward, once its answers hold.
func (m model) next() (tea.Model, tea.Cmd) {
	if form := m.currentForm(); form != nil {
		if m.problem = form.problem(); m.problem != "" {
			return m, nil
		}
	}
	plan := m.plan()
	switch m.screen {
	case screenConnection:
		m.busy = "Reading the board..."
		return m, func() tea.Msg { return connect(m.ctx, m.opts.Connect, plan) }
	case screenStates:
		if m.problem = rolesProblem(m.states); m.problem == "" {
			m.openDetails()
		}
		return m, nil
	case screenDetails:
		m.busy = "Checking..."
		return m, func() tea.Msg { return checkDetails(m.ctx, m.board, plan) }
	default:
		m.busy = "Writing the workflow..."
		return m, func() tea.Msg { return writtenMsg{m.opts.Write(plan)} }
	}
}

func connect(ctx context.Context, open func(Plan) (domain.TrackerAdapter, error), plan Plan) connectedMsg {
	tracker, err := open(plan)
	if err != nil {
		return connectedMsg{err: err}
	}
	reader, ok := tracker.(board)
	if !ok {
		return connectedMsg{err: ErrNoBoard}
	}
	states, err := reader.FetchBoardStates(ctx)
	if err == nil && len(states) == 0 {
		err = fmt.Errorf("project %s has no states, or the token cannot see them", plan.Project)
	}
	return connectedMsg{board: reader, states: states, err: err}
}

func checkDetails(ctx context.Context, tracker domain.TrackerAdapter, plan Plan) checkedMsg {
	if plan.Expert != "" {
		problem, err := checkExpert(ctx, tracker, plan.Expert)
		if err == nil && problem != "" {
			err = errors.New(problem)
		}
		if err != nil {
			return checkedMsg{err: fmt.Errorf("expert: %w", err)}
		}
	}
	repository, err := config.ExpandPath(plan.Repository, false)
	if err == nil {
		repository, err = filepath.Abs(repository)
	}
	if err != nil {
		return checkedMsg{err: fmt.Errorf("repository: %w", err)}
	}
	git := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repository}, args...)...) //nolint:gosec // the operator names their own repository
		result, err := procutil.RunCapture(ctx, cmd, procutil.DefaultStopGrace, procutil.CaptureParams{})
		return errors.Join(err, result.WaitErr)
	}
	if git("rev-parse", "--git-dir") != nil {
		return checkedMsg{err: fmt.Errorf("repository: %s is not a Git repository", repository)}
	}
	if git("rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+plan.Branch+"^{commit}") != nil {
		return checkedMsg{err: fmt.Errorf("shared branch: the repository has no origin/%s; if the branch is new, run git fetch first", plan.Branch)}
	}
	return checkedMsg{repository: repository}
}

var (
	titleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("13"))
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("14"))
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errorStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	roleStyles    = [roleCount]lipgloss.Style{
		RoleNone:      dimStyle,
		RoleStart:     lipgloss.NewStyle().Foreground(lipgloss.Color("10")),
		RoleWorking:   lipgloss.NewStyle().Foreground(lipgloss.Color("12")),
		RoleQuestion:  lipgloss.NewStyle().Foreground(lipgloss.Color("11")),
		RoleReview:    lipgloss.NewStyle().Foreground(lipgloss.Color("13")),
		RolePublished: lipgloss.NewStyle().Foreground(lipgloss.Color("14")),
		RoleDone:      lipgloss.NewStyle().Foreground(lipgloss.Color("7")),
	}
)

func (m model) View() tea.View {
	var title, body, help, keys string
	switch m.screen {
	case screenConnection:
		title, keys = "1 of 4: Connect to your board", "up/down move, enter continue, ctrl+c quit"
		body, help = m.connection.view()
		if slices.ContainsFunc(m.connection.fields, func(f field) bool { return f.source != "" }) {
			help = strings.TrimSpace(help + "\nA value marked \"from\" overrides the workflow. Change it in your environment or in the file SORTIE_ENV_FILE names.")
		}
	case screenStates:
		title, keys = "2 of 4: What each state is for", "up/down move, left/right change, enter continue, esc back, ctrl+c quit"
		body, help = m.statesView()
	case screenDetails:
		title, keys = "3 of 4: Your project", "up/down move, ctrl+u clear, left/right change yes/no, enter continue, esc back, ctrl+c quit"
		body, help = m.form.view()
	case screenSummary:
		title, keys = "4 of 4: Review and write", "enter write the workflow, esc back, ctrl+c quit without writing"
		body = m.summary()
	}
	status := errorStyle.Render(m.problem)
	if m.busy != "" {
		status = selectedStyle.Render(m.busy)
	}
	content := strings.Join([]string{titleStyle.Render("Sortie setup"), title, "", body, "", dimStyle.Render(help), status, dimStyle.Render(keys)}, "\n")
	if m.width > 0 {
		content = lipgloss.NewStyle().Width(m.width).Render(content)
	}
	view := tea.NewView(content)
	view.AltScreen = true
	return view
}

func (f form) view() (body, help string) {
	lines := make([]string, len(f.fields))
	for i, field := range f.fields {
		value := field.value
		if field.secret {
			value = strings.Repeat("*", min(len([]rune(value)), 24))
		}
		marker, style := "  ", lipgloss.NewStyle()
		switch {
		case field.source != "":
			value += "  (from " + field.source + ")"
			style = dimStyle
		case i == f.at:
			marker, style, help = "> ", selectedStyle, field.help
			if field.toggle {
				value = "< " + value + " >"
			} else {
				value += "_"
			}
		}
		lines[i] = style.Render(fmt.Sprintf("%s%-16s %s", marker, field.label, value))
	}
	return strings.Join(lines, "\n"), help
}

// statesView shows as many states as fit around the selected one.
func (m model) statesView() (body, help string) {
	const around = 11 // lines the rest of the screen can take
	first, last := 0, len(m.states)
	if rows := max(m.height-around, 3); m.height > 0 && last > rows {
		first = min(max(m.at-rows/2, 0), last-rows)
		last = first + rows
	}
	widest := 0
	for _, state := range m.states {
		widest = max(widest, lipgloss.Width(state.Name))
	}
	var lines []string
	for i := first; i < last; i++ {
		state := m.states[i]
		name := state.Name + strings.Repeat(" ", widest-lipgloss.Width(state.Name))
		role := roleStyles[state.Role].Render(state.Role.String())
		if i == m.at {
			help = roleTexts[state.Role].help
			lines = append(lines, selectedStyle.Render("> "+name)+"  < "+role+" >")
		} else {
			lines = append(lines, "  "+name+"    "+role)
		}
	}
	return strings.Join(lines, "\n"), help
}

func (m model) summary() string {
	plan := m.plan()
	rows := [][2]string{{"Project", plan.Project + " on " + plan.Endpoint}}
	if m.form.value(keyOnlyMine) != "" {
		rows = append(rows, [2]string{"Only my issues", m.form.value(keyOnlyMine)})
	}
	for role := RoleStart; role < roleCount; role++ {
		if names := statesFor(plan.States, role); len(names) > 0 {
			rows = append(rows, [2]string{role.String(), strings.Join(names, ", ")})
		}
	}
	if names := statesFor(plan.States, RoleNone); len(names) > 0 {
		rows = append(rows, [2]string{RoleNone.String(), strings.Join(names, ", ")})
	}
	for _, key := range []string{keyExpert, keyRepository, keyBranch, keyChecks, keyComment, keyModel} {
		for _, field := range m.form.fields {
			if field.key == key && field.value != "" {
				rows = append(rows, [2]string{field.label, field.value})
			}
		}
	}
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = fmt.Sprintf("  %-22s %s", row[0], row[1])
	}
	return strings.Join(lines, "\n")
}
