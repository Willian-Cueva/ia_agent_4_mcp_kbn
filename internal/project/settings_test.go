package project

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"text/template"

	"gopkg.in/yaml.v3"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/publish"
)

func roles(states []StateRole) []Role {
	out := make([]Role, len(states))
	for i, state := range states {
		out[i] = state.Role
	}
	return out
}

func TestSuggest(t *testing.T) {
	t.Parallel()

	const waiting, started, done = domain.BoardWaiting, domain.BoardStarted, domain.BoardDone
	tests := []struct {
		name   string
		states []domain.BoardState
		want   []Role
	}{
		{
			"Spanish board",
			[]domain.BoardState{
				{Name: "Finalizada", Category: done}, {Name: "Tareas por hacer", Category: waiting},
				{Name: "En revisión", Category: started}, {Name: "Revisión | BACKEND", Category: started},
				{Name: "Bloqueado", Category: waiting}, {Name: "En curso", Category: started},
				{Name: "En reparación", Category: started}, {Name: "PRIORITARIO", Category: waiting},
				{Name: "Esperando ajustes", Category: started}, {Name: "Backlog", Category: waiting},
			},
			[]Role{RoleDone, RoleStart, RoleReview, RolePublished, RoleQuestion, RoleWorking, RoleStart, RoleStart, RoleNone, RoleNone},
		},
		{
			"English board",
			[]domain.BoardState{
				{Name: "To Do", Category: waiting}, {Name: "In Progress", Category: started}, {Name: "Doing", Category: started},
				{Name: "In Review", Category: started}, {Name: "On Hold", Category: started}, {Name: "Staging", Category: started},
				{Name: "Done", Category: done}, {Name: "Won't do", Category: done},
			},
			[]Role{RoleStart, RoleWorking, RoleNone, RoleReview, RoleNone, RolePublished, RoleDone, RoleDone},
		},
		{"no category and an unknown name", []domain.BoardState{{Name: "Zeta"}}, []Role{RoleNone}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := roles(Suggest(tt.states)); !slices.Equal(got, tt.want) {
				t.Errorf("Suggest = %v, want %v", got, tt.want)
			}
		})
	}
}

func fullSettings() Settings {
	return Settings{
		Kind: "jira", Endpoint: "https://x.example.com", Project: "KAN", EnvFile: "/srv/app/.env", TokenVar: "JIRA_TOKEN",
		QueryFilter: "assignee = currentUser()",
		States: []StateRole{
			{Name: "Por hacer", Role: RoleStart}, {Name: "En curso", Role: RoleWorking}, {Name: `Rev "x" | B`, Role: RoleReview},
			{Name: "Bloqueado", Role: RoleQuestion}, {Name: "Revisión | BACKEND", Role: RolePublished},
			{Name: "Finalizada", Role: RoleDone}, {Name: "Esperando ajustes"},
		},
		Expert: "Willian Cueva", Branch: "staging", Install: "npm ci", Checks: "npm test && echo {{x}}",
		Comment: "Publicado: {{ .merge }}", Publish: PublishCommand, Orchestrator: "gentle-orchestrator", Model: "p/m",
		Instructions: "El texto visible va en {{español}}.", Port: 7700,
	}
}

func frontMatter(t *testing.T, s Settings) (map[string]any, string) {
	t.Helper()
	text, err := s.Render("/srv/it's mine/app")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	parts := strings.SplitN(text, "---\n", 3)
	var got map[string]any
	if err := yaml.Unmarshal([]byte(parts[1]), &got); err != nil {
		t.Fatalf("front matter: %v\n%s", err, text)
	}
	return got, parts[2]
}

