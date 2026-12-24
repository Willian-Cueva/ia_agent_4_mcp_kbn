package trello

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/registry"
)

func TestAccountWithoutIDReturnsNoIssue(t *testing.T) {
	t.Parallel()
	f, _ := newFakeServer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1/members/me" {
			io.WriteString(w, `{}`) //nolint:errcheck // test helper
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cfg := validTrelloConfig(srv.URL + "/1")
	cfg["query_filter"] = "assignee=me"
	issues, err := mustTrelloAdapter(t, cfg).FetchCandidateIssues(t.Context())
	assertKind(t, err, domain.ErrTrackerPayload)
	if len(issues) != 0 {
		t.Errorf("issues = %v, want none", issueIDs(issues))
	}
}

func TestAccountLookupRecoversFromFailure(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	f.setFailMe(true)
	cfg := validTrelloConfig(endpoint)
	cfg["query_filter"] = "assignee=me"
	a := mustTrelloAdapter(t, cfg)
	if _, err := a.FetchCandidateIssues(t.Context()); err == nil {
		t.Fatal("want the first read to fail")
	}
	f.setFailMe(false)
	if issues, err := a.FetchCandidateIssues(t.Context()); err != nil || len(issues) != 2 {
		t.Errorf("issues = %v, %v, want the second read to recover", issueIDs(issues), err)
	}
}

func TestArchivedCardIsNotActive(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	inArchivedList, archived := hexID(0x14), hexID(0x13)
	f.cardLocked(hexID(0x15)).Closed = true // in Done
	states, err := a.FetchIssueStatesByIDs(t.Context(), []string{archived, inArchivedList, hexID(0x15)})
	if err != nil || len(states) != 3 || states[archived] != "" || states[inArchivedList] != "" || states[hexID(0x15)] != "Done" {
		t.Errorf("states = %v, %v, want archived work to stop and archived Done to stay done", states, err)
	}
	if issue, err := a.FetchIssueByID(t.Context(), archived); err != nil || issue.State != "" {
		t.Errorf("state = %q, %v, want none for an archived card", issue.State, err)
	}
}

func TestIssueCreationTimeComesFromTheID(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	issue, err := mustTrelloAdapter(t, validTrelloConfig(endpoint)).FetchIssueByID(t.Context(), hexID(0x11))
	if err != nil || issue.CreatedAt != "2024-01-12T21:44:35Z" {
		t.Errorf("CreatedAt = %q, %v, want the time in the card id", issue.CreatedAt, err)
	}
}

func TestAddLabelFindsLabelsPastTheDefaultPage(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	for i := range 60 {
		f.addCatalogLabel(fakeLabel{ID: hexID(0x100 + i), Name: fmt.Sprintf("L%d", i), IDBoard: testBoardID})
	}
	before := len(f.catalogLabels())
	if err := mustTrelloAdapter(t, validTrelloConfig(endpoint)).AddLabel(t.Context(), hexID(0x11), "L59"); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	if got := len(f.catalogLabels()); got != before {
		t.Errorf("board has %d labels, want %d: the label existed", got, before)
	}
}

func TestCandidatesPastOnePage(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	f.cards = nil
	for i := range 1001 {
		n := (i * 5) % 1001 // board order is not creation order
		f.addCard(&fakeCard{ID: hexID(0x1000 + n), ShortLink: fmt.Sprint(n), IDBoard: testBoardID, IDList: hexID(0x02)})
	}
	issues, err := mustTrelloAdapter(t, validTrelloConfig(endpoint)).FetchCandidateIssues(t.Context())
	seen := map[string]bool{}
	for _, issue := range issues {
		seen[issue.ID] = true
	}
	if err != nil || len(issues) != 1001 || len(seen) != 1001 {
		t.Errorf("%d issues, %d distinct, %v, want 1001", len(issues), len(seen), err)
	}
}

func TestValidateConfigRejectsBadProject(t *testing.T) {
	t.Parallel()
	diags := validateConfig(registry.TrackerConfigFields{Project: "not a board", APIKey: testAPIKey})
	if len(diags) == 0 || diags[0].Check != "tracker.project.trello_format" {
		t.Errorf("diags = %+v, want the project reported", diags)
	}
}
