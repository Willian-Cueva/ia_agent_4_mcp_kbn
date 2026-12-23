package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/typeutil"
)

// QuestionsConfig says who answers the questions agents stop on, and where an
// issue waits for the answer. The zero value means the feature is off.
type QuestionsConfig struct {
	Expert string // display name or email address of the person to mention
	State  string // tracker state an issue waits in
}

func buildQuestionsConfig(raw map[string]any, tracker TrackerConfig) (QuestionsConfig, error) {
	value, ok := raw["questions"]
	if !ok || value == nil {
		return QuestionsConfig{}, nil
	}
	m, ok := value.(map[string]any)
	if !ok {
		return QuestionsConfig{}, &ConfigError{Field: "questions", Message: "must be a mapping"}
	}
	var cfg QuestionsConfig
	for _, field := range []struct {
		key    string
		target *string
	}{{"expert", &cfg.Expert}, {"state", &cfg.State}} {
		text, fault := typeutil.StringField(m, field.key)
		if *field.target = strings.TrimSpace(text); fault != nil || *field.target == "" {
			return QuestionsConfig{}, &ConfigError{Field: "questions." + field.key, Message: "must be a non-empty text"}
		}
	}

	// In any of these states something else would act on the waiting issue.
	taken := slices.Concat(tracker.ActiveStates, tracker.TerminalStates, []string{tracker.HandoffState, tracker.NoChangeState})
	if slices.ContainsFunc(taken, func(state string) bool { return strings.EqualFold(state, cfg.State) }) {
		return QuestionsConfig{}, &ConfigError{
			Field:   "questions.state",
			Message: fmt.Sprintf("%q is already an active, terminal, handoff, or no-change state of the tracker block", cfg.State),
		}
	}
	return cfg, nil
}