func TestRender(t *testing.T) {
	t.Parallel()

	got, prompt := frontMatter(t, fullSettings())
	if !strings.Contains(prompt, "`incomplete`") {
		t.Error("the prompt does not say how to report incomplete work")
	}
	tracker := got["tracker"].(map[string]any)
	for key, want := range map[string]string{
		"active_states": "[Por hacer En curso]", "in_progress_state": "En curso", "handoff_state": `Rev "x" | B`,
		"terminal_states": "[Finalizada]", "unblock_states": "[Revisión | BACKEND]", "api_key": "$JIRA_TOKEN", "env_file": "/srv/app/.env",
		"query_filter": "assignee = currentUser()", "project": "KAN",
	} {
		if text := fmt.Sprint(tracker[key]); text != want {
			t.Errorf("tracker.%s = %q, want %q", key, text, want)
		}
	}
	if text := fmt.Sprint(got["questions"]); text != "map[expert:Willian Cueva state:Bloqueado]" {
		t.Errorf("questions = %s", text)
	}
	if text := fmt.Sprint(got["publish"]); text != "map[branch:staging commands:[npm ci npm test && echo {{x}}] comment:Publicado: {{ .merge }} target_state:Revisión | BACKEND]" {
		t.Errorf("publish = %s", text)
	}
	if _, ok := got["schedule"]; ok {
		t.Error("a project without hours has a schedule")
	}
	hook := got["hooks"].(map[string]any)["after_create"].(string)
	if !strings.Contains(hook, `'/srv/it'\''s mine/app'`) || !strings.Contains(hook, "\nnpm ci") {
		t.Errorf("after_create = %s", hook)
	}
	if out, err := exec.Command("sh", "-n", "-c", hook).CombinedOutput(); err != nil { //nolint:gosec // syntax check of the generated script
		t.Errorf("after_create: %v %s", err, out)
	}

	block := got["agent-client-protocol"].(map[string]any)
	var agent struct {
		DefaultAgent string `json:"default_agent"`
		Agent        map[string]struct{ Permission map[string]string }
		Permission   map[string]any
	}
	if err := json.Unmarshal([]byte(block["env"].(map[string]any)["OPENCODE_CONFIG_CONTENT"].(string)), &agent); err != nil {
		t.Fatal(err)
	}
	if block["model"] != "p/m" || agent.DefaultAgent != "gentle-orchestrator" || agent.Agent["gentle-orchestrator"].Permission["question"] != "deny" ||
		fmt.Sprint(agent.Permission["bash"]) != "map[*:allow git push*:deny]" {
		t.Errorf("agent = %+v, model %v", agent, block["model"])
	}

	var rendered strings.Builder
	parsed, err := template.New("").Parse(prompt)
	if err == nil {
		err = parsed.Execute(&rendered, map[string]any{"issue": map[string]any{"identifier": "KAN-1", "title": "t", "description": "d"}, "park": nil})
	}
	for _, want := range []string{"issue KAN-1", "write `blocked`", "npm test && echo {{x}}", "va en {{español}}."} {
		if err != nil || !strings.Contains(rendered.String(), want) {
			t.Errorf("prompt lacks %q (%v):\n%s", want, err, rendered.String())
		}
	}
	if text, _ := fullSettings().Render("/srv/app"); strings.Contains(text, "Esperando") {
		t.Error("a state left alone is in the workflow")
	}
}

func TestRenderAutomaticPublishAndSchedule(t *testing.T) {
	t.Parallel()

	s := fullSettings()
	s.Publish, s.CI, s.CIRepository, s.CITokenCommand = PublishAutomatic, "github", "o/r", "gh auth token"
	s.UserVar, s.AtOnce = "JIRA_EMAIL", 3
	s.Schedule = &Schedule{Days: []string{"mon", "fri"}, From: "08:00", To: "18:00", Timezone: "America/Guayaquil"}
	got, _ := frontMatter(t, s)
	tracker := got["tracker"].(map[string]any)
	if tracker["handoff_state"] != "Revisión | BACKEND" || tracker["api_key"] != "$JIRA_EMAIL:$JIRA_TOKEN" {
		t.Errorf("tracker = %v", tracker)
	}
	if text := fmt.Sprint(got["publish"].(map[string]any)["automatic"]); text != "map[ci:github repository:o/r token_command:gh auth token]" {
		t.Errorf("automatic = %s", text)
	}
	if text := fmt.Sprint(got["schedule"]); text != "map[days:[mon fri] from:08:00 timezone:America/Guayaquil to:18:00]" {
		t.Errorf("schedule = %s", text)
	}
	if n := got["agent"].(map[string]any)["max_concurrent_agents"]; n != 3 {
		t.Errorf("max_concurrent_agents = %v", n)
	}

	// Without a state of its own, published work goes to the review state.
	s.States[4].Role = RoleNone
	got, _ = frontMatter(t, s)
	if state := got["publish"].(map[string]any)["target_state"]; state != `Rev "x" | B` {
		t.Errorf("target_state = %v", state)
	}
}

