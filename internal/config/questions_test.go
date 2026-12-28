package config

import (
	"errors"
	"testing"
)

func TestQuestionsConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		questions any
		want      QuestionsConfig
		wantField string
	}{
		{"absent", nil, QuestionsConfig{}, ""},
		{"valid", map[string]any{"expert": " Willian Cueva ", "state": "Bloqueado"}, QuestionsConfig{Expert: "Willian Cueva", State: "Bloqueado"}, ""},
		{"review", map[string]any{"mode": "review", "expert": "Willian", "state": "Bloqueado"}, QuestionsConfig{Mode: QuestionsReview, Expert: "Willian", State: "Bloqueado"}, ""},
		{"direct", map[string]any{"mode": "direct", "expert": "Willian", "state": "Bloqueado"}, QuestionsConfig{Mode: QuestionsDirect, Expert: "Willian", State: "Bloqueado"}, ""},
		{"owner without a name", map[string]any{"mode": "owner", "state": "Bloqueado"}, QuestionsConfig{Mode: QuestionsOwner, State: "Bloqueado"}, ""},
		{"unknown mode", map[string]any{"mode": "maybe", "expert": "Willian", "state": "Bloqueado"}, QuestionsConfig{}, "questions.mode"},
		{"review without an expert", map[string]any{"mode": "review", "state": "Bloqueado"}, QuestionsConfig{}, "questions.expert"},
		{"not a mapping", "Willian", QuestionsConfig{}, "questions"},
		{"no expert", map[string]any{"state": "Bloqueado"}, QuestionsConfig{}, "questions.expert"},
		{"no state", map[string]any{"expert": "Willian"}, QuestionsConfig{}, "questions.state"},
		{"active state", map[string]any{"expert": "Willian", "state": "to do"}, QuestionsConfig{}, "questions.state"},
		{"handoff state", map[string]any{"expert": "Willian", "state": "Review"}, QuestionsConfig{}, "questions.state"},
		{"terminal state", map[string]any{"expert": "Willian", "state": "Done"}, QuestionsConfig{}, "questions.state"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			raw := map[string]any{"tracker": map[string]any{
				"active_states": []any{"To Do"}, "terminal_states": []any{"Done"}, "handoff_state": "Review",
			}}
			if tt.questions != nil {
				raw["questions"] = tt.questions
			}
			cfg, err := NewServiceConfig(raw)
			var configErr *ConfigError
			errors.As(err, &configErr)
			if (configErr == nil) != (tt.wantField == "") || (configErr != nil && configErr.Field != tt.wantField) || cfg.Questions != tt.want {
				t.Errorf("NewServiceConfig = %+v, %v, want %+v and an error on %q", cfg.Questions, err, tt.want, tt.wantField)
			}
		})
	}
}
