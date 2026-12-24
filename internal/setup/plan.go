package setup

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"text/template"

	"github.com/sortie-ai/sortie/internal/domain"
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
	RoleQuestion:  {"Waiting for an answer", "Issues wait here after the agent asks the expert a question."},
	RoleReview:    {"Hand off for review", "Issues move here when the agent finishes. Nothing is published yet."},
	RolePublished: {"Published", "sortie publish moves issues here. Issues that depend on them can then start."},
	RoleDone:      {"Closed", "The issue has ended. Sortie cleans up after it and never moves issues here."},
}

func (r Role) String() string { return roleTexts[r].name }

// shared reports whether several states can have the role.
func (r Role) shared() bool { return r == RoleNone || r == RoleStart || r == RoleDone }

// StateRole pairs a state, named as the board shows it, with its role.
type StateRole struct {
	Name string
	Role Role
}

// Plan holds the answers a workflow is written from.
type Plan struct {
	Kind        string
	Endpoint    string
	Project     string
	Token       string // never rendered
	QueryFilter string
	States      []StateRole
	Expert      string
	Repository  string // absolute path of the local clone
	Branch      string // shared branch on origin
	Checks      string // shell command run before a publish
	Comment     string // publish comment template
	Model       string // empty for the agent's default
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

// rolesProblem says what keeps the roles from making a workflow, or returns
// an empty text.
func rolesProblem(states []StateRole) string {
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

// stateFor returns the state that has a role taking one state, or "".
func stateFor(states []StateRole, role Role) string {
	for _, state := range states {
		if state.Role == role {
			return state.Name
		}
	}
	return ""
}

func statesFor(states []StateRole, roles ...Role) []string {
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
	Funcs(template.FuncMap{"yaml": yamlValue, "sh": shellQuote}).Parse(workflowText))

// Render returns the workflow file for the plan. The token is not in it.
func Render(plan Plan) (string, error) {
	var b strings.Builder
	err := workflowTemplate.Execute(&b, map[string]any{
		"Plan":      plan,
		"Active":    statesFor(plan.States, RoleStart, RoleWorking),
		"Working":   stateFor(plan.States, RoleWorking),
		"Review":    stateFor(plan.States, RoleReview),
		"Question":  stateFor(plan.States, RoleQuestion),
		"Published": stateFor(plan.States, RolePublished),
		"Terminal":  statesFor(plan.States, RoleDone),
	})
	return b.String(), err
}

// Name identifies the tracker project in file names. It includes the site,
// because project keys repeat across sites.
func (p Plan) Name() string {
	name := p.Project
	if site, err := url.Parse(p.Endpoint); err == nil && site.Host != "" {
		name = site.Host + "-" + name
	}
	return strings.Map(func(r rune) rune {
		if r == '.' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, name)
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
