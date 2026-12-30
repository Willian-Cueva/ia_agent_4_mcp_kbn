package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/project"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/service"
)

// Tracker is a tracker kind the interface offers.
type Tracker struct {
	Kind string
	registry.TrackerSetup
}

// Services switches projects on and off.
type Services interface {
	Status(ctx context.Context, repo string) (service.Status, error)
	On(ctx context.Context, repo string) (note string, err error)
	Off(ctx context.Context, repo string) error
}

// ErrNoCI reports a branch no CI has run on.
var ErrNoCI = errors.New("no CI has run on the shared branch")

// What confirms an automatic publish.
const (
	confirmCI     = "CI"
	confirmChecks = "only the Checks"
)

func confirmation(checksOnly bool) string {
	if checksOnly {
		return confirmChecks
	}
	return confirmCI
}

// Options configures the interface.
type Options struct {
	Version  string
	Trackers []Tracker // offered in this order
	CIKinds  []string
	Repo     string // repository the interface was opened in, or empty

	// Connect builds the tracker adapter for the project's connection, active
	// states, and filter.
	Connect func(project.Settings) (domain.TrackerAdapter, error)
	// Check loads a workflow as Sortie will.
	Check func(workflow string) error
	// CheckCI reads the CI of the project's shared branch, or returns ErrNoCI.
	CheckCI  func(context.Context, project.Settings) error
	Services Services
	Live     Live // the projects that are running

	// Newer returns the version of a newer release, or an empty text.
	Newer func(context.Context) (string, error)
	// Update installs that version and restarts the projects that are on.
	Update func(ctx context.Context, version string) error

	Refresh time.Duration // between two looks at the services; 0 looks once
}

// Run shows the interface until the person leaves. It returns the version it
// updated the program to, or an empty text.
func Run(ctx context.Context, opts Options) (updated string, err error) {
	final, err := tea.NewProgram(newModel(ctx, opts), tea.WithContext(ctx)).Run()
	if err != nil {
		if errors.Is(err, tea.ErrInterrupted) || ctx.Err() != nil {
			return "", nil
		}
		return "", err
	}
	m, _ := final.(model)
	return m.updated, nil
}

type screen int

const (
	screenHome screen = iota
	screenFolder
	screenProject
	screenStart // confirms what switching on would start
	screenComplete
	screenAdvice // shows what the configuration agent proposes
	screenQuestions
	screenQuestion
	screenWrite // the text that goes with what is done about a question
	screenIssues

	// The sections of a project. A new one goes through them in this order.
	screenBoard
	screenStates
	screenAgent
	screenRepositories
	screenWork
	screenPublish
	screenHours

	// Opened from the section of the repositories.
	screenRepository
	screenRelated
)

var sectionNames = map[screen]string{
	screenBoard: "Board", screenStates: "States", screenRepositories: "Repositories", screenWork: "Work", screenAgent: "Agent", screenPublish: "Publish", screenHours: "Hours",
}

const (
	keyFolder               = "folder"
	keyKind                 = "kind"
	keyEndpoint             = "endpoint"
	keyProject              = "project"
	keyTokenVar             = "token-var"
	keyEmail                = "email"
	keyToken                = "token"
	keyExpert               = "expert"
	keyQuestions            = "questions"
	keyMinor                = "minor"
	keyWhenToAsk            = "when-to-ask"
	keyOnlyMine             = "only-mine"
	keyExclude              = "exclude"
	keyFilter               = "filter"
	keyBranch               = "branch"
	keyInstall              = "install"
	keyChecks               = "checks"
	keyVariables            = "variables"
	keyOrchestrator         = "orchestrator"
	keyModel                = "model"
	keyAtOnce               = "at-once"
	keyInstructions         = "instructions"
	keyPublish              = "publish"
	keyConfirm              = "confirm"
	keyCI                   = "ci"
	keyRepository           = "repository"
	keyUse                  = "use"
	keyTokenCommand         = "token-command"
	keyComment              = "comment"
	keyFailure              = "failure"
	keyGuide                = "guide"
	keyQuestionGuide        = "question-guide"
	keyHours                = "hours"
	keyDays                 = "days"
	keyFrom                 = "from"
	keyTo                   = "to"
	keyTimezone             = "timezone"
	keySuggest              = "suggest"
	keySuggestQuestionGuide = "suggest-question-guide"
	keyAdvanced             = "advanced"
)

var yesNo = []string{"yes", "no"}