// The variables of the project reach the agent, the install command, and the
// publish, whatever characters they hold.
func TestRenderVariables(t *testing.T) {
	t.Parallel()

	const value = `/srv/it's "mine" $HOME: #1`
	s := fullSettings()
	s.Install = `printf %s "$SCHEMA_PATH"`
	s.Variables = map[string]string{"SCHEMA_PATH": value, "EMPTY": ""}
	got, _ := frontMatter(t, s)
	env := got["agent-client-protocol"].(map[string]any)["env"].(map[string]any)
	if env["SCHEMA_PATH"] != value || env["EMPTY"] != "" || env["OPENCODE_CONFIG_CONTENT"] == nil {
		t.Errorf("agent env = %v", env)
	}
	if env := got["publish"].(map[string]any)["env"]; !reflect.DeepEqual(env, map[string]any{"SCHEMA_PATH": value, "EMPTY": ""}) {
		t.Errorf("publish.env = %v", env)
	}
	hook := "git() { :; }\n" + got["hooks"].(map[string]any)["after_create"].(string)
	if out, err := exec.Command("sh", "-c", hook).CombinedOutput(); err != nil || string(out) != value { //nolint:gosec // the generated script, with git replaced
		t.Errorf("install printed %q, %v", out, err)
	}

	old := s
	old.Variables = nil
	if !s.NeedsRestart(old) {
		t.Error("a running project would keep the old variables")
	}
}

func TestRenderLeavesOutUnusedBlocks(t *testing.T) {
	t.Parallel()

	s := fullSettings()
	s.QueryFilter, s.Model, s.Orchestrator, s.Install = "", "", "", ""
	s.States[1].Role = RoleNone
	s.States[3].Role = RoleNone
	s.States[4].Role = RoleNone
	got, prompt := frontMatter(t, s)
	tracker := got["tracker"].(map[string]any)
	for _, key := range []string{"in_progress_state", "unblock_states", "query_filter"} {
		if value, ok := tracker[key]; ok {
			t.Errorf("tracker.%s = %v, want it absent", key, value)
		}
	}
	for _, key := range []string{"questions", "publish"} {
		if value, ok := got[key]; ok {
			t.Errorf("%s = %v, want it absent", key, value)
		}
	}
	if strings.Contains(prompt, "`blocked`") {
		t.Error("the prompt asks for questions nobody would answer")
	}
	if text := fmt.Sprint(got["agent-client-protocol"]); strings.Contains(text, "default_agent") {
		t.Errorf("agent = %s", text)
	}
}

