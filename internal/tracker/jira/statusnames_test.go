package jira

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

// translatedSite answers like a site whose account reads Spanish: "Tareas por
// hacer" is searchable only as "To Do", while another status is displayed as
// "To Do". Both searches return one issue in each.
func translatedSite(t *testing.T, statusCode int) (adapter *JiraAdapter, lastJQL func() string, statusReads *atomic.Int32) {
	t.Helper()
	var jql atomic.Value
	statusReads = new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/status") {
			statusReads.Add(1)
			w.WriteHeader(statusCode)
			w.Write([]byte(`[{"id":"1","name":"Tareas por hacer","untranslatedName":"To Do"},
				{"id":"2","name":"Tareas por hacer","untranslatedName":"To Do"},
				{"id":"3","name":"En reparación","untranslatedName":"En reparación"},
				{"id":"4","name":"To Do"}]`)) //nolint:errcheck // test helper
			return
		}
		jql.Store(r.URL.Query().Get("jql"))
		w.Write([]byte(`{"issues":[
			{"id":"10","key":"PROJ-1","fields":{"summary":"a","status":{"name":"Tareas por hacer"}}},
			{"id":"11","key":"PROJ-2","fields":{"summary":"b","status":{"name":"To Do"}}}]}`)) //nolint:errcheck // test helper
	}))
	t.Cleanup(srv.Close)

	config := validConfig(srv.URL)
	config["active_states"] = []any{"Tareas por hacer", "En reparación"}
	return mustAdapter(t, config), func() string { s, _ := jql.Load().(string); return s }, statusReads
}

func TestTranslatedStatesAreSearchedByUntranslatedName(t *testing.T) {
	t.Parallel()

	a, lastJQL, statusReads := translatedSite(t, http.StatusOK)
	searches := map[string]func() ([]domain.Issue, error){
		"candidates": func() ([]domain.Issue, error) { return a.FetchCandidateIssues(t.Context()) },
		"by states": func() ([]domain.Issue, error) {
			return a.FetchIssuesByStates(t.Context(), []string{"Tareas por hacer", "En reparación"})
		},
	}
	for name, search := range searches {
		issues, err := search()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := `status IN ("Tareas por hacer", "En reparación", "To Do")`; !strings.Contains(lastJQL(), want) {
			t.Errorf("%s: jql = %q, want it to contain %q", name, lastJQL(), want)
		}
		if len(issues) != 1 || issues[0].Identifier != "PROJ-1" {
			t.Errorf("%s: issues = %v, want only PROJ-1", name, issues)
		}
	}
	if got := statusReads.Load(); got != 1 {
		t.Errorf("status reads = %d, want 1", got)
	}
}

func TestStatusNamesUnavailableKeepsConfiguredStates(t *testing.T) {
	t.Parallel()

	a, lastJQL, _ := translatedSite(t, http.StatusForbidden)
	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if want := `status IN ("Tareas por hacer", "En reparación") `; !strings.Contains(lastJQL(), want) {
		t.Errorf("jql = %q, want it to contain %q", lastJQL(), want)
	}
	if len(issues) != 2 {
		t.Errorf("issues = %v, want both as the site answered", issues)
	}
}

// withoutStatusReads answers the status read with an empty list, so next sees
// only the searches a test counts.
func withoutStatusReads(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/status") {
			w.Write([]byte(`[]`)) //nolint:errcheck // test helper
			return
		}
		next(w, r)
	}
}