func yes(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

type board interface {
	domain.TrackerAdapter
	domain.BoardReader
}

// row is one project of the list, as it was last seen.
type row struct {
	repo     string
	settings project.Settings
	status   service.Status
	err      error

	questions    []Question // that wait, while the project is running
	questionsErr error
}

type model struct {
	ctx    context.Context
	opts   Options
	screen screen
	form   form // of the current section
	at     int  // selected project, section, or state

	rows  []row
	newer string

	// The project that is open.
	repo    string
	saved   bool              // it has settings; otherwise it is being set up
	stored  project.Settings  // as saved
	draft   project.Settings  // with the answers of the open section
	secrets map[string]string // what the .env file is to receive
	renewed bool              // it received something since the last save
	board   board             // of the draft's connection; nil until it is read

	orchestrators, models []string
	listsRead             bool
	list                  []project.Repository // of the project, as the section shows them; nil until it is read
	which                 int                  // the one that is open
	noCI                  map[string]bool      // folders of those found without a CI
	picker                *picker
	navigation            int    // selected button from 1; 0 is in the questions
	reached               screen // the furthest section of a new project
	help                  bool   // the keys are being explained
	advice                Advice
	advised               screen         // the one the advice is for
	advisedGuide          string         // the question the advice is a guide for; empty for the commands
	scroll                int            // first line shown of the advice or the help
	ready                 []domain.Issue // what switching on would start

	question Question // the one that is open
	action   string   // what is being written for it
	editor   editor

	work        State // the issues of the open project
	workErr     error
	finished    []domain.Issue
	finishedErr error

	busy, problem, notice string
	job                   int                // the work whose result is awaited
	cancel                context.CancelFunc // of the work a person can stop
	since                 time.Time          // when that work began
	updated               string
	width, height         int
}

// resultMsg is how work done outside the screen comes back.
type resultMsg struct {
	apply func(*model) tea.Cmd
	err   error
	job   int
}

// lookedMsg is a new look at the projects.
type lookedMsg struct {
	rows []row
	err  error
}

type versionMsg struct{ newer string }

type tickMsg struct{}

// secondMsg shows the time a long wait has taken.
type secondMsg struct{}

func newModel(ctx context.Context, opts Options) model {
	return model{ctx: ctx, opts: opts, busy: "Reading your projects..."}
}

func (m model) Init() tea.Cmd {
	open := func() tea.Msg {
		return resultMsg{apply: func(m *model) tea.Cmd {
			if m.opts.Repo == "" {
				return nil
			}
			return m.open(m.opts.Repo)
		}}
	}
	version := func() tea.Msg {
		newer, err := m.opts.Newer(m.ctx)
		if err != nil {
			return versionMsg{} // offline; nothing else depends on it
		}
		return versionMsg{newer}
	}
	return tea.Batch(tea.Sequence(m.look, open), version, m.tick())
}

// tick asks for the next look at the projects.
func (m model) tick() tea.Cmd {
	if m.opts.Refresh <= 0 {
		return nil
	}
	return tea.Tick(m.opts.Refresh, func(time.Time) tea.Msg { return tickMsg{} })
}

// look reads the list and every project's service.
func (m model) look() tea.Msg {
	repos, err := project.List()
	if err != nil {
		return lookedMsg{err: err}
	}
	rows := make([]row, len(repos))
	for i, repo := range repos {
		rows[i].repo = repo
		if rows[i].settings, rows[i].err = project.Load(repo); rows[i].err == nil {
			rows[i].status, rows[i].err = m.opts.Services.Status(m.ctx, repo)
		}
		rows[i].readQuestions(m.ctx, m.opts.Live)
	}
	return lookedMsg{rows: rows}
}

// do shows text while work runs, then applies its result.
func (m *model) do(text string, work func() (func(*model) tea.Cmd, error)) tea.Cmd {
	m.busy = text
	m.job++
	job := m.job
	return func() tea.Msg {
		apply, err := work()
		return resultMsg{apply, err, job}
	}
}

// open shows a project, or starts its setup when it has none.
func (m *model) open(folder string) tea.Cmd {
	ctx, check, services := m.ctx, m.opts.Check, m.opts.Services
	return m.do("Reading the repository...", func() (func(*model) tea.Cmd, error) {
		repo, err := Folder(ctx, folder)
		if err != nil {
			return nil, err
		}
		settings, err := project.Load(repo)
		saved := err == nil
		if errors.Is(err, os.ErrNotExist) {
			settings, err = firstSettings(ctx, repo), nil
		}
		if err == nil && saved {
			err = project.Remember(repo)
		}
		var notice, problem string
		if err == nil && saved && settings.EnvFile != project.EnvPath(repo) {
			var moveErr error
			if settings, notice, moveErr = adopt(ctx, repo, settings, check, services); moveErr != nil {
				problem = redact.Mask(moveErr.Error())
			}
		}
		if err == nil && saved {
			if added := unknown(repo, settings); len(added) > 0 {
				notice = strings.TrimSpace(notice + " New in this folder: " + strings.Join(added, ", ") + ". Sortie does not use it until you say so in Repositories.")
			}
		}
		return func(m *model) tea.Cmd {
			m.repo, m.saved, m.stored, m.draft, m.board, m.at = repo, saved, settings, settings, nil, 0
			m.renewed, m.list, m.noCI, m.reached = false, nil, nil, screenBoard
			if saved {
				m.screen, m.notice, m.problem = screenProject, notice, problem
				return m.look
			}
			m.notice = "This repository is not set up yet."
			if !isRepository(repo) {
				m.notice = "This folder with several repositories is not set up yet."
			}
			return m.enter(screenBoard)
		}, err
	})
}

// adopt moves the variables of a saved project to its own folder. It returns
// the settings that are saved afterwards, whether or not it could.
func adopt(ctx context.Context, repo string, old project.Settings, check func(string) error, services Services) (project.Settings, string, error) {
	s, left, err := moveVariables(ctx, repo, old)
	if err == nil {
		err = project.Save(repo, s, check)
	}
	if err != nil {
		return old, "", fmt.Errorf("the variables of the tracker could not be moved to %s: %w", project.EnvPath(repo), err)
	}
	notice := "The variables of the tracker moved to " + s.EnvFile + "."
	if len(left) > 0 {
		notice += " Sortie no longer uses " + strings.Join(left, ", ") + " in " + old.EnvFile + "; remove them there if nothing else does."
	}
	if status, err := services.Status(ctx, repo); err == nil && status.On {
		if _, err := services.On(ctx, repo); err != nil {
			return s, notice, fmt.Errorf("moved, but Sortie did not start again: %w", err)
		}
	}
	return s, notice, nil
}

// enter opens a section of the draft, after reading what it shows.
func (m *model) enter(section screen) tea.Cmd {
	ctx, draft := m.ctx, m.draft
	switch {
	case (section == screenStates || section == screenWork) && m.board == nil:
		return m.do("Reading the board...", func() (func(*model) tea.Cmd, error) {
			tracker, states, err := readBoard(ctx, m.opts.Connect, draft)
			return func(m *model) tea.Cmd { m.board, m.draft.States = tracker, states; return m.enter(section) }, err
		})
	case section == screenAgent && !m.listsRead:
		return m.do("Reading the agents and models of OpenCode...", func() (func(*model) tea.Cmd, error) {
			orchestrators, models, err := openCodeLists(ctx)
			return func(m *model) tea.Cmd {
				m.orchestrators, m.models, m.listsRead = orchestrators, models, true
				return m.enter(section)
			}, err
		})
	}
	if section == screenRepositories {
		return m.enterRepositories()
	}
	if section == screenAgent && !m.saved && !slices.Contains(m.orchestrators, m.draft.Orchestrator) {
		m.draft.Orchestrator = "" // the proposed one is not installed
	}
	m.navigation, m.reached = 0, max(m.reached, section)
	m.screen, m.at, m.form = section, 0, form{}
	if section != screenStates {
		m.form.fields = m.fields(section)
		if section == screenWork {
			m.sprintChoice()
		}
	}
	if section == screenBoard {
		tokenVar, email := m.propose()
		if draft.TokenVar == "" {
			m.form.set(keyTokenVar, tokenVar)
		} else {
			email = m.inEnvFile(draft.UserVar)
		}
		if draft.Kind == "" {
			for key, name := range map[string]string{keyEndpoint: "SITE", keyProject: "PROJECT"} {
				if v := m.inEnvFile(variable(m.form.value(keyKind), name)); v != "" {
					m.form.set(key, v)
				}
			}
		}
		m.fitBoard()
		m.form.set(keyEmail, email)
	}
	return nil
}

func readBoard(ctx context.Context, connect func(project.Settings) (domain.TrackerAdapter, error), s project.Settings) (board, []project.StateRole, error) {
	tracker, err := connect(s)
	if err != nil {
		return nil, nil, err
	}
	reader, ok := tracker.(board)
	if !ok {
		return nil, nil, ErrNoBoard
	}
	states, err := reader.FetchBoardStates(ctx)
	if err == nil && len(states) == 0 {
		err = fmt.Errorf("project %s has no states, or the token cannot see them", s.Project)
	}
	return reader, withRoles(states, s.States), err
}

// withRoles gives the states of the board the roles they already had. A board
// with none of the known states gets a new suggestion.
func withRoles(states []domain.BoardState, known []project.StateRole) []project.StateRole {
	out := make([]project.StateRole, len(states))
	kept := false
	for i, state := range states {
		out[i].Name = state.Name
		if at := slices.IndexFunc(known, func(k project.StateRole) bool { return strings.EqualFold(k.Name, state.Name) }); at >= 0 {
			out[i].Role, kept = known[at].Role, true
		}
	}
	if !kept {
		return project.Suggest(states)
	}
	return out
}

// tracker returns what the interface knows of the chosen tracker kind.
func (m *model) tracker(kind string) Tracker {
	for _, tracker := range m.opts.Trackers {
		if tracker.Kind == kind {
			return tracker
		}
	}
	return Tracker{}
}

// fields returns the questions of a section, answered by the draft.
func (m *model) fields(section screen) []field {
	s := m.draft
	switch section {
	case screenFolder:
		return []field{{key: keyFolder, label: "Folder", help: "Folder of a Git repository on this computer."}}
	case screenBoard:
		var kinds []string
		for _, tracker := range m.opts.Trackers {
			kinds = append(kinds, tracker.Kind)
		}
		if s.Kind == "" && len(kinds) > 0 {
			s.Kind = kinds[0]
			if slices.Contains(kinds, "jira") {
				s.Kind = "jira"
			}
		}
		if s.Endpoint == "" {
			s.Endpoint = m.tracker(s.Kind).Endpoint
		}
		return []field{
			{key: keyKind, group: "Your board", label: "Tracker", help: "Where your board is.", value: s.Kind, choices: kinds},
			{key: keyEndpoint, group: "Your board", label: "Site", value: s.Endpoint},
			{key: keyProject, group: "Your board", label: "Project", value: s.Project},
			{key: keyToken, group: "Access", label: "Token", optional: true, secret: true},
			fold(),
			{key: keyTokenVar, advanced: true, label: "Token variable", value: s.TokenVar, help: "Name the token has in " + project.Dir + "/.env."},
		}
	case screenWork:
		var fields []field
		if project.StateFor(s.States, project.RoleQuestion) != "" {
			fields = append(fields, questionFields(s)...)
		}
		fields = append(fields,
			field{key: keyOnlyMine, group: "Issues", label: "Only my issues", value: yes(s.OnlyMine), choices: yesNo, help: "Work only on issues assigned to the owner of the token."},
			field{key: keyExclude, group: "Issues", label: "Label to skip", value: s.ExcludeLabel, optional: true, help: "Issues with this label are yours: Sortie never takes them."},
			field{key: keyFilter, group: "Issues", label: "Extra filter", value: s.ExtraFilter, optional: true, help: strings.TrimSpace("Take only issues that also match this. " + m.tracker(s.Kind).FilterHelp)},
		)
		if len(s.Repositories) == 0 {
			fields = append(fields, commandFields(s.Branch, s.Install, s.Checks)...)
		}
		return append(fields, fold(),
			field{key: keyVariables, advanced: true, label: "Project variables", value: formatVariables(s.Variables), optional: true, help: "Variables for the agent, Install, Checks, and the Git hooks of the repository, for example: SCHEMA_PATH=/home/me/backend/schema.prisma. Use full paths. The agent can read the values."},
		)
	case screenAgent:
		return []field{
			{key: keyOrchestrator, group: "Who works", label: "Orchestrator", value: s.Orchestrator, none: "(the default of OpenCode)", optional: true, choices: choices(m.orchestrators, s.Orchestrator), help: "Agent that leads the work on each issue. Type part of a name to find it."},
			{key: keyModel, group: "Who works", label: "Model", value: s.Model, none: "(the one gentle-ai or OpenCode set)", optional: true, choices: choices(m.models, s.Model), help: "Model of the orchestrator, from the providers you are signed in to in OpenCode. Its subagents keep their own. Type part of a name to find it."},
			{key: keyAtOnce, group: "How", label: "Issues at once", value: strconv.Itoa(s.AtOnce), help: "How many issues can be worked on at the same time. Issues that depend on another wait for it."},
			{key: keyInstructions, group: "How", label: "Instructions", value: s.Instructions, optional: true, help: "Anything every agent of this project must know, in your own words."},
		}
	case screenRepository:
		r := m.list[m.which]
		fields := []field{{key: keyUse, label: "Use", value: r.Use, choices: []string{project.UseEdit, project.UseRead, project.UseNone}, help: "editable: agents change it, and Sortie publishes it. read-only: agents see it and change nothing. not used: agents do not get it."}}
		fields = append(fields, commandFields(r.Branch, r.Install, r.Checks)...)
		for i := range fields[1:] {
			f := &fields[i+1]
			f.must, f.optional = !f.optional, true // the use decides what is needed
			f.on, f.when = keyUse, []string{project.UseEdit, project.UseRead}
		}
		confirm, repository := confirmFields(r.ChecksOnly, r.CIRepository)
		confirm.on, confirm.when = keyUse, []string{project.UseEdit}
		confirm.group, repository.group = "Automatic publish", "Automatic publish"
		return append(fields, confirm, repository)
	case screenRelated:
		return []field{{key: keyFolder, label: "Folder", help: "Folder of another repository on this computer that the same issues can need, or a folder with several."}}
	case screenPublish:
		automatic := []string{project.PublishAutomatic}
		confirm, repository := confirmFields(s.ChecksOnly, s.CIRepository)
		confirm.on, confirm.when = keyPublish, automatic
		waits, waitsFor := keyConfirm, repository.when
		if len(s.Repositories) > 0 { // each has the question
			waits, waitsFor = keyPublish, automatic
		}
		fields := []field{
			{key: keyPublish, label: "Publish", value: s.Publish, choices: []string{project.PublishAutomatic, project.PublishCommand}, help: "automatic: Sortie pushes finished work and moves the issue once the push is confirmed. command: you run sortie publish."},
			confirm,
			{key: keyCI, on: waits, when: waitsFor, label: "CI", value: s.CI, choices: choices(m.opts.CIKinds, s.CI)[1:], help: "Service that runs your checks after a push."},
			repository,
			{key: keyGuide, label: "Delivery guide", value: s.DeliveryGuide, optional: true, help: "How to tell your team what was done: what to include, for whom, and in which language. Write it here, or name a file of the repository that explains it. The agent then writes the comment on the issue. Empty leaves the standard comment."},
			{key: keySuggest, label: "Suggest a guide with AI", button: true, optional: true, help: "An agent reads the documents of the project, such as its commands, templates, and rules, and suggests a guide. What you wrote above counts too. It can take some minutes. You compare it with yours, and nothing changes until you accept."},
			fold(),
			{key: keyTokenCommand, advanced: true, on: waits, when: waitsFor, label: "CI token command", value: s.CITokenCommand, optional: true, help: "Command that prints a token able to read the CI. With several accounts in gh: gh auth token --user NAME"},
			{key: keyComment, advanced: true, label: "Comment", value: s.Comment, help: "Comment left on the issue after a publish, when the agent wrote none with the Delivery guide. Keep {{ .merge }}, the commit."},
			{key: keyFailure, advanced: true, label: "Failure comment", value: s.FailureComment, optional: true, help: "Comment left when a publish cannot be completed. Empty uses a standard text."},
		}
		if len(s.Repositories) > 0 {
			fields = slices.DeleteFunc(fields, func(f field) bool { return f.key == keyConfirm || f.key == keyRepository })
		}
		return fields
	case screenHours:
		hours := project.Schedule{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "08:00", To: "18:00"}
		if s.Schedule != nil {
			hours = *s.Schedule
		}
		return []field{
			{key: keyHours, label: "Working hours", value: yes(s.Schedule != nil), choices: yesNo, help: "no: Sortie works at any time. yes: outside these hours it starts no new issue, and finishes the one it has."},
			{key: keyDays, on: keyHours, when: yesNo[:1], label: "Days", value: strings.Join(hours.Days, " "), help: "From mon to sun, separated by spaces."},
			{key: keyFrom, on: keyHours, when: yesNo[:1], label: "From", value: hours.From, help: "For example 08:00"},
			{key: keyTo, on: keyHours, when: yesNo[:1], label: "To", value: hours.To, help: "For example 18:00. An hour before From is of the next day."},
			{key: keyTimezone, on: keyHours, when: yesNo[:1], label: "Time zone", value: hours.Timezone, optional: true, help: "For example America/Guayaquil. Empty uses the one of this computer."},
		}
	}
	return nil
}

// confirmFields are the questions about what confirms the publish of one
// repository.
func confirmFields(checksOnly bool, repository string) (confirm, ci field) {
	return field{key: keyConfirm, label: "Confirm with", value: confirmation(checksOnly), choices: []string{confirmCI, confirmChecks}, help: "CI: after the push, Sortie waits until the CI of the repository passes. " + confirmChecks + ": passing the Checks on this computer, before the push, is enough. It is for a repository without CI, and less safe, because this is no clean environment."},
		field{key: keyRepository, on: keyConfirm, when: []string{confirmCI}, label: "CI repository", value: repository, optional: true, help: "owner/name"}
}

// Names of the ways to route questions, in the order they are offered.
var questionModes = []struct{ mode, name string }{
	{config.QuestionsOwner, "I answer everything"},
	{config.QuestionsReview, "Review first"},
	{config.QuestionsDirect, "Send directly"},
}

func questionModeName(mode string) string {
	for _, m := range questionModes {
		if m.mode == mode {
			return m.name
		}
	}
	return ""
}

// questionFields ask who answers the agents. A project from before there was a
// choice keeps what it does until a person makes one.
func questionFields(s project.Settings) []field {
	mode := field{
		key: keyQuestions, group: "Questions", label: "Questions", value: questionModeName(s.QuestionMode), none: "(not chosen: the expert gets every question)",
		help: "I answer everything: for a project where you are also the expert; questions are in the issue and here. Review first: the expert gets a business question only after you approve it here, and the issue stays where it is until then. Send directly: business questions go to the expert at once. In the last two, technical questions come only to you, here.",
	}
	if s.QuestionMode == "" {
		mode.choices, mode.optional = []string{""}, true
	}
	for _, m := range questionModes {
		mode.choices = append(mode.choices, m.name)
	}
	return []field{
		mode,
		{key: keyExpert, group: "Questions", on: keyQuestions, when: []string{"", questionModeName(config.QuestionsReview), questionModeName(config.QuestionsDirect)}, label: "Expert", value: s.Expert, help: "Full name of the person who answers business questions, or their email or username."},
		{key: keyWhenToAsk, group: "Questions", label: "When to ask", value: whenToAsk(s.AskOnlyStuck), choices: []string{askMatters, askStuck}, help: askMatters + ": an agent works without asking while the issue is clear. When it finds no answer to a doubt and a wrong guess would matter, it stops and asks, also halfway; it settles the rest and notes what it chose. " + askStuck + ": it asks less and guesses more."},
		{key: keyMinor, group: "Questions", on: keyWhenToAsk, when: []string{askStuck}, label: "Small technical doubts", value: minorDoubts(s.MinorDoubts), choices: []string{minorAsk, minorSettle}, help: "the agent decides: it settles the ones that are easy to undo by itself, and notes what it decided at the end of its run."},
		{key: keyQuestionGuide, group: "Questions", label: "Question guide", value: s.QuestionGuide, optional: true, help: "How to prepare and write a question for the person who answers it: what to check first, how to group several, and in which language and tone. Write it here, or name a file of the repository that explains it. Technical questions, which come only to you, do not follow it. Empty leaves the standard instructions."},
		{key: keySuggestQuestionGuide, group: "Questions", label: "Suggest a question guide with AI", button: true, optional: true, help: "An agent reads the documents of the project, such as its commands, templates, and rules, and suggests a guide. What you wrote above counts too. It can take some minutes. You compare it with yours, and nothing changes until you accept."},
	}
}

const (
	minorAsk    = "ask me"
	minorSettle = "the agent decides"
)

// Answers to when an agent asks.
const (
	askMatters = "When the answer matters"
	askStuck   = "Only when it cannot continue"
)

func whenToAsk(onlyStuck bool) string {
	if onlyStuck {
		return askStuck
	}
	return askMatters
}

func minorDoubts(settles bool) string {
	if settles {
		return minorSettle
	}
	return minorAsk
}

// commandFields are the questions about how one repository is worked on.
func commandFields(branch, install, checks string) []field {
	return []field{
		{key: keyBranch, group: "Commands", label: "Shared branch", value: branch, help: "Branch on origin that work starts from and is published to, for example staging."},
		{key: keyInstall, group: "Commands", label: "Install", value: install, optional: true, help: "Command that installs the dependencies in the worktree of each issue, for example: npm ci"},
		{key: keyChecks, group: "Commands", label: "Checks", value: checks, help: "Command that must pass before a publish, for example: npm run lint && npm test"},
		{key: keySuggest, group: "Commands", label: "Suggest with AI", button: true, optional: true, help: "An agent reads how the repository is built and suggests these answers, and how a publish is confirmed. It can take some minutes. You compare them with yours, and nothing changes until you accept."},
	}
}

// fold is the button that shows and hides the questions few people need.
func fold() field {
	return field{key: keyAdvanced, button: true, optional: true, help: "Questions that already have a good answer for most projects."}
}

// choices adds the empty choice, and the current value when it is not among
// the options any more.
func choices(options []string, current string) []string {
	out := append([]string{""}, options...)
	if !slices.Contains(out, current) {
		out = append(out, current)
	}
	return out
}

// fitBoard fits the connection questions to the tracker and to what the .env
// file already has.
func (m *model) fitBoard() {
	f := &m.form
	chosen := m.tracker(f.value(keyKind))
	at := slices.IndexFunc(f.fields, func(field field) bool { return field.key == keyEmail })
	switch {
	case chosen.AccountHelp != "" && at < 0:
		at = slices.IndexFunc(f.fields, func(field field) bool { return field.key == keyToken })
		f.fields = slices.Insert(f.fields, at, field{key: keyEmail, group: "Access", label: "Email", optional: true})
	case chosen.AccountHelp == "" && at >= 0:
		f.fields = slices.Delete(f.fields, at, at+1)
	}
	for i := range f.fields {
		switch field := &f.fields[i]; field.key {
		case keyEndpoint:
			field.help = chosen.EndpointHelp
		case keyProject:
			field.help = chosen.ProjectHelp
		case keyEmail:
			field.help = chosen.AccountHelp
		case keyToken:
			field.note = nil
			field.must = m.inEnvFile(f.value(keyTokenVar)) == ""
			if chosen.TokenURL != "" {
				// The address is readable too, for a terminal without links.
				field.note = []string{"Create your " + chosen.Kind + " token here:", linkStyle.Hyperlink(chosen.TokenURL).Render(chosen.TokenURL)}
			}
			field.help, field.none = chosen.TokenHelp+" Sortie writes it to "+project.Dir+"/.env, which Git ignores.", ""
			if m.inEnvFile(f.value(keyTokenVar)) != "" {
				field.none = "(already in the file)"
				field.help += " Leave it empty to keep the one there."
			}
		}
	}
}

// inEnvFile returns the value a variable has in the project's .env file.
// An unreadable file has none, and is reported when connecting.
func (m *model) inEnvFile(name string) string {
	path := project.EnvPath(m.repo)
	if name == "" || !regular(path) {
		return ""
	}
	value, _, _ := config.ReadEnvVar(path, strings.TrimPrefix(name, "$")) //nolint:errcheck // see above
	return value
}

// propose returns the variable for the token of the tracker on the screen, and
// the email the .env file already has for it.
func (m *model) propose() (tokenVar, email string) {
	kind := m.form.value(keyKind)
	var names []string
	if path := project.EnvPath(m.repo); regular(path) {
		names, _ = config.EnvVarNames(path) //nolint:errcheck // as for inEnvFile
	}
	tokenVar = proposedVariable(names, kind)
	if !strings.Contains(m.inEnvFile(tokenVar), ":") { // otherwise it comes with its account
		email = m.inEnvFile(variable(kind, "EMAIL"))
	}
	return tokenVar, email
}

// proposedVariable returns the name that is for the tracker's token, or a new
// one. A variable that may be for something else is not proposed, because a
// typed token replaces its value.
func proposedVariable(names []string, kind string) string {
	for _, word := range []string{"TOKEN", "API_KEY"} {
		for _, name := range names {
			if upper := strings.ToUpper(name); strings.Contains(upper, variable(kind, "")) && strings.Contains(upper, word) {
				return name
			}
		}
	}
	return variable(kind, "API_TOKEN")
}

func variable(kind, name string) string {
	return strings.ToUpper(strings.ReplaceAll(kind, "-", "_")) + "_" + name
}

// answerConnection puts the tracker and its token in the draft, and in
// m.secrets what the .env file has to receive once the token works.
func (m *model) answerConnection() error {
	s, f := &m.draft, m.form
	userVar := s.UserVar
	if userVar == "" || s.Kind != f.value(keyKind) {
		userVar = variable(f.value(keyKind), "EMAIL")
	}
	s.Kind, s.Project, s.EnvFile = f.value(keyKind), f.value(keyProject), project.EnvPath(m.repo)
	s.Endpoint = strings.TrimRight(f.value(keyEndpoint), "/")
	s.TokenVar, s.UserVar, s.Credential = strings.TrimPrefix(f.value(keyTokenVar), "$"), "", ""
	m.secrets = map[string]string{}

	token, email := f.value(keyToken), f.value(keyEmail)
	if token != "" {
		// A variable that has the account before the token keeps it.
		account, _, both := strings.Cut(m.inEnvFile(s.TokenVar), ":")
		if both && email == "" && !strings.Contains(token, ":") && m.tracker(s.Kind).AccountHelp != "" {
			token = account + ":" + token
		}
		m.secrets[s.TokenVar] = token
	} else if token = m.inEnvFile(s.TokenVar); token == "" {
		token = os.Getenv(s.TokenVar)
	}
	if token == "" {
		return errors.New("Token: fill in this field") //nolint:staticcheck // the label of the question, as in form.problem
	}
	if email != "" {
		if strings.Contains(token, ":") {
			return errors.New("the token already has its account before the colon: clear Email, or write the token alone")
		}
		if userVar == s.TokenVar {
			return fmt.Errorf("token variable: %s is for the email", userVar)
		}
		if s.UserVar = userVar; email != m.inEnvFile(userVar) {
			m.secrets[userVar] = email
		}
		token = email + ":" + token
	}
	if len(m.secrets) > 0 {
		s.Credential = token
	}
	for name, value := range map[string]string{variable(s.Kind, "SITE"): s.Endpoint, variable(s.Kind, "PROJECT"): s.Project} {
		if name == s.TokenVar || name == s.UserVar {
			return fmt.Errorf("reserved board variable: %s", name)
		}
		if value != m.inEnvFile(name) {
			m.secrets[name] = value
		}
	}
	return nil
}

// answer puts the answers of the open section in the draft.
func (m *model) answer() error {
	s, f := &m.draft, m.form
	switch m.screen {
	case screenBoard:
		if err := m.answerConnection(); err != nil {
			return err
		}
	case screenWork:
		variables, err := parseVariables(f.value(keyVariables))
		if err != nil {
			return fmt.Errorf("project variables: %w", err)
		}
		s.Variables = variables
		s.OnlyMine = f.value(keyOnlyMine) == "yes"
		if project.StateFor(s.States, project.RoleQuestion) != "" {
			s.QuestionMode, s.Expert, s.MinorDoubts = "", f.value(keyExpert), f.value(keyMinor) == minorSettle
			s.QuestionGuide, s.AskOnlyStuck = f.value(keyQuestionGuide), f.value(keyWhenToAsk) == askStuck
			for _, m := range questionModes {
				if m.name == f.value(keyQuestions) {
					s.QuestionMode = m.mode
				}
			}
			if s.QuestionMode == config.QuestionsOwner {
				s.Expert = ""
			}
		}
		s.ExcludeLabel, s.ExtraFilter = f.value(keyExclude), f.value(keyFilter)
		if preset := m.tracker(s.Kind).ActiveSprint; preset != "" {
			if f.value("sprint") == "Active sprint" || s.ExtraFilter == "openSprints()" {
				s.ExtraFilter = preset
			}
		}
		if len(s.Repositories) == 0 {
			s.Branch, s.Install, s.Checks = f.value(keyBranch), f.value(keyInstall), f.value(keyChecks)
		}
	case screenRepositories:
		m.answerRepositories()
	case screenAgent:
		n, err := strconv.Atoi(f.value(keyAtOnce))
		if err != nil || n < 1 {
			return errors.New("issues at once: write a number from 1")
		}
		s.AtOnce, s.Orchestrator, s.Model, s.Instructions = n, f.value(keyOrchestrator), f.value(keyModel), f.value(keyInstructions)
	case screenPublish:
		s.Publish, s.CI, s.CITokenCommand = f.value(keyPublish), f.value(keyCI), f.value(keyTokenCommand)
		if len(s.Repositories) == 0 {
			s.CIRepository, s.ChecksOnly = f.value(keyRepository), f.value(keyConfirm) == confirmChecks
		}
		s.Comment, s.FailureComment, s.DeliveryGuide = f.value(keyComment), f.value(keyFailure), f.value(keyGuide)
	case screenHours:
		s.Schedule = nil
		if f.value(keyHours) == "yes" {
			s.Schedule = &project.Schedule{Days: strings.Fields(strings.ToLower(strings.ReplaceAll(f.value(keyDays), ",", " "))), From: f.value(keyFrom), To: f.value(keyTo), Timezone: f.value(keyTimezone)}
			_, err := schedule(*s)
			return err
		}
	}
	if m.board != nil {
		s.QueryFilter = m.board.IssueFilter(domain.IssueFilter{OwnOnly: s.OnlyMine, ExcludeLabel: s.ExcludeLabel, Extra: s.ExtraFilter})
	}
	return nil
}

// schedule returns the project's hours as Sortie reads them.
func schedule(s project.Settings) (*config.Schedule, error) {
	if s.Schedule == nil {
		return nil, nil //nolint:nilnil // no hours is a valid answer
	}
	days := make([]any, len(s.Schedule.Days))
	for i, day := range s.Schedule.Days {
		days[i] = day
	}
	return config.ParseSchedule(map[string]any{"days": days, "from": s.Schedule.From, "to": s.Schedule.To, "timezone": s.Schedule.Timezone})
}

// next leaves the open section with its answers, once they hold.
func (m *model) next() tea.Cmd {
	switch m.screen {
	case screenFolder:
		if m.problem = m.form.problem(); m.problem != "" {
			return nil
		}
		folder, err := config.ExpandPath(m.form.value(keyFolder), false)
		if err != nil {
			m.problem = err.Error()
			return nil
		}
		return m.open(folder)
	case screenRepository:
		return m.acceptRepository()
	case screenRelated:
		return m.addRelated()
	}
	if m.screen == screenStates {
		m.problem = project.RolesProblem(m.draft.States)
	} else {
		m.problem = m.form.problem()
	}
	if m.problem != "" {
		return nil
	}
	if err := m.answer(); err != nil {
		m.problem = err.Error()
		return nil
	}
	ctx, repo, draft, tracker := m.ctx, m.repo, m.draft, m.board
	secrets := m.secrets
	connect, checkCI := m.opts.Connect, m.opts.CheckCI
	switch m.screen {
	case screenBoard:
		return m.do("Reading the board...", func() (func(*model) tea.Cmd, error) {
			tracker, states, err := readBoard(ctx, connect, draft)
			if err == nil && len(secrets) > 0 {
				err = writeVariables(ctx, repo, secrets)
			}
			return func(m *model) tea.Cmd {
				m.board, m.draft.States = tracker, states
				m.draft.Credential, m.secrets, m.renewed = "", nil, m.renewed || draft.Credential != ""
				m.draft.QueryFilter = tracker.IssueFilter(domain.IssueFilter{OwnOnly: draft.OnlyMine, ExcludeLabel: draft.ExcludeLabel, Extra: draft.ExtraFilter})
				if m.saved && project.RolesProblem(states) != "" {
					return m.enter(screenStates)
				}
				return m.leave()
			}, err
		})
	case screenRepositories:
		return m.checkRepositories()
	case screenWork:
		return m.do("Checking...", func() (func(*model) tea.Cmd, error) {
			return (*model).leave, checkWork(ctx, repo, tracker, connect, draft)
		})
	case screenPublish:
		if draft.Publish != project.PublishAutomatic {
			if !draft.Publishes() {
				m.problem = fmt.Sprintf("to publish with the command, give a state the use %q", project.RolePublished)
				return nil
			}
			break
		}
		return m.do("Reading the CI...", func() (func(*model) tea.Cmd, error) {
			// A CI can be added after the setup; switching on demands it.
			err := checkCIs(ctx, checkCI, repo, draft)
			if errors.Is(err, ErrNoCI) {
				err = nil
			}
			return (*model).leave, err
		})
	}
	return m.leave()
}

// leave goes on to the next section of a new project, or saves one that is
// already set up.
func (m *model) leave() tea.Cmd {
	if m.saved || m.screen == screenHours {
		return m.save()
	}
	return m.enter(m.screen + 1)
}

// save writes the draft. A Sortie at work gets it too.
func (m *model) save() tea.Cmd {
	ctx, repo, draft, stored, saved, renewed := m.ctx, m.repo, m.draft, m.stored, m.saved, m.renewed
	check, services := m.opts.Check, m.opts.Services
	return m.do("Saving...", func() (func(*model) tea.Cmd, error) {
		if saved {
			open, err := draft.OpenWork(repo, stored)
			if err != nil {
				return nil, err
			}
			if len(open) > 0 {
				root, _ := project.WorkspaceRoot(repo) //nolint:errcheck // OpenWork just read it
				return nil, fmt.Errorf("not saved: %s still have work in %s with the repositories as they were. Close those issues first, or delete the folders of the ones whose work is published or not needed", strings.Join(open, ", "), root)
			}
		}
		var err error
		if draft.Port == 0 {
			if draft.Port, err = project.FreePort(); err != nil {
				return nil, err
			}
		}
		if err := project.Save(repo, draft, check); err != nil {
			return nil, err
		}
		notice := "Saved."
		if !saved {
			notice = "Saved in " + project.Dir + ", which Git ignores. Press s to switch the project on."
		} else if renewed || draft.NeedsRestart(stored) {
			// An agent at work continues its session afterwards.
			if status, err := services.Status(ctx, repo); err == nil && status.On {
				if _, err := services.On(ctx, repo); err != nil {
					return nil, fmt.Errorf("saved, but Sortie did not start again: %w", err)
				}
				notice = "Saved, and Sortie started again with the change."
			}
		}
		return func(m *model) tea.Cmd {
			m.draft, m.stored, m.saved, m.notice, m.renewed = draft, draft, true, notice, false
			m.screen, m.at, m.list, m.noCI = screenProject, 0, nil, nil
			if !saved {
				m.screen, m.navigation = screenComplete, 1
			}
			return m.look
		}, nil
	})
}

func checkWork(ctx context.Context, repo string, tracker domain.TrackerAdapter, connect func(project.Settings) (domain.TrackerAdapter, error), s project.Settings) error {
	if s.Expert != "" {
		problem, err := checkExpert(ctx, tracker, s.Expert)
		if err == nil && problem != "" {
			err = errors.New(problem)
		}
		if err != nil {
			return fmt.Errorf("expert: %w", err)
		}
	}
	if len(s.Repositories) == 0 {
		if err := checkBranch(ctx, repo, s.Branch); err != nil {
			return err
		}
	}
	if _, err := readyIssues(ctx, connect, s); err != nil {
		return fmt.Errorf("extra filter: %w", err)
	}
	return nil
}

func checkBranch(ctx context.Context, repo, branch string) error {
	if !hasBranch(ctx, repo, branch) {
		return fmt.Errorf("shared branch: the repository has no origin/%s; if the branch is new, run git fetch first", branch)
	}
	return nil
}

// readyIssues returns the issues Sortie would look at now.
func readyIssues(ctx context.Context, connect func(project.Settings) (domain.TrackerAdapter, error), s project.Settings) ([]domain.Issue, error) {
	tracker, err := connect(s)
	if err != nil {
		return nil, err
	}
	return tracker.FetchCandidateIssues(ctx)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case resultMsg:
		if msg.job != m.job {
			return m, nil // it was canceled
		}
		m.busy, m.cancel = "", nil
		if msg.err != nil {
			m.problem = redact.Mask(msg.err.Error())
			m.pointOut()
			return m, nil
		}
		cmd := msg.apply(&m)
		return m, cmd
	case lookedMsg:
		if msg.err != nil {
			m.problem = redact.Mask(msg.err.Error())
			break
		}
		m.rows = msg.rows
		if m.screen == screenHome {
			m.at = min(m.at, len(m.rows))
		}
		if m.screen == screenQuestions {
			m.at = min(m.at, max(0, len(m.listed())-1))
		}
	case workMsg:
		if msg.repo == m.repo {
			m.work, m.workErr = msg.state, msg.err
		}
	case tickMsg:
		if m.screen == screenIssues && m.current().status.On {
			return m, tea.Batch(m.look, m.readWork, m.tick())
		}
		return m, tea.Batch(m.look, m.tick())
	case secondMsg:
		if m.cancel != nil {
			return m, m.second()
		}
	case versionMsg:
		m.newer = msg.newer
	case tea.PasteMsg:
		if m.picker != nil {
			m.pickKey("", msg.Content)
			return m, nil
		}
		if m.screen == screenWrite && m.navigation == 0 && m.busy == "" && !m.help {
			m.editor.insert(msg.Content)
			return m, nil
		}
		if m.navigation == 0 && m.busy == "" && !m.help && len(m.form.fields) > 0 && m.inForm() {
			m.edit(msg)
		}
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			if m.cancel != nil {
				m.cancel()
			}
			return m, tea.Quit
		}
		if m.busy == "" {
			m.problem, m.notice = "", ""
			cmd := m.key(msg)
			m.pointOut()
			return m, cmd
		}
		if m.cancel != nil && msg.String() == "esc" {
			m.cancel()
			m.job++ // its result is of no use any more
			m.busy, m.cancel, m.notice = "", nil, "Canceled. Nothing changed."
		}
	}
	return m, nil
}

