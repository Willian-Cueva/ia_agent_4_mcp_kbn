package config

import (
	"errors"
	"slices"
	"testing"
)

func TestTrackerUnblockStates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		states    any
		want      []string
		wantField string
	}{
		{"absent", nil, nil, ""},
		{"valid", []any{"Staging", "Released"}, []string{"Staging", "Released"}, ""},
		{"handoff state", []any{"Review"}, []string{"Review"}, ""},
		{"not a list", "Staging", nil, "tracker.unblock_states"},
		{"blank entry", []any{"Staging", " "}, nil, "tracker.unblock_states"},
		{"active state", []any{"to do"}, nil, "tracker.unblock_states"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := map[string]any{
				"active_states": []any{"To Do"}, "terminal_states": []any{"Done"}, "handoff_state": "Review",
			}
			if tt.states != nil {
				tracker["unblock_states"] = tt.states
			}
			cfg, err := NewServiceConfig(map[string]any{"tracker": tracker})
			var configErr *ConfigError
			errors.As(err, &configErr)
			if (configErr == nil) != (tt.wantField == "") || (configErr != nil && configErr.Field != tt.wantField) || !slices.Equal(cfg.Tracker.UnblockStates, tt.want) {
				t.Errorf("NewServiceConfig = %q, %v, want %q and an error on %q", cfg.Tracker.UnblockStates, err, tt.want, tt.wantField)
			}
		})
	}
}