func TestRolesProblem(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		states []StateRole
		want   string
	}{
		{"complete", fullSettings().States, ""},
		{"missing", []StateRole{{Name: "A", Role: RoleWorking}, {Name: "B", Role: RoleDone}}, `"Start work" needs a state; "Hand off for review" needs a state`},
		{"repeated", append(fullSettings().States, StateRole{Name: "Z", Role: RoleReview}), `"Hand off for review" takes one state`},
		{"read as a variable", []StateRole{{Name: "$A", Role: RoleStart}, {Name: " $B", Role: RoleReview}, {Name: "C", Role: RoleDone}}, `" $B" cannot be used for "Hand off for review", because Sortie would read it as an environment variable`},
		{"several to start and to end", append(fullSettings().States, StateRole{Name: "Y", Role: RoleStart}, StateRole{Name: "Z", Role: RoleDone}), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := RolesProblem(tt.states); got != tt.want {
				t.Errorf("RolesProblem = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSuggestDoneWithoutCategories(t *testing.T) {
	t.Parallel()

	got := Suggest([]domain.BoardState{{Name: "Por hacer"}, {Name: "Finalizada"}, {Name: "Done"}, {Name: "Casi terminado", Category: domain.BoardStarted}})
	want := []StateRole{{"Por hacer", RoleStart}, {"Finalizada", RoleDone}, {"Done", RoleDone}, {"Casi terminado", RoleNone}}
	if !slices.Equal(got, want) {
		t.Errorf("Suggest = %v, want %v", got, want)
	}
}

// Every way to route questions tells the agent what it needs, and a project
// without a choice keeps the workflow it had.
func TestRenderQuestionModes(t *testing.T) {
	t.Parallel()

	const denied = `"*test*":"deny"`
	for _, tt := range []struct {
		mode, questions string
		minor           bool
		has, lacks      []string
	}{
		{"", "map[expert:Willian Cueva state:Bloqueado]", false, []string{"business decision", "write `blocked`"}, []string{"`technical`", "small technical doubts", denied}},
		{config.QuestionsReview, "map[expert:Willian Cueva mode:review state:Bloqueado]", false, []string{"`business` or `technical`", "When in doubt, it is `technical`", "without technical terms", denied}, []string{"small technical doubts"}},
		{config.QuestionsDirect, "map[expert:Willian Cueva mode:direct state:Bloqueado]", true, []string{"`business` or `technical`", "small technical doubts"}, nil},
		{config.QuestionsOwner, "map[mode:owner state:Bloqueado]", false, []string{"first line: `blocked`", denied}, []string{"`technical`", "small technical doubts"}},
	} {
		s := fullSettings()
		s.Kind, s.QuestionMode, s.MinorDoubts, s.AskOnlyStuck = "test", tt.mode, tt.minor, true
		got, _ := frontMatter(t, s)
		if text := fmt.Sprint(got["questions"]); text != tt.questions {
			t.Errorf("%q: questions = %s", tt.mode, text)
		}
		text, err := s.Render("/srv/app")
		for _, want := range tt.has {
			if err != nil || !strings.Contains(text, want) {
				t.Errorf("%q: workflow lacks %q (%v)", tt.mode, want, err)
			}
		}
		for _, other := range tt.lacks {
			if strings.Contains(text, other) {
				t.Errorf("%q: workflow has %q", tt.mode, other)
			}
		}
	}
}

// Unless a project says otherwise, its agents weigh whether to ask.
func TestRenderWhenToAsk(t *testing.T) {
	t.Parallel()

	const weighs, stuck = "only when all of these hold", "change no files"
	for _, mode := range []string{"", config.QuestionsReview, config.QuestionsDirect, config.QuestionsOwner} {
		s := fullSettings()
		s.QuestionMode, s.MinorDoubts = mode, true
		before, prompt := frontMatter(t, s)
		for _, want := range []string{weighs, "ask nothing", "keep the files you already changed", "`blocked`"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%q: prompt lacks %q", mode, want)
			}
		}
		for _, other := range []string{stuck, "small technical doubts"} {
			if strings.Contains(prompt, other) {
				t.Errorf("%q: prompt has %q", mode, other)
			}
		}

		old := s
		s.AskOnlyStuck = true
		after, prompt := frontMatter(t, s)
		if strings.Contains(prompt, weighs) || !strings.Contains(prompt, stuck) {
			t.Errorf("%q: agents that ask only when stuck weigh it", mode)
		}
		if !reflect.DeepEqual(before, after) || s.NeedsRestart(old) {
			t.Errorf("%q: the choice changed more than the prompt", mode)
		}
	}

	s := fullSettings()
	for i := range s.States {
		if s.States[i].Role == RoleQuestion {
			s.States[i].Role = RoleNone
		}
	}
	if _, prompt := frontMatter(t, s); strings.Contains(prompt, weighs) {
		t.Error("agents without a state for questions are told to ask")
	}
}

// The guide turns the delivery note on and tells the agent how to write it.
func TestRenderDeliveryGuide(t *testing.T) {
	t.Parallel()

	s := fullSettings()
	got, prompt := frontMatter(t, s)
	if _, ok := got["publish"].(map[string]any)["delivery_note"]; ok || strings.Contains(prompt, publish.NotePath()) {
		t.Error("a project without a guide asks for a note")
	}

	s.DeliveryGuide = "Sigue docs/entrega.md, en {{español}}."
	got, prompt = frontMatter(t, s)
	if got["publish"].(map[string]any)["delivery_note"] != true {
		t.Errorf("publish = %v", got["publish"])
	}
	var rendered strings.Builder
	parsed, err := template.New("").Parse(prompt)
	if err == nil {
		err = parsed.Execute(&rendered, map[string]any{"issue": map[string]any{"identifier": "KAN-1", "title": "t", "description": "d"}, "park": nil})
	}
	for _, want := range []string{publish.NotePath(), s.DeliveryGuide} {
		if err != nil || !strings.Contains(rendered.String(), want) {
			t.Errorf("prompt lacks %q (%v):\n%s", want, err, rendered.String())
		}
	}

	// Only the publish block needs a restart; the prompt is read again.
	old := s
	old.DeliveryGuide = "another"
	if s.NeedsRestart(old) {
		t.Error("a changed guide needs a restart")
	}
	if old.DeliveryGuide = ""; !s.NeedsRestart(old) {
		t.Error("a first guide needs no restart")
	}

	s.States[4].Role = RoleNone // nothing is published
	if _, prompt = frontMatter(t, s); strings.Contains(prompt, publish.NotePath()) {
		t.Error("a project that publishes nothing asks for a note")
	}
}

// The guide says how to write the questions other people read, and changes
// neither who gets which question nor what a running Sortie has to load again.
func TestRenderQuestionGuide(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ mode, applies string }{
		{config.QuestionsReview, "a `business` question"},
		{config.QuestionsDirect, "a `business` question"},
		{config.QuestionsOwner, "the question"},
		{"", "the question"},
	} {
		s := fullSettings()
		s.QuestionMode = tt.mode
		before, without := frontMatter(t, s)
		old := s
		s.QuestionGuide = "Sigue docs/preguntas.md, con {{usted}} y {{ if x }}{{ .issue.title }}{{ end }}."
		after, prompt := frontMatter(t, s)
		if !reflect.DeepEqual(before, after) || s.NeedsRestart(old) {
			t.Errorf("%q: the guide changed more than the prompt", tt.mode)
		}
		var rendered strings.Builder
		parsed, err := template.New("").Parse(prompt)
		if err == nil {
			err = parsed.Execute(&rendered, map[string]any{"issue": map[string]any{"identifier": "KAN-1", "title": "t", "description": "d"}, "park": nil})
		}
		for _, want := range []string{"guide for " + tt.applies, s.QuestionGuide} {
			if err != nil || !strings.Contains(rendered.String(), want) {
				t.Errorf("%q: prompt lacks %q (%v)", tt.mode, want, err)
			}
		}
		if strings.Contains(without, "guide for") {
			t.Errorf("%q: a project without a guide names one", tt.mode)
		}
	}
	s := fullSettings()
	s.QuestionGuide = "Be polite"
	for i := range s.States {
		if s.States[i].Role == RoleQuestion {
			s.States[i].Role = RoleNone
		}
	}
	if _, prompt := frontMatter(t, s); strings.Contains(prompt, "Be polite") {
		t.Error("a project whose agents ask nothing has a guide for it")
	}
}