func (m *model) inForm() bool {
	return m.screen == screenFolder || m.screen >= screenBoard && m.screen != screenStates && m.screen != screenRepositories
}

func (m *model) edit(msg tea.Msg) {
	if m.screen != screenBoard {
		m.form.edit(msg)
		if m.form.fields[m.form.at].key == "sprint" && m.form.value("sprint") != "Custom" {
			m.form.set(keyFilter, "")
		}
		if m.form.fields[m.form.at].key == keyFilter {
			m.form.set("sprint", "Custom")
		}
		return
	}
	kind := m.form.value(keyKind)
	oldVar, oldEmail := m.propose()
	m.form.edit(msg)
	m.refreshBoard(kind, oldVar, oldEmail)
}

func (m *model) refreshBoard(kind, oldVar, oldEmail string) {
	chosen := m.tracker(m.form.value(keyKind))
	if chosen.Kind != kind && slices.Contains([]string{"", m.tracker(kind).Endpoint}, m.form.value(keyEndpoint)) {
		m.form.set(keyEndpoint, chosen.Endpoint)
	}
	// A proposal the person did not change follows the tracker and the file.
	// The variable of another tracker is never kept, or its token would go.
	tokenVar, email := m.propose()
	if current := m.form.value(keyTokenVar); tokenVar != oldVar && current == oldVar || chosen.Kind != kind && current == m.draft.TokenVar {
		m.form.set(keyTokenVar, tokenVar)
	}
	m.fitBoard()
	if email != oldEmail && m.form.value(keyEmail) == oldEmail {
		m.form.set(keyEmail, email)
	}
}

