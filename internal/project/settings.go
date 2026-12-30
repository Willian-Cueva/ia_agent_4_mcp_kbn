// Package project keeps what a person chose for one repository: the settings,
// the workflow written from them, and the list of repositories on the machine.
package project

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"text/template"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/registry"
)

// Role is what the workflow does with one state of the board.
type Role int

const (
	RoleNone Role = iota
	RoleStart
	RoleWorking
	RoleQuestion
	RoleReview
	RolePublished
	RoleDone
	roleCount
)

var roleTexts = [roleCount]struct{ name, help string }{
	RoleNone:      {"Leave alone", "Sortie never picks up or moves issues here."},
	RoleStart:     {"Start work", "Sortie starts an agent on issues in this state."},
	RoleWorking:   {"In progress", "Issues move here when an agent starts. Sortie also picks up issues it finds here."},
	RoleQuestion:  {"Waiting for an answer", "Issues wait here after the agent asks a question."},
	RoleReview:    {"Hand off for review", "Finished issues move here. With automatic publish, once their work is published and confirmed."},
	RolePublished: {"Published", "Published issues move here, when that is not the review state. Issues that depend on them can then start."},
	RoleDone:      {"Closed", "The issue has ended. Sortie cleans up after it and never moves issues here."},
}

func (r Role) String() string { return roleTexts[r].name }

// Help says what happens to issues in a state with the role.
func (r Role) Help() string { return roleTexts[r].help }

// Next returns the role step places after r, going around.
func (r Role) Next(step int) Role { return (r + Role(step) + roleCount) % roleCount }

// roleKeys name the roles in the settings file.
var roleKeys = [roleCount]string{"none", "start", "working", "question", "review", "published", "done"}

// MarshalText returns the role's name in the settings file.
func (r Role) MarshalText() ([]byte, error) { return []byte(roleKeys[r]), nil }

// UnmarshalText reads a role from its name in the settings file.
func (r *Role) UnmarshalText(text []byte) error {
	i := slices.Index(roleKeys[:], string(text))
	if i < 0 {
		return fmt.Errorf("unknown use of a state: %q", text)
	}
	*r = Role(i)
	return nil
}

// shared reports whether several states can have the role.
func (r Role) shared() bool { return r == RoleNone || r == RoleStart || r == RoleDone }

// StateRole pairs a state, named as the board shows it, with its role.
type StateRole struct {
	Name string `json:"name"`
	Role Role   `json:"role"`
}

// Ways to deliver finished work.
const (
	PublishAutomatic = "automatic" // Sortie pushes, and waits for CI where there is one
	PublishCommand   = "command"   // a person runs sortie publish
)

// Schedule is the time a project may start new issues in.
type Schedule struct {
	Days     []string `json:"days"` // mon to sun
	From     string   `json:"from"`
	To       string   `json:"to"`
	Timezone string   `json:"timezone,omitempty"` // empty for the machine's own
}

// Settings holds the answers a project's workflow is written from. They name
// where the tracker's token is and never hold it.
type Settings struct {
	Kind     string `json:"tracker"`
	Endpoint string `json:"site"`
	Project  string `json:"project"`
	EnvFile  string `json:"env_file"`           // absolute path of the file with the token, see [EnvPath]
	TokenVar string `json:"token_var"`          // its variable
	UserVar  string `json:"user_var,omitempty"` // variable of the account, when TokenVar holds only the token

	// Credential is one that is still being tried. It is never saved, and
	// takes the place of the variables until they hold it.
	Credential string `json:"-"`

	States       []StateRole `json:"states"`
	OnlyMine     bool        `json:"only_mine"`
	ExcludeLabel string      `json:"exclude_label,omitempty"`
	ExtraFilter  string      `json:"extra_filter,omitempty"` // in the tracker's own syntax
	QueryFilter  string      `json:"query_filter"`           // the tracker's filter for the three above

	Expert       string `json:"expert,omitempty"`
	QuestionMode string `json:"question_mode,omitempty"` // who answers, as in the workflow; empty asks Expert everything
	MinorDoubts  bool   `json:"minor_doubts,omitempty"`  // the agent settles small technical ones itself
	// AskOnlyStuck leaves questions for when an agent cannot continue. Unset,
	// it also asks when a wrong guess would matter, and settles the rest.
	AskOnlyStuck bool `json:"ask_only_stuck,omitempty"`
	// QuestionGuide says how to prepare and write a question for the person
	// who answers it, or names the file of the repository that does.
	QuestionGuide string            `json:"question_guide,omitempty"`
	Branch        string            `json:"branch"`              // shared branch on origin
	Install       string            `json:"install,omitempty"`   // shell command run in every new worktree
	Checks        string            `json:"checks"`              // shell command run before a publish
	Variables     map[string]string `json:"variables,omitempty"` // for the agent, Install, Checks, and the hooks of the repository
	Orchestrator  string            `json:"orchestrator,omitempty"`
	Model         string            `json:"model,omitempty"` // of the orchestrator; empty for its own
	Instructions  string            `json:"instructions,omitempty"`
	AtOnce        int               `json:"at_once"`

	Publish        string `json:"publish"`
	CI             string `json:"ci,omitempty"`
	CIRepository   string `json:"ci_repository,omitempty"` // owner/name
	ChecksOnly     bool   `json:"checks_only,omitempty"`   // a publish does not wait for CI
	CITokenCommand string `json:"ci_token_command,omitempty"`
	Comment        string `json:"comment"`
	FailureComment string `json:"failure_comment,omitempty"`

	// DeliveryGuide says how to describe finished work to the people who
	// continue from it, or names the file of the repository that does. With one,
	// the agent writes the comment, and Comment is for when it wrote none.
	DeliveryGuide string `json:"delivery_guide,omitempty"`

	// Repositories is empty when the project is one repository, which Branch,
	// Install, Checks, CIRepository, and ChecksOnly are for. Otherwise each has its own.
	Repositories []Repository `json:"repositories,omitempty"`

	Schedule *Schedule `json:"schedule,omitempty"` // nil for any time
	Port     int       `json:"port"`               // of the dashboard
}

