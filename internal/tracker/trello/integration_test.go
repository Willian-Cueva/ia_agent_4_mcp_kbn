package trello

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

// skipUnlessIntegration skips the current test when SORTIE_TRELLO_TEST is
// not "1", so disabled integration tests are reported as skipped rather
// than silently passing.
func skipUnlessIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("SORTIE_TRELLO_TEST") != "1" {
		t.Skip("skipping Trello integration test: set SORTIE_TRELLO_TEST=1 to enable")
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

func integrationConfig(t *testing.T) map[string]any {
	t.Helper()
	cfg := map[string]any{
		"api_key": requireEnv(t, "SORTIE_TRELLO_API_KEY"),
		"project": requireEnv(t, "SORTIE_TRELLO_PROJECT"),
	}
	if ep := os.Getenv("SORTIE_TRELLO_ENDPOINT"); ep != "" {
		cfg["endpoint"] = ep
	}
	cfg["active_states"] = integrationActiveStates(t)
	if qf := os.Getenv("SORTIE_TRELLO_QUERY_FILTER"); qf != "" {
		cfg["query_filter"] = qf
	}
	return cfg
}

func integrationActiveStates(t *testing.T) []string {
	t.Helper()
	if states := os.Getenv("SORTIE_TRELLO_ACTIVE_STATES"); states != "" {
		parts := strings.Split(states, ",")
		result := make([]string, 0, len(parts))
		for _, s := range parts {
			if v := strings.TrimSpace(s); v != "" {
				result = append(result, v)
			}
		}
		if len(result) > 0 {
			return result
		}
	}
	return []string{"To Do", "In Progress"}
}

func TestIntegration_FetchCandidates(t *testing.T) {
	skipUnlessIntegration(t)

	a := mustTrelloAdapter(t, integrationConfig(t))
	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	for _, iss := range issues {
		if iss.ID == "" || iss.Identifier == "" {
			t.Errorf("issue %+v lacks id or identifier", iss)
		}
		if iss.Labels == nil {
			t.Errorf("issue %s Labels is nil", iss.ID)
		}
		if iss.Comments != nil {
			t.Errorf("candidate %s Comments = %v, want nil", iss.ID, iss.Comments)
		}
	}
}

func TestIntegration_FetchIssueByID(t *testing.T) {
	skipUnlessIntegration(t)

	a := mustTrelloAdapter(t, integrationConfig(t))
	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) == 0 {
		t.Skip("no candidate issues on the configured board to fetch in full")
	}
	full, err := a.FetchIssueByID(context.Background(), issues[0].ID)
	if err != nil {
		t.Fatalf("FetchIssueByID(%s): %v", issues[0].ID, err)
	}
	if full.Comments == nil {
		t.Errorf("FetchIssueByID Comments is nil, want a (possibly empty) comment list")
	}
	_ = domain.CommentAuthorUnknown
}