// selected moves through n lines.
func (m *model) selected(key string, n int) bool {
	step := map[string]int{"up": -1, "shift+tab": -1, "down": 1, "tab": 1}[key]
	if step == 0 || n == 0 {
		return false
	}
	m.at = (m.at + step + n) % n
	return true
}

// typing reports whether a letter is part of an answer.
func (m *model) typing() bool {
	if m.screen == screenWrite {
		return m.navigation == 0
	}
	return m.inForm() && m.navigation == 0 && len(m.form.fields) > 0 && !m.form.fields[m.form.at].button && len(m.form.fields[m.form.at].choices) == 0
}

// pointOut takes the person to the question a problem is about.
func (m *model) pointOut() {
	if m.problem == "" || !m.inForm() {
		return
	}
	if at := m.form.about(m.problem); at >= 0 {
		m.form.open = m.form.open || m.form.fields[at].advanced
		m.form.at, m.navigation = at, 0
	}
}

func (m *model) key(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if m.help {
		if key == "up" || key == "down" {
			m.scrollBy(map[string]int{"up": -1, "down": 1}[key])
			return nil
		}
		m.help, m.scroll = false, 0
		return nil
	}
	if m.picker != nil {
		m.pickKey(key, msg.Text)
		return nil
	}
	if key == "f1" || key == "?" && !m.typing() {
		m.help, m.scroll = true, 0
		return nil
	}
	switch m.screen {
	case screenHome:
		return m.homeKey(key)
	case screenProject:
		return m.projectKey(key)
	case screenStart, screenComplete, screenAdvice:
		return m.buttonsKey(key)
	case screenQuestions:
		return m.questionsKey(key)
	case screenQuestion:
		return m.questionKey(key)
	case screenWrite:
		return m.writeKey(msg)
	case screenIssues:
		return m.issuesKey(key)
	}

	first, last, at := m.form.first(), m.form.last(), &m.form.at
	switch m.screen {
	case screenStates:
		first, last, at = 0, len(m.draft.States)-1, &m.at
	case screenRepositories:
		first, last, at = 0, len(m.list), &m.at
	}
	if m.navigation > 0 {
		step := map[string]int{"down": 1, "tab": 1, "right": 1, "up": -1, "shift+tab": -1, "left": -1}[key]
		switch {
		case key == "enter" && m.navigation == 1:
			m.navigation = 0
			return m.next()
		case key == "enter", key == "esc":
			m.navigation, key = 0, "esc"
		case step != 0:
			if key == "left" || key == "right" {
				m.navigation = 3 - m.navigation
				return nil
			}
			switch m.navigation += step; m.navigation {
			case 0:
				*at = last
			case 3:
				*at, m.navigation = first, 0
			}
			return nil
		default:
			return nil
		}
	}
	switch {
	case (key == "down" || key == "tab") && *at == last:
		m.navigation = 1
		return nil
	case (key == "up" || key == "shift+tab") && *at == first:
		m.navigation = 2
		return nil
	case key == "enter" && m.screen == screenStates:
		m.pick()
		return nil
	case key == "enter" && m.inForm():
		switch field := m.form.fields[m.form.at]; {
		case field.key == keySuggestQuestionGuide:
			return m.askAdvice(keyQuestionGuide)
		case field.key == keySuggest:
			return m.suggest()
		case field.button:
			m.form.open = !m.form.open
			return nil
		case len(field.choices) > 0:
			m.pick()
			return nil
		}
	}
	switch m.screen {
	case screenRepositories:
		if key != "esc" {
			return m.repositoriesKey(key)
		}
	case screenRepository, screenRelated:
		if key == "esc" {
			m.screen = screenRepositories
			return nil
		}
	}

	switch key {
	case "enter":
		return m.next()
	case "esc":
		switch {
		case m.saved && m.screen != screenFolder:
			m.draft, m.board, m.screen, m.at, m.list = m.stored, nil, screenProject, 0, nil
		case m.screen > screenBoard:
			if err := m.answer(); err != nil && m.screen != screenHours {
				m.problem = err.Error()
				return nil
			}
			return m.enter(m.screen - 1)
		default:
			m.screen, m.at = screenHome, 0
		}
		return nil
	case "ctrl+a":
		if slices.ContainsFunc(m.form.fields, func(f field) bool { return f.key == keySuggest && m.form.shown(f) }) {
			return m.suggest()
		}
		return nil
	}
	if m.screen == screenStates {
		if len(m.draft.States) == 0 || m.selected(key, len(m.draft.States)) {
			return nil
		}
		if step := map[string]int{"left": -1, "right": 1, "space": 1}[key]; step != 0 {
			// The saved settings share the list until the first change.
			m.draft.States = slices.Clone(m.draft.States)
			role := &m.draft.States[m.at].Role
			*role = role.Next(step)
		}
		return nil
	}
	switch key {
	case "up", "shift+tab":
		m.form.move(-1)
	case "down", "tab":
		m.form.move(1)
	default:
		m.edit(msg)
	}
	return nil
}