// roleWords are parts of state names, in English and Spanish, that hint at a
// role. They only choose the suggestion a person then reviews.
var roleWords = []struct {
	role  Role
	words []string
}{
	{RoleQuestion, []string{"blocked", "bloquead"}},
	{RolePublished, []string{"staging", "published", "publicad"}},
	{RoleReview, []string{"review", "revis", "approv", "aprob"}},
	{RoleWorking, []string{"progress", "doing", "development", "curso", "progreso", "desarrollo"}},
	{RoleDone, []string{"done", "complete", "closed", "finaliz", "terminad", "hecho", "hecha", "cerrad"}},
	{RoleStart, []string{"to do", "todo", "por hacer", "ready", "priorit", "reparaci"}},
}

// Suggest proposes a role for every state from its category and its name. A
// state nothing is recognized in is left alone, and a role that takes one
// state goes to the first match.
func Suggest(states []domain.BoardState) []StateRole {
	out := make([]StateRole, len(states))
	taken := map[Role]bool{}
	for i, state := range states {
		role := RoleNone
		name := strings.ToLower(state.Name)
		if state.Category == domain.BoardDone {
			role = RoleDone
		} else {
			for _, hint := range roleWords {
				if hint.role == RoleDone && state.Category != "" {
					continue // the tracker says it is not done
				}
				if slices.ContainsFunc(hint.words, func(word string) bool { return strings.Contains(name, word) }) {
					role = hint.role
					break
				}
			}
		}
		// A second review column usually follows the publish.
		if role == RoleReview && taken[RoleReview] {
			role = RolePublished
		}
		if !role.shared() && taken[role] {
			role = RoleNone
		}
		taken[role] = true
		out[i] = StateRole{Name: state.Name, Role: role}
	}
	return out
}

// RolesProblem says what keeps the roles from making a workflow, or returns
// an empty text.
func RolesProblem(states []StateRole) string {
	var count [roleCount]int
	for _, state := range states {
		count[state.Role]++
	}
	var problems []string
	for role := range roleCount {
		switch {
		case count[role] == 0 && (role == RoleStart || role == RoleReview || role == RoleDone):
			problems = append(problems, fmt.Sprintf("%q needs a state", role))
		case count[role] > 1 && !role.shared():
			problems = append(problems, fmt.Sprintf("%q takes one state", role))
		}
	}
	// These two settings accept a $VAR reference, and have no way to escape it.
	for _, state := range states {
		if strings.HasPrefix(strings.TrimSpace(state.Name), "$") && (state.Role == RoleWorking || state.Role == RoleReview) {
			problems = append(problems, fmt.Sprintf("%q cannot be used for %q, because Sortie would read it as an environment variable", state.Name, state.Role))
		}
	}
	return strings.Join(problems, "; ")
}

// StateFor returns the state that has a role taking one state, or "".
func StateFor(states []StateRole, role Role) string {
	for _, state := range states {
		if state.Role == role {
			return state.Name
		}
	}
	return ""
}

// StatesFor returns the states that have one of the roles, in board order.
func StatesFor(states []StateRole, roles ...Role) []string {
	var names []string
	for _, state := range states {
		if slices.Contains(roles, state.Role) {
			names = append(names, state.Name)
		}
	}
	return names
}

//go:embed workflow.tmpl
var workflowText string

var workflowTemplate = template.Must(template.New("workflow").Delims("[[", "]]").Option("missingkey=error").
	Funcs(template.FuncMap{"yaml": yamlValue, "sh": shellQuote, "prompt": promptText}).Parse(workflowText))

