package clickup

import (
	"os"
	"testing"
)

// skipUnlessIntegration skips when SORTIE_CLICKUP_TEST is not "1", so
// the live test never runs without explicit operator intent.
func skipUnlessIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("SORTIE_CLICKUP_TEST") != "1" {
		t.Skip("skipping ClickUp integration test: set SORTIE_CLICKUP_TEST=1 to enable")
	}
}

func requireEnv(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Fatalf("required environment variable %s is not set", key)
	}
	return v
}

func TestClickUpIntegration_ReadsBoardAndCandidates(t *testing.T) {
	t.Parallel()
	skipUnlessIntegration(t)

	cfg := map[string]any{
		"endpoint": "https://api.clickup.com/api",
		"api_key":  requireEnv(t, "SORTIE_CLICKUP_API_KEY"),
		"project":  requireEnv(t, "SORTIE_CLICKUP_LIST_ID"),
		"active_states": []any{
			"to do",
		},
		"terminal_states": []any{"complete"},
	}
	if ws := os.Getenv("SORTIE_CLICKUP_WORKSPACE_ID"); ws != "" {
		cfg["workspace_id"] = ws
	}
	a := mustAdapter(t, cfg)

	states, err := a.FetchBoardStates(t.Context())
	if err != nil {
		t.Fatalf("FetchBoardStates: %v", err)
	}
	if len(states) == 0 {
		t.Fatal("FetchBoardStates returned no states for a live List")
	}
	if _, err := a.FetchCandidateIssues(t.Context()); err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
}