func (m *model) homeKey(key string) tea.Cmd {
	if m.selected(key, len(m.rows)+1) {
		return nil
	}
	switch key {
	case "enter":
		if m.at < len(m.rows) {
			return m.open(m.rows[m.at].repo)
		}
		m.saved = false
		return m.enter(screenFolder)
	case "a":
		m.saved = false
		return m.enter(screenFolder)
	case "x":
		if m.at < len(m.rows) {
			return m.forget(m.rows[m.at])
		}
	case "u":
		if m.newer == "" {
			return nil
		}
		ctx, version, update := m.ctx, m.newer, m.opts.Update
		return m.do("Installing version "+version+"...", func() (func(*model) tea.Cmd, error) {
			return func(m *model) tea.Cmd { m.updated = version; return tea.Quit }, update(ctx, version)
		})
	case "q", "esc":
		return tea.Quit
	}
	return nil
}

func (m *model) forget(item row) tea.Cmd {
	if item.status.On {
		m.problem = "Switch the project off before you take it off the list."
		return nil
	}
	return m.do("Saving...", func() (func(*model) tea.Cmd, error) {
		return func(m *model) tea.Cmd {
			m.at, m.notice = 0, "Off the list. Its files are still in "+filepath.Join(item.repo, project.Dir)
			return m.look
		}, project.Forget(item.repo)
	})
}