// Delivered returns the state finished issues end in: the published one, or
// the review one when the board has no other.
func (s Settings) Delivered() string {
	if published := StateFor(s.States, RolePublished); published != "" {
		return published
	}
	return StateFor(s.States, RoleReview)
}

// TokenReference returns the credential the tracker expects, as the variables
// that hold it.
func (s Settings) TokenReference() string {
	if s.UserVar != "" {
		return "$" + s.UserVar + ":$" + s.TokenVar
	}
	return "$" + s.TokenVar
}

// NeedsRestart reports whether a running Sortie would go on with a setting of
// old. It picks up by itself what is left out of the comparison.
func (s Settings) NeedsRestart(old Settings) bool {
	old.Orchestrator, old.Model, old.Instructions = s.Orchestrator, s.Model, s.Instructions
	old.AtOnce, old.Schedule, old.QuestionGuide = s.AtOnce, s.Schedule, s.QuestionGuide
	old.AskOnlyStuck, old.MinorDoubts = s.AskOnlyStuck, s.MinorDoubts
	if (s.DeliveryGuide == "") == (old.DeliveryGuide == "") {
		old.DeliveryGuide = s.DeliveryGuide // only the prompt has its text
	}
	return !reflect.DeepEqual(s, old)
}

// Publishes reports whether the workflow publishes work at all: a person's
// publish needs a state of its own to move issues to.
func (s Settings) Publishes() bool {
	return s.Publish == PublishAutomatic || StateFor(s.States, RolePublished) != ""
}

// Render returns the workflow for the project at the absolute path repo: a
// repository, or a folder with several.
func (s Settings) Render(repo string) (string, error) {
	agentConfig, err := s.agentConfig()
	if err != nil {
		return "", err
	}
	review := StateFor(s.States, RoleReview)
	if s.Publish == PublishAutomatic {
		review = s.Delivered()
	}
	atOnce, places := max(s.AtOnce, 1), s.Places(repo)
	// A repository inside another one is made after it.
	outermost := slices.SortedFunc(slices.Values(places), func(a, b Place) int { return strings.Compare(a.Path, b.Path) })
	nested := slices.ContainsFunc(places, func(a Place) bool {
		return slices.ContainsFunc(places, func(b Place) bool { return inside(a.Source, b.Source) })
	})
	var b strings.Builder
	err = workflowTemplate.Execute(&b, map[string]any{
		"S":          s,
		"Token":      s.TokenReference(),
		"Repository": repo,
		"Name":       ID(repo),
		"Places":     places,
		"Outermost":  outermost,
		"Nested":     nested,
		// The instructions of a repository are for its own folder.
		"General":     !slices.ContainsFunc(places, func(p Place) bool { return p.Source == repo }),
		"HookTimeout": 600000 * max(len(places), 1),
		"Active":      StatesFor(s.States, RoleStart, RoleWorking),
		"Working":     StateFor(s.States, RoleWorking),
		"Review":      review,
		"Question":    StateFor(s.States, RoleQuestion),
		"Classifies":  s.QuestionMode == config.QuestionsReview || s.QuestionMode == config.QuestionsDirect,
		"Delivered":   s.Delivered(),
		"Publishes":   s.Publishes(),
		"Automatic":   s.Publish == PublishAutomatic,
		"Terminal":    StatesFor(s.States, RoleDone),
		"AtOnce":      atOnce,
		"AgentConfig": agentConfig,
	})
	return b.String(), err
}

// agentConfig is the OpenCode configuration of an unattended run. An agent's
// own permissions win over the general ones, so the chosen orchestrator is
// also told not to ask.
func (s Settings) agentConfig() (string, error) {
	noQuestions := map[string]any{"question": "deny"}
	permission := map[string]any{
		"bash":               map[string]any{"*": "allow", "git push*": "deny"},
		"external_directory": "deny",
		"question":           "deny",
	}
	settings := map[string]any{"share": "disabled", "permission": permission}
	// A question the agent left by itself would skip who has to see it first.
	if s.QuestionMode != "" && StateFor(s.States, RoleQuestion) != "" {
		words := []string{s.Kind}
		if meta, _ := registry.Trackers.Meta(s.Kind); meta.Setup != nil && len(meta.Setup.AgentTools) > 0 {
			words = meta.Setup.AgentTools
		}
		for _, word := range words {
			permission["*"+word+"*"] = "deny"
		}
	}
	if s.Orchestrator != "" {
		settings["default_agent"] = s.Orchestrator
		settings["agent"] = map[string]any{s.Orchestrator: map[string]any{"permission": noQuestions}}
	}
	return yamlValue(settings)
}

// yamlValue writes a text or a list of texts as JSON, which YAML reads as is.
func yamlValue(v any) (string, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(v)
	return strings.TrimSpace(b.String()), err
}

func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// promptText keeps the workflow's own template from reading braces in text.
func promptText(text string) string {
	return strings.ReplaceAll(text, "{{", `{{ "{{" }}`)
}
