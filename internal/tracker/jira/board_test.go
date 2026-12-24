package jira

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

func TestFetchBoardStates(t *testing.T) {
	t.Parallel()

	// Two issue types share a state, and one state has a category Jira may add later.
	const answer = `[
		{"name":"Task","statuses":[
			{"name":"Finalizada","statusCategory":{"key":"done"}},
			{"name":"Por hacer","statusCategory":{"key":"new"}},
			{"name":"En curso","statusCategory":{"key":"indeterminate"}}]},
		{"name":"Bug","statuses":[
			{"name":"Por hacer","statusCategory":{"key":"new"}},
			{"name":"Raro","statusCategory":{"key":"undefined"}}]}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/rest/api/3/project/PROJ/statuses" {
			t.Errorf("request = %s %s", r.Method, r.URL)
		}
		io.WriteString(w, answer) //nolint:errcheck // test helper
	}))
	defer srv.Close()

	got, err := mustAdapter(t, validConfig(srv.URL)).FetchBoardStates(t.Context())
	want := []domain.BoardState{
		{Name: "Finalizada", Category: domain.BoardDone},
		{Name: "Por hacer", Category: domain.BoardWaiting},
		{Name: "En curso", Category: domain.BoardStarted},
		{Name: "Raro"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("FetchBoardStates = %+v, %v, want %+v", got, err, want)
	}
}