// current returns the last look at the open project.
func (m *model) current() row {
	for _, row := range m.rows {
		if row.repo == m.repo {
			return row
		}
	}
	return row{repo: m.repo}
}

func (m *model) projectKey(key string) tea.Cmd {
	if m.selected(key, atDaemon+1) {
		return nil
	}
	ctx, repo, stored := m.ctx, m.repo, m.stored
	switch key {
	case "enter":
		if m.at < len(sectionNames) {
			return m.enter(screenBoard + screen(m.at))
		}
		if m.at == atQuestions {
			m.screen, m.at = screenQuestions, 0
			return nil
		}
		if m.at == atIssues {
			return m.openIssues()
		}
		fallthrough
	case "s":
		if m.current().status.On {
			services := m.opts.Services
			return m.do("Switching off...", func() (func(*model) tea.Cmd, error) {
				return func(m *model) tea.Cmd { m.notice = "The project is off."; return m.look }, services.Off(ctx, repo)
			})
		}
		connect, checkCI := m.opts.Connect, m.opts.CheckCI
		return m.do("Reading which issues are ready...", func() (func(*model) tea.Cmd, error) {
			if stored.Publish == project.PublishAutomatic {
				if err := checkCIs(ctx, checkCI, repo, stored); err != nil {
					return noCIScreen(err)
				}
			}
			issues, err := readyIssues(ctx, connect, stored)
			return func(m *model) tea.Cmd { m.ready, m.screen, m.navigation = issues, screenStart, 1; return nil }, err
		})
	case "esc":
		m.screen, m.at = screenHome, 0
	case "q":
		return tea.Quit
	}
	return nil
}

