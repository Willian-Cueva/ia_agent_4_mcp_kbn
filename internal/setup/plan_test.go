package setup

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sortie-ai/sortie/internal/domain"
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

func fullPlan() Plan {
	return Plan{
		Kind: "jira", Endpoint: "https://x.example.com", Project: "KAN", QueryFilter: "assignee = currentUser()",
		States: []StateRole{
			{Name: "Por hacer", Role: RoleStart}, {Name: "En curso", Role: RoleWorking}, {Name: `Rev "x" | B`, Role: RoleReview},
			{Name: "Bloqueado", Role: RoleQuestion}, {Name: "Revisión | BACKEND", Role: RolePublished},
			{Name: "Finalizada", Role: RoleDone}, {Name: "Esperando ajustes"},
		},
		Expert: "Willian Cueva", Repository: "/srv/it's mine/app", Branch: "staging", Checks: "npm ci && npm test",
		Comment: "Publicado: {{ .merge }}", Model: "p/m",
	}
}

func frontMatter(t *testing.T, plan Plan) (map[string]any, string) {
	t.Helper()
	text, err := Render(plan)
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

	got, prompt := frontMatter(t, fullPlan())
	tracker := got["tracker"].(map[string]any)
	for key, want := range map[string]string{
		"active_states": "[Por hacer En curso]", "in_progress_state": "En curso", "handoff_state": `Rev "x" | B`,
		"terminal_states": "[Finalizada]", "unblock_states": "[Revisión | BACKEND]", "api_key": "$SORTIE_TRACKER_API_KEY",
		"query_filter": "assignee = currentUser()", "project": "KAN",
	} {
		if text := strings.TrimSpace(toText(tracker[key])); text != want {
			t.Errorf("tracker.%s = %q, want %q", key, text, want)
		}
	}
	if text := toText(got["questions"]); text != "map[expert:Willian Cueva state:Bloqueado]" {
		t.Errorf("questions = %s", text)
	}
	if text := toText(got["publish"]); text != "map[branch:staging commands:[npm ci && npm test] comment:Publicado: {{ .merge }} target_state:Revisión | BACKEND]" {
		t.Errorf("publish = %s", text)
	}
	hook := got["hooks"].(map[string]any)["after_create"].(string)
	if !strings.Contains(hook, `'/srv/it'\''s mine/app'`) {
		t.Errorf("after_create does not quote the repository for the shell:\n%s", hook)
	}
	if out, err := exec.Command("sh", "-n", "-c", hook).CombinedOutput(); err != nil { //nolint:gosec // syntax check of the generated script
		t.Errorf("after_create: %v %s", err, out)
	}
	if !strings.Contains(prompt, "{{ .issue.identifier }}") || !strings.Contains(prompt, "write `blocked`") {
		t.Errorf("prompt = %s", prompt)
	}
	if text, _ := Render(fullPlan()); strings.Contains(text, "Esperando") {
		t.Error("a state left alone is in the workflow")
	}
}

func TestRenderLeavesOutUnusedBlocks(t *testing.T) {
	t.Parallel()

	plan := fullPlan()
	plan.QueryFilter, plan.Model = "", ""
	plan.States[1].Role = RoleNone
	plan.States[3].Role = RoleNone
	plan.States[4].Role = RoleNone
	got, prompt := frontMatter(t, plan)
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
}

func TestRolesProblem(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		states []StateRole
		want   string
	}{
		{"complete", fullPlan().States, ""},
		{"missing", []StateRole{{Name: "A", Role: RoleWorking}, {Name: "B", Role: RoleDone}}, `"Start work" needs a state; "Hand off for review" needs a state`},
		{"repeated", append(fullPlan().States, StateRole{Name: "Z", Role: RoleReview}), `"Hand off for review" takes one state`},
		{"read as a variable", []StateRole{{Name: "$A", Role: RoleStart}, {Name: " $B", Role: RoleReview}, {Name: "C", Role: RoleDone}}, `" $B" cannot be used for "Hand off for review", because Sortie would read it as an environment variable`},
		{"several to start and to end", append(fullPlan().States, StateRole{Name: "Y", Role: RoleStart}, StateRole{Name: "Z", Role: RoleDone}), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := rolesProblem(tt.states); got != tt.want {
				t.Errorf("rolesProblem = %q, want %q", got, tt.want)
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