func (m *model) switchOn() tea.Cmd {
	ctx, repo, services := m.ctx, m.repo, m.opts.Services
	return m.do("Switching on...", func() (func(*model) tea.Cmd, error) {
		note, err := services.On(ctx, repo)
		return func(m *model) tea.Cmd {
			m.screen, m.notice = screenProject, "The project is on, and starts with the computer."
			if note != "" {
				m.notice = "The project is on. " + note
			}
			return m.look
		}, err
	})
}

// suggest asks for what the open section has a suggestion for: the delivery
// guide in Publish, and the commands elsewhere.
func (m *model) suggest() tea.Cmd {
	if m.screen == screenPublish {
		return m.askAdvice(keyGuide)
	}
	return m.askAdvice("")
}

// askAdvice asks an agent for the guide that answers the question guide, or
// for the commands of the open repository when it is empty. Nothing changes
// until the person accepts them, and Esc stops the wait.
func (m *model) askAdvice(guide string) tea.Cmd {
	repo, branch, provider, chosen := m.adviceRepo(), m.form.value(keyBranch), m.draft.CI, m.draft.Model
	repos, current := m.guideRepos(), m.form.value(guide)
	m.advised, m.advisedGuide = m.screen, guide
	ctx, cancel := context.WithCancel(m.ctx)
	ask := m.do("Waiting for the suggestion...", func() (func(*model) tea.Cmd, error) {
		defer cancel()
		var advice Advice
		var err error
		switch guide {
		case keyGuide:
			advice, err = adviseGuide(ctx, deliveryGuide, repos, current, chosen)
		case keyQuestionGuide:
			advice, err = adviseGuide(ctx, questionGuide, repos, current, chosen)
		default:
			advice, err = advise(ctx, repo, branch, provider, chosen)
		}
		if err != nil {
			err = fmt.Errorf("no suggestion: %w. Try again, or fill in the fields yourself", err)
		}
		return func(m *model) tea.Cmd {
			m.advice, m.screen, m.navigation, m.scroll = advice, screenAdvice, 1, 0
			return nil
		}, err
	})
	m.cancel, m.since = cancel, time.Now()
	return tea.Batch(ask, m.second())
}

// second asks for the next look at the time a wait has taken.
func (m *model) second() tea.Cmd {
	if m.opts.Refresh <= 0 {
		return nil
	}
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return secondMsg{} })
}

// adviceRepo is the repository whose questions are open.
func (m *model) adviceRepo() string {
	if m.screen == screenRepository {
		return m.list[m.which].Source
	}
	return m.repo
}

// guideRepos are the repositories whose documents say how the team writes.
func (m *model) guideRepos() []string {
	var repos []string
	for _, r := range m.draft.Repositories {
		if r.Use != project.UseNone {
			repos = append(repos, r.Source)
		}
	}
	if len(repos) == 0 {
		return []string{m.repo}
	}
	return repos
}

func (m *model) scrollBy(step int) {
	_, most := m.compose()
	m.scroll = min(max(min(m.scroll, most)+step, 0), most)
}

// buttonsKey works the screens that only have buttons.
func (m *model) buttonsKey(key string) tea.Cmd {
	n := len(m.buttons())
	step := map[string]int{"right": 1, "tab": 1, "down": 1, "left": -1, "shift+tab": -1, "up": -1}[key]
	if m.screen == screenAdvice && (key == "up" || key == "down") {
		m.scrollBy(step)
		return nil
	}
	if step != 0 {
		m.navigation = (max(m.navigation, 1)-1+step+n)%n + 1
		return nil
	}
	if key == "enter" && m.navigation == n {
		key = "esc"
	}
	switch m.screen {
	case screenComplete:
		switch key {
		case "esc":
			return tea.Quit
		case "enter":
			m.screen = screenProject
			m.notice = "Saved in " + project.Dir
		}
	case screenStart:
		switch key {
		case "esc":
			m.screen = screenProject
		case "enter":
			return m.switchOn()
		}
	case screenAdvice:
		if key == "enter" && m.navigation == 2 {
			key = "c"
		}
		return m.adviceKey(key)
	}
	return nil
}

func (m *model) adviceKey(key string) tea.Cmd {
	if key != "enter" && key != "c" && key != "esc" {
		return nil
	}
	m.navigation = 0
	m.screen = m.advised
	if key == "esc" {
		m.notice = "Your answers were kept."
		return nil
	}
	for key, value := range map[string]string{keyBranch: m.advice.Branch, keyInstall: m.advice.Install, keyChecks: m.advice.Checks, m.advisedGuide: m.advice.Guide} {
		if value != "" {
			m.form.set(key, value)
		}
	}
	m.notice = "The suggestion is filled in. Look it over, then continue."
	confirm := m.advice.confirmation()
	if key == "c" && m.advice.CI != "" {
		file, err := writeCI(m.adviceRepo(), m.advice.CI)
		if err != nil {
			m.problem = err.Error()
			return nil
		}
		confirm = confirmCI
		m.notice = "Created " + file + ". Commit it to the shared branch before you publish automatically."
	}
	if confirm != "" {
		// A single repository has the question in Publish.
		if m.form.set(keyConfirm, confirm); m.screen == screenWork {
			m.draft.ChecksOnly = confirm == confirmChecks
		}
	}
	return nil
}

// confirmed returns what confirms a publish of the repository whose questions
// are open.
func (m model) confirmed() string {
	if answer := m.form.value(keyConfirm); answer != "" {
		return answer
	}
	return confirmation(m.draft.ChecksOnly)
}

func (m *model) sprintChoice() {
	preset := m.tracker(m.draft.Kind).ActiveSprint
	if preset == "" {
		return
	}
	f := &m.form
	i := slices.IndexFunc(f.fields, func(v field) bool { return v.key == keyFilter })
	choice := "Custom"
	switch f.value(keyFilter) {
	case "":
		choice = "Any sprint"
	case preset, "openSprints()":
		choice = "Active sprint"
		f.set(keyFilter, "")
	}
	f.fields[i].label = "Advanced filter"
	f.fields = slices.Insert(f.fields, i, field{key: "sprint", group: "Issues", label: "Filter", choices: []string{"Any sprint", "Active sprint", "Custom"}, value: choice, help: "Choose Active sprint or type an advanced filter below."})
}
