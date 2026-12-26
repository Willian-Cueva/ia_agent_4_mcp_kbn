package clickup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sortie-ai/sortie/internal/adaptertest"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/registry"
)

// validConfig is the base configuration every test starts from. The
// endpoint is the caller's httptest server URL and the workspace id
// lets custom-id lookups run without resolving a team.
func validConfig(endpoint string) map[string]any {
	return map[string]any{
		"endpoint":     endpoint,
		"api_key":      "pk_test_secret",
		"project":      "12345",
		"workspace_id": "999",
		"active_states": []any{
			"to do", "in progress",
		},
		"terminal_states": []any{"complete"},
	}
}

// mustAdapter constructs the adapter or fails the test.
func mustAdapter(t *testing.T, config map[string]any) *ClickUpAdapter {
	t.Helper()
	a, err := NewClickUpAdapter(config)
	if err != nil {
		t.Fatalf("NewClickUpAdapter: %v", err)
	}
	return a.(*ClickUpAdapter)
}

func assertTrackerErrorKind(t *testing.T, err error, want domain.TrackerErrorKind) {
	t.Helper()
	adaptertest.AssertTrackerErrorKind(t, err, want)
}

// taskJSON renders one task object in the documented ClickUp shape.
// Dates are milliseconds as strings. The dependency entry models the
// task identified by task_id waiting on depends_on.
func taskJSON(id, customID, name, status, statusType string, deps []string) string {
	depEntries := make([]string, len(deps))
	for i, dep := range deps {
		depEntries[i] = fmt.Sprintf(`{"task_id":%q,"depends_on":%q,"type":1,"date_created":"1","userid":"183","workspace_id":"999","chain_id":null}`, id, dep)
	}
	custom := "null"
	if customID != "" {
		custom = fmt.Sprintf("%q", customID)
	}
	return fmt.Sprintf(`{
		"id": %q,
		"custom_id": %s,
		"name": %q,
		"text_content": "body of %s",
		"description": "body of %s",
		"status": {"id": "ps1", "status": %q, "color": "#d3d3d3", "orderindex": 0, "type": %q},
		"date_created": "1567780450202",
		"date_updated": "1567780450203",
		"date_done": null,
		"archived": false,
		"creator": {"id": 183, "username": "Alex Johnson", "email": "alex@example.com", "color": "#827718", "profilePicture": null},
		"assignees": [{"id": 2772463, "username": "Alex Johnson", "email": "alex@example.com", "color": "#FC575E", "initials": "AJ", "profilePicture": null}],
		"tags": [{"name": "Backend", "tag_fg": "#000", "tag_bg": "#fff", "creator": 183}],
		"parent": null,
		"priority": {"color": "#f8ae00", "id": "3", "orderindex": "3", "priority": "normal"},
		"due_date": null,
		"start_date": null,
		"dependencies": [%s],
		"team_id": "999",
		"url": "https://app.clickup.com/t/%s"
	}`, id, custom, name, name, name, status, statusType, strings.Join(depEntries, ","), id)
}

func TestConstructorValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		mut  func(map[string]any)
		kind domain.TrackerErrorKind
		msg  string
	}{
		{"missing api_key", func(c map[string]any) { delete(c, "api_key") }, domain.ErrMissingTrackerAPIKey, "api_key"},
		{"blank api_key", func(c map[string]any) { c["api_key"] = "  " }, domain.ErrMissingTrackerAPIKey, "api_key"},
		{"missing project", func(c map[string]any) { delete(c, "project") }, domain.ErrMissingTrackerProject, "project"},
		{"non-numeric project", func(c map[string]any) { c["project"] = "abc" }, domain.ErrTrackerPayload, "project"},
		{"blank project", func(c map[string]any) { c["project"] = " " }, domain.ErrMissingTrackerProject, "project"},
		{"invalid endpoint", func(c map[string]any) { c["endpoint"] = "://nope" }, domain.ErrTrackerPayload, "endpoint"},
		{"endpoint with query", func(c map[string]any) { c["endpoint"] = "https://api.clickup.com/api?x=1" }, domain.ErrTrackerPayload, "endpoint"},
		{"unknown filter key", func(c map[string]any) { c["query_filter"] = "foo=bar" }, domain.ErrTrackerPayload, "query_filter"},
		{"non-numeric assignee", func(c map[string]any) { c["query_filter"] = "assignee=alex" }, domain.ErrTrackerPayload, "query_filter"},
		{"blank label", func(c map[string]any) { c["query_filter"] = "label=" }, domain.ErrTrackerPayload, "query_filter"},
		{"empty assignee value", func(c map[string]any) { c["query_filter"] = "assignee=" }, domain.ErrTrackerPayload, "query_filter"},
		{"two assignee values", func(c map[string]any) { c["query_filter"] = "assignee=1&assignee=2" }, domain.ErrTrackerPayload, "query_filter"},
		{"fragment in filter", func(c map[string]any) { c["query_filter"] = "label=x#y" }, domain.ErrTrackerPayload, "query_filter"},
		{"state in filter", func(c map[string]any) { c["query_filter"] = "status=to+do" }, domain.ErrTrackerPayload, "query_filter"},
		{"numeric workspace_id", func(c map[string]any) { c["workspace_id"] = 999 }, domain.ErrTrackerPayload, "workspace_id"},
		{"wrong-type api_key", func(c map[string]any) { c["api_key"] = true }, domain.ErrTrackerPayload, "api_key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validConfig("https://api.clickup.com/api")
			tt.mut(cfg)
			_, err := NewClickUpAdapter(cfg)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			assertTrackerErrorKind(t, err, tt.kind)
			if !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("error %q does not name %q", err.Error(), tt.msg)
			}
		})
	}
}

func TestConstructorNeverPrintsCredential(t *testing.T) {
	t.Parallel()
	cfg := validConfig("https://api.clickup.com/api")
	cfg["query_filter"] = "foo=bar"
	_, err := NewClickUpAdapter(cfg)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "pk_test_secret") {
		t.Errorf("error leaks the credential: %v", err)
	}
}

func TestRegisterMeta(t *testing.T) {
	t.Parallel()
	meta, ok := registry.Trackers.Meta("clickup")
	if !ok {
		t.Fatal("clickup is not registered")
	}
	if !meta.RequiresProject || !meta.RequiresAPIKey {
		t.Errorf("meta = %+v, want RequiresProject and RequiresAPIKey", meta)
	}
	if meta.BlockerSource != "candidates" {
		t.Errorf("BlockerSource = %q, want candidates", meta.BlockerSource)
	}
	if meta.ValidateTrackerConfig == nil {
		t.Fatal("ValidateTrackerConfig is nil")
	}
}

func TestValidateConfigDiags(t *testing.T) {
	t.Parallel()
	cfg := validConfig("https://api.clickup.com/api")
	fields := fieldsFromConfig(cfg)
	meta, _ := registry.Trackers.Meta("clickup")
	diags := meta.ValidateTrackerConfig(fields)
	for _, d := range diags {
		if d.Severity == "error" {
			t.Errorf("unexpected error diag: %+v", d)
		}
	}

	cfg["project"] = "abc"
	cfg["query_filter"] = "status=to+do"
	diags = meta.ValidateTrackerConfig(fieldsFromConfig(cfg))
	checks := map[string]bool{}
	for _, d := range diags {
		checks[d.Check] = true
		if strings.Contains(d.Message, "pk_test_secret") {
			t.Errorf("diag leaks credential: %+v", d)
		}
	}
	if !checks["tracker.project.clickup_format"] {
		t.Errorf("missing project format diag: %+v", diags)
	}
	if !checks["tracker.query_filter.clickup"] {
		t.Errorf("missing query_filter diag: %+v", diags)
	}
}

func TestParseQueryFilter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		raw      string
		wantErr  bool
		assignee string
		wantMe   bool
		labels   []string
	}{
		{"empty", "", false, "", false, nil},
		{"me", "assignee=me", false, "", true, nil},
		{"numeric assignee", "assignee=123", false, "123", false, nil},
		{"labels repeated", "label=Backend&label=urgent", false, "", false, []string{"Backend", "urgent"}},
		{"label with space", "label=my+tag", false, "", false, []string{"my tag"}},
		{"unknown key", "status=x", true, "", false, nil},
		{"blank label", "label=", true, "", false, nil},
		{"blank excluded label", "exclude_label=+", true, "", false, nil},
		{"junk pair", "label", true, "", false, nil},
		{"two assignees", "assignee=1&assignee=2", true, "", false, nil},
		{"me and numeric", "assignee=me&assignee=2", true, "", false, nil},
		{"bad utf8 escape", "label=%zz", true, "", false, nil},
		{"empty segment", "label=x&&label=y", true, "", false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseClickUpFilter(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q", tt.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.assigneeID != tt.assignee || got.assigneeMe != tt.wantMe {
				t.Errorf("assignee = %q/%v, want %q/%v", got.assigneeID, got.assigneeMe, tt.assignee, tt.wantMe)
			}
			if len(got.labels) != len(tt.labels) {
				t.Errorf("labels = %v, want %v", got.labels, tt.labels)
				return
			}
			for i := range tt.labels {
				if got.labels[i] != tt.labels[i] {
					t.Errorf("labels[%d] = %q, want %q", i, got.labels[i], tt.labels[i])
				}
			}
		})
	}
}

func TestFetchCandidates_NormalizationAndBlockers(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/list/12345/task":
			if r.Header.Get("Authorization") != "pk_test_secret" {
				t.Errorf("Authorization = %q, want the configured token unchanged", r.Header.Get("Authorization"))
			}
			q := r.URL.Query()
			if q.Get("include_closed") != "true" || q.Get("include_timl") != "true" || q.Get("subtasks") != "true" {
				t.Errorf("query = %s, want closed, timl and subtasks included", q.Encode())
			}
			if q.Get("page") == "1" {
				io.WriteString(w, `{"tasks":[],"last_page":true}`) //nolint:errcheck // test helper
				return
			}
			a := taskJSON("9hx", "PROJ-7", "Fix login", "in progress", "custom", []string{"9block"})
			b := taskJSON("9block", "PROJ-9", "Blocker task", "to do", "open", nil)
			c := taskJSON("9done", "", "Finished", "complete", "closed", nil)
			d := taskJSON("9arch", "", "Archived", "to do", "open", nil)
			d = strings.Replace(d, `"archived": false`, `"archived": true`, 1)
			io.WriteString(w, fmt.Sprintf(`{"tasks":[%s,%s,%s,%s],"last_page":false}`, a, b, c, d)) //nolint:errcheck // test helper
		case r.URL.Path == "/v2/task/9block":
			io.WriteString(w, taskJSON("9block", "PROJ-9", "Blocker task", "to do", "open", nil)) //nolint:errcheck // test helper
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := mustAdapter(t, validConfig(srv.URL))
	issues, err := a.FetchCandidateIssues(t.Context())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) != 2 {
		t.Fatalf("got %d issues, want 2 (archived and closed excluded): %+v", len(issues), issues)
	}
	byID := map[string]domain.Issue{}
	for _, iss := range issues {
		byID[iss.ID] = iss
		adaptertest.AssertIssueNormalized(t, iss)
	}
	first := byID["9hx"]
	if first.Identifier != "PROJ-7" {
		t.Errorf("Identifier = %q, want custom id PROJ-7", first.Identifier)
	}
	if first.State != "in progress" {
		t.Errorf("State = %q, want in progress", first.State)
	}
	if len(first.BlockedBy) != 1 {
		t.Fatalf("BlockedBy = %+v, want one blocker", first.BlockedBy)
	}
	blocker := first.BlockedBy[0]
	if blocker.ID != "9block" || blocker.State != "to do" {
		t.Errorf("blocker = %+v, want 9block in to do", blocker)
	}
	if blocker.Identifier != "PROJ-9" {
		t.Errorf("blocker.Identifier = %q, want PROJ-9", blocker.Identifier)
	}
	adaptertest.AssertBlockerRefsNormalized(t, first.BlockedBy)
	adaptertest.AssertCandidateBlockerSource(t, "candidates", first, 1)
	if got := byID["9block"]; got.Identifier != "PROJ-9" {
		t.Errorf("blocker candidate Identifier = %q, want its custom id PROJ-9", got.Identifier)
	}
	if byID["9hx"].Comments != nil {
		t.Error("candidate Comments = non-nil, want nil (not fetched)")
	}
}

func TestFetchCandidates_EmptyActiveSendsNoRequest(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer srv.Close()
	cfg := validConfig(srv.URL)
	cfg["active_states"] = []any{}
	a := mustAdapter(t, cfg)
	issues, err := a.FetchCandidateIssues(t.Context())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	adaptertest.AssertEmptyNonNil(t, issues, "FetchCandidateIssues")
	adaptertest.AssertNoRequestOnEmptyInput(t, int(calls.Load()), "FetchCandidateIssues")
}

func TestFetchCandidates_CaseInsensitiveStateAndLabelsFilter(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := taskJSON("1", "", "A", "TO DO", "open", nil)
		b := taskJSON("2", "", "B", "To Do", "open", nil)
		io.WriteString(w, fmt.Sprintf(`{"tasks":[%s,%s],"last_page":true}`, a, b)) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	cfg := validConfig(srv.URL)
	cfg["query_filter"] = "label=backend&label=URGENT"
	a := mustAdapter(t, cfg)
	issues, err := a.FetchCandidateIssues(t.Context())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) != 0 {
		t.Errorf("got %d issues, want 0 when no task carries every filter label", len(issues))
	}

	cfg["query_filter"] = "label=BACKEND"
	a = mustAdapter(t, cfg)
	issues, err = a.FetchCandidateIssues(t.Context())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) != 2 {
		t.Errorf("got %d issues, want both (state and label match ignoring case)", len(issues))
	}

	for label, want := range map[string]int{"BACKEND": 0, "manual": 2} {
		cfg["query_filter"] = "exclude_label=" + label
		issues, err = mustAdapter(t, cfg).FetchCandidateIssues(t.Context())
		if err != nil || len(issues) != want {
			t.Errorf("without %s: %d issues, %v, want %d", label, len(issues), err, want)
		}
	}
}

func TestFetchCandidates_AssigneeMeUnresolvableFails(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/user" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"err":"bad token"}`) //nolint:errcheck // test helper
			return
		}
		t.Errorf("unexpected request %s", r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	cfg := validConfig(srv.URL)
	cfg["query_filter"] = "assignee=me"
	a := mustAdapter(t, cfg)
	issues, err := a.FetchCandidateIssues(t.Context())
	if err == nil {
		t.Fatal("expected error when the account cannot be resolved")
	}
	if len(issues) != 0 {
		t.Errorf("got %d issues, want none on failure", len(issues))
	}
	assertTrackerErrorKind(t, err, domain.ErrTrackerAuth)
}

func TestFetchCandidates_AssigneeMeSendsAssignees(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/user":
			io.WriteString(w, `{"user":{"id":2772463,"username":"Alex Johnson","email":"alex@example.com"}}`) //nolint:errcheck // test helper
		case "/v2/list/12345/task":
			if got := r.URL.Query()["assignees[]"]; len(got) != 1 || got[0] != "2772463" {
				t.Errorf("assignees = %v, want the resolved account id", got)
			}
			io.WriteString(w, `{"tasks":[],"last_page":true}`) //nolint:errcheck // test helper
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	cfg := validConfig(srv.URL)
	cfg["query_filter"] = "assignee=me"
	a := mustAdapter(t, cfg)
	if _, err := a.FetchCandidateIssues(t.Context()); err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if got := a.IssueFilter(domain.IssueFilter{OwnOnly: true, ExcludeLabel: "a&b", Extra: "label=x"}); got != "assignee=me&exclude_label=a%26b&label=x" {
		t.Errorf("IssueFilter = %q", got)
	}
}

func TestFetchCandidates_UnreadableBlockerNeverFinished(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/list/12345/task":
			a := taskJSON("waiter", "", "Waiter", "to do", "open", []string{"ghost"})
			io.WriteString(w, fmt.Sprintf(`{"tasks":[%s],"last_page":true}`, a)) //nolint:errcheck // test helper
		case r.URL.Path == "/v2/task/ghost":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	issues, err := a.FetchCandidateIssues(t.Context())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) != 1 || len(issues[0].BlockedBy) != 1 {
		t.Fatalf("issues = %+v, want one issue with one blocker", issues)
	}
	blocker := issues[0].BlockedBy[0]
	if blocker.ID != "ghost" || blocker.State != "" {
		t.Errorf("blocker = %+v, want ghost with an empty (non-finished) state", blocker)
	}
}

func TestFetchIssueByID_IncludesCommentsOldestFirst(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/task/9hx":
			io.WriteString(w, taskJSON("9hx", "PROJ-7", "Fix", "in progress", "custom", []string{"9block"})) //nolint:errcheck // test helper
		case "/v2/task/9hx/comment":
			switch r.URL.Query().Get("start_id") {
			case "":
				io.WriteString(w, `{"comments":[{"id":"30","comment_text":"newest","user":{"id":183,"username":"Alex Johnson"},"date":"1568036964079"}]}`) //nolint:errcheck // test helper
			case "30":
				if r.URL.Query().Get("start") != "1568036964079" {
					t.Errorf("second page query = %s, want start from the last comment", r.URL.Query().Encode())
				}
				io.WriteString(w, `{"comments":[{"id":"10","comment_text":"oldest","user":{"id":2772463,"username":"Alex Johnson"},"date":"1567780450202"}]}`) //nolint:errcheck // test helper
			default:
				// The walk asks once more with the oldest comment as
				// cursor; repeating it ends the walk.
				io.WriteString(w, `{"comments":[{"id":"10","comment_text":"oldest","user":{"id":2772463,"username":"Alex Johnson"},"date":"1567780450202"}]}`) //nolint:errcheck // test helper
			}
		case "/v2/task/9block":
			io.WriteString(w, taskJSON("9block", "PROJ-9", "Blocker", "complete", "closed", nil)) //nolint:errcheck // test helper
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	issue, err := a.FetchIssueByID(t.Context(), "9hx")
	if err != nil {
		t.Fatalf("FetchIssueByID: %v", err)
	}
	if len(issue.Comments) != 2 || issue.Comments[0].ID != "10" || issue.Comments[1].ID != "30" {
		t.Fatalf("comments = %+v, want oldest first", issue.Comments)
	}
	adaptertest.AssertCommentsAscending(t, issue.Comments)
	if issue.Comments[0].AuthorID != "2772463" {
		t.Errorf("AuthorID = %q, want the numeric account id as text", issue.Comments[0].AuthorID)
	}
	if issue.Comments[0].CreatedAt != "2019-09-06T14:34:10.202Z" {
		t.Errorf("CreatedAt = %q, want milliseconds converted to RFC3339", issue.Comments[0].CreatedAt)
	}
	if len(issue.BlockedBy) != 1 || issue.BlockedBy[0].State != "complete" {
		t.Errorf("BlockedBy = %+v, want the blocker with its current state", issue.BlockedBy)
	}
}

func TestFetchIssueComments_NotFound(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	_, err := a.FetchIssueComments(t.Context(), "missing")
	assertTrackerErrorKind(t, err, domain.ErrTrackerNotFound)
}

func TestFetchIssueComments_EmptyNonNil(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"comments":[]}`) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	got, err := a.FetchIssueComments(t.Context(), "9hx")
	if err != nil {
		t.Fatalf("FetchIssueComments: %v", err)
	}
	adaptertest.AssertEmptyNonNil(t, got, "FetchIssueComments")
}

func TestFetchIssueStatesByIDs(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/task/9hx":
			io.WriteString(w, taskJSON("9hx", "", "A", "in progress", "custom", nil)) //nolint:errcheck // test helper
		case "/v2/task/missing":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	got, err := a.FetchIssueStatesByIDs(t.Context(), []string{"9hx", "missing"})
	if err != nil {
		t.Fatalf("FetchIssueStatesByIDs: %v", err)
	}
	if got["9hx"] != "in progress" {
		t.Errorf("states = %v, want 9hx in progress", got)
	}
	adaptertest.AssertStateMapOmitsMissing(t, []string{"9hx", "missing"}, got)

	empty, err := a.FetchIssueStatesByIDs(t.Context(), nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("empty input = %v, %v, want a non-nil empty map", empty, err)
	}
}

func TestFetchIssueStatesAndLabelsByIDs(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, taskJSON("9hx", "", "A", "to do", "open", nil)) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	got, err := a.FetchIssueStatesAndLabelsByIDs(t.Context(), []string{"9hx"})
	if err != nil {
		t.Fatalf("FetchIssueStatesAndLabelsByIDs: %v", err)
	}
	read := got["9hx"]
	if read.State != "to do" || len(read.Labels) != 1 || read.Labels[0] != "backend" {
		t.Errorf("read = %+v, want to do with the lowercased complete label set", read)
	}

	empty, err := a.FetchIssueStatesAndLabelsByIDs(t.Context(), nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("empty input = %v, %v, want a non-nil empty map", empty, err)
	}
}

func TestFetchIssueStatesByIdentifiers_CustomAndNative(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/task/PROJ-7":
			q := r.URL.Query()
			if q.Get("custom_task_ids") != "true" || q.Get("team_id") != "999" {
				// The native read of a custom id misses; only the
				// custom-id lookup resolves it.
				w.WriteHeader(http.StatusNotFound)
				return
			}
			io.WriteString(w, taskJSON("9hx", "PROJ-7", "A", "complete", "closed", nil)) //nolint:errcheck // test helper
		case "/v2/task/9zz":
			if q := r.URL.Query(); q.Get("custom_task_ids") == "true" {
				t.Errorf("native-id lookup must not send custom_task_ids: %s", q.Encode())
			}
			io.WriteString(w, taskJSON("9zz", "", "B", "to do", "open", nil)) //nolint:errcheck // test helper
		case "/v2/task/NOPE-1":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	got, err := a.FetchIssueStatesByIdentifiers(t.Context(), []string{"PROJ-7", "9zz", "NOPE-1"})
	if err != nil {
		t.Fatalf("FetchIssueStatesByIdentifiers: %v", err)
	}
	if got["PROJ-7"] != "complete" || got["9zz"] != "to do" {
		t.Errorf("states = %v, want custom and native lookups resolved", got)
	}
	if _, present := got["NOPE-1"]; present {
		t.Errorf("states = %v, want the missing identifier omitted", got)
	}
}

func TestFetchIssuesByStates(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := taskJSON("1", "", "A", "Complete", "closed", nil)
		io.WriteString(w, fmt.Sprintf(`{"tasks":[%s],"last_page":true}`, a)) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	got, err := a.FetchIssuesByStates(t.Context(), []string{"complete"})
	if err != nil {
		t.Fatalf("FetchIssuesByStates: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("got %d issues, want the closed one matched ignoring case", len(got))
	}
	empty, err := a.FetchIssuesByStates(t.Context(), nil)
	if err != nil {
		t.Fatalf("FetchIssuesByStates empty: %v", err)
	}
	adaptertest.AssertEmptyNonNil(t, empty, "FetchIssuesByStates")
}

func TestTransitionIssue(t *testing.T) {
	t.Parallel()
	var sent []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/list/12345":
			io.WriteString(w, `{"statuses":[{"status":"to do","type":"open"},{"status":"in progress","type":"custom"}]}`) //nolint:errcheck // test helper
		case r.Method == http.MethodPut && r.URL.Path == "/v2/task/9hx":
			sent, _ = io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(sent, &body)
			if body["status"] != "in progress" {
				t.Errorf("status = %v, want in progress", body["status"])
			}
			io.WriteString(w, taskJSON("9hx", "", "A", "in progress", "custom", nil)) //nolint:errcheck // test helper
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	if err := a.TransitionIssue(t.Context(), "9hx", "In Progress"); err != nil {
		t.Fatalf("TransitionIssue: %v", err)
	}
	if sent == nil {
		t.Fatal("no write was sent")
	}
}

func TestTransitionIssue_UnknownStateIsPayloadErrorWithoutWrite(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"statuses":[{"status":"to do","type":"open"}]}`) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	err := a.TransitionIssue(t.Context(), "9hx", "no such state")
	assertTrackerErrorKind(t, err, domain.ErrTrackerPayload)
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want only the status read and no write", calls.Load())
	}
}

func TestCommentIssue_SendsExactlyOneCreate(t *testing.T) {
	t.Parallel()
	var creates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v2/task/9hx/comment" {
			creates.Add(1)
			body, _ := io.ReadAll(r.Body)
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("body: %v", err)
			}
			if payload["comment_text"] != "hello" {
				t.Errorf("comment_text = %v, want hello", payload["comment_text"])
			}
			io.WriteString(w, `{"id":"458","hist_id":"26508","date":1568036964079}`) //nolint:errcheck // test helper
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	id, err := a.CommentIssue(t.Context(), "9hx", "hello")
	if err != nil {
		t.Fatalf("CommentIssue: %v", err)
	}
	if id != "458" {
		t.Errorf("comment id = %q, want 458 from the create response", id)
	}
	if got := int(creates.Load()); got != 1 {
		t.Errorf("creates = %d, want exactly one", got)
	}
}

func TestCommentIssue_MissingIdentityIsPayloadError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{}`) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	id, err := a.CommentIssue(t.Context(), "9hx", "hello")
	if id != "" {
		t.Errorf("id = %q, want empty on failure", id)
	}
	assertTrackerErrorKind(t, err, domain.ErrTrackerPayload)
}

func TestCommentIssue_RateLimitedIsAPIError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Reset", "1568036964")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"err":"rate limited"}`) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	_, err := a.CommentIssue(t.Context(), "9hx", "hello")
	assertTrackerErrorKind(t, err, domain.ErrTrackerAPI)
}

func TestAddAndRemoveLabel(t *testing.T) {
	t.Parallel()
	var tags []string
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	writeTask := func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString(`{"id":"9hx","custom_id":null,"name":"A","status":{"status":"to do","type":"open"},"date_created":"1567780450202","date_updated":"1567780450203","tags":[`)
		for i, name := range tags {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"name":%q}`, name)
		}
		b.WriteString(`]}`)
		io.WriteString(w, b.String()) //nolint:errcheck // test helper
	}
	mux.HandleFunc("/v2/task/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeTask(w, r)
			return
		}
		t.Errorf("unexpected %s %s", r.Method, r.URL)
	})
	// FetchIssueByID also reads comments and blockers.
	mux.HandleFunc("/v2/task/{id}/comment", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"comments":[]}`) //nolint:errcheck // test helper
	})
	mux.HandleFunc("/v2/task/{id}/tag/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		switch r.Method {
		case http.MethodPost:
			tags = append(tags, name)
		case http.MethodDelete:
			next := tags[:0]
			for _, tag := range tags {
				if !strings.EqualFold(tag, name) {
					next = append(next, tag)
				}
			}
			tags = next
		}
		io.WriteString(w, `{}`) //nolint:errcheck // test helper
	})

	tags = []string{"Backend"}
	a := mustAdapter(t, validConfig(srv.URL))
	before, err := a.FetchIssueByID(t.Context(), "9hx")
	if err != nil {
		t.Fatalf("FetchIssueByID before: %v", err)
	}
	if err := a.AddLabel(t.Context(), "9hx", "urgent"); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	after, err := a.FetchIssueByID(t.Context(), "9hx")
	if err != nil {
		t.Fatalf("FetchIssueByID after add: %v", err)
	}
	adaptertest.AssertLabelAddIsAdditive(t, before.Labels, after.Labels, "urgent")

	if err := a.RemoveLabel(t.Context(), "9hx", "backend"); err != nil {
		t.Fatalf("RemoveLabel: %v", err)
	}
	removed, err := a.FetchIssueByID(t.Context(), "9hx")
	if err != nil {
		t.Fatalf("FetchIssueByID after remove: %v", err)
	}
	if len(removed.Labels) != 1 || removed.Labels[0] != "urgent" {
		t.Errorf("labels after remove = %v, want only urgent", removed.Labels)
	}

	if err := a.RemoveLabel(t.Context(), "9hx", "absent"); err != nil {
		t.Errorf("RemoveLabel absent: %v", err)
	}
	err = a.AddLabel(t.Context(), "9hx", "   ")
	assertTrackerErrorKind(t, err, domain.ErrTrackerPayload)
}

func TestFetchBoardStates(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/list/12345" {
			t.Errorf("request = %s", r.URL)
		}
		io.WriteString(w, `{"id":"12345","statuses":[
			{"status":"to do","orderindex":0,"color":"#d3d3d3","type":"open"},
			{"status":"in progress","orderindex":1,"color":"#d3d3d3","type":"custom"},
			{"status":"review","orderindex":2,"color":"#d3d3d3","type":"active"},
			{"status":"complete","orderindex":3,"color":"#6bc950","type":"closed"},
			{"status":"to do","orderindex":4,"color":"#d3d3d3","type":"open"}
		]}`) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	got, err := a.FetchBoardStates(t.Context())
	if err != nil {
		t.Fatalf("FetchBoardStates: %v", err)
	}
	want := []domain.BoardState{
		{Name: "to do", Category: domain.BoardWaiting},
		{Name: "in progress", Category: domain.BoardStarted},
		{Name: "review", Category: domain.BoardStarted},
		{Name: "complete", Category: domain.BoardDone},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("states[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFindUserAndCommentMentioning(t *testing.T) {
	t.Parallel()
	var sent []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/list/12345/member":
			io.WriteString(w, `{"members":[
				{"id":812,"username":"John Doe","email":"john@example.com"},
				{"id":813,"username":"Jane Doe","email":"jane@example.com"}
			]}`) //nolint:errcheck // test helper
		case r.URL.Path == "/v2/team":
			io.WriteString(w, `{"teams":[{"id":"999","name":"WS","color":"#000","avatar":"","members":[
				{"user":{"id":900,"username":"Inherited Person","email":"inherited@example.com"}},
				{"user":{"id":812,"username":"John Doe","email":"john@example.com"}}
			]}]}`) //nolint:errcheck // test helper
		case r.URL.Path == "/v2/task/9hx/comment" && r.Method == http.MethodPost:
			sent, _ = io.ReadAll(r.Body)
			io.WriteString(w, `{"id":"77"}`) //nolint:errcheck // test helper
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))

	user, err := a.FindUser(t.Context(), "inherited person")
	if err != nil {
		t.Fatalf("FindUser inherited: %v", err)
	}
	if user.ID != "900" || user.Name != "Inherited Person" {
		t.Errorf("user = %+v, want the inherited member found through the workspace list", user)
	}

	user, err = a.FindUser(t.Context(), "JOHN@EXAMPLE.COM")
	if err != nil {
		t.Fatalf("FindUser email: %v", err)
	}
	if user.ID != "812" {
		t.Errorf("user = %+v, want John Doe by email ignoring case", user)
	}

	_, err = a.FindUser(t.Context(), "Nobody")
	assertTrackerErrorKind(t, err, domain.ErrTrackerNotFound)

	id, err := a.CommentMentioning(t.Context(), "9hx", domain.TrackerUser{ID: "812", Name: "John Doe"}, "please look")
	if err != nil {
		t.Fatalf("CommentMentioning: %v", err)
	}
	if id != "77" {
		t.Errorf("id = %q, want 77", id)
	}
	var payload struct {
		Comment []map[string]any `json:"comment"`
	}
	if err := json.Unmarshal(sent, &payload); err != nil {
		t.Fatalf("decode sent comment: %v", err)
	}
	foundTag := false
	for _, seg := range payload.Comment {
		if seg["type"] == "tag" {
			foundTag = true
			if u, ok := seg["user"].(map[string]any); ok {
				if u["id"] == nil {
					t.Errorf("tag segment carries no user id: %v", seg)
				}
			}
		}
	}
	if !foundTag {
		t.Errorf("sent comment carries no tag segment: %s", sent)
	}
}

func TestFindUser_AmbiguousIsPayloadError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"members":[
			{"id":1,"username":"Sam Smith","email":"sam1@example.com"},
			{"id":2,"username":"Sam Smith","email":"sam2@example.com"}
		]}`) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	_, err := a.FindUser(t.Context(), "sam smith")
	assertTrackerErrorKind(t, err, domain.ErrTrackerPayload)
}

func TestCommentsPreserveMillisecondsExactly(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("start_id") {
		case "":
			io.WriteString(w, `{"comments":[{"id":"2","comment_text":"y","user":{"id":1,"username":"A"},"date":"1567780450300"}]}`) //nolint:errcheck // test helper
		case "2":
			io.WriteString(w, `{"comments":[{"id":"1","comment_text":"x","user":{"id":1,"username":"A"},"date":"1567780450202"}]}`) //nolint:errcheck // test helper
		default:
			// The cursor comment repeats; the walk must not duplicate it.
			io.WriteString(w, `{"comments":[{"id":"1","comment_text":"x","user":{"id":1,"username":"A"},"date":"1567780450202"}]}`) //nolint:errcheck // test helper
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	got, err := a.FetchIssueComments(t.Context(), "9hx")
	if err != nil {
		t.Fatalf("FetchIssueComments: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d comments, want 2 (the cursor comment is not repeated)", len(got))
	}
	if got[0].ID != "1" || got[1].ID != "2" {
		t.Errorf("comments = %+v, want oldest first without the repeated cursor", got)
	}
	for _, c := range got {
		if _, err := c.CreatedTime(); err != nil {
			t.Errorf("CreatedTime: %v (CreatedAt=%q)", err, c.CreatedAt)
		}
	}
}

func TestHTTPErrorMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code int
		kind domain.TrackerErrorKind
	}{
		{http.StatusUnauthorized, domain.ErrTrackerAuth},
		{http.StatusForbidden, domain.ErrTrackerAuth},
		{http.StatusBadRequest, domain.ErrTrackerPayload},
		{http.StatusTooManyRequests, domain.ErrTrackerAPI},
		{http.StatusInternalServerError, domain.ErrTrackerTransport},
		{http.StatusBadGateway, domain.ErrTrackerTransport},
		{http.StatusTeapot, domain.ErrTrackerAPI},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				io.WriteString(w, `{"err":"boom"}`) //nolint:errcheck // test helper
			}))
			defer srv.Close()
			a := mustAdapter(t, validConfig(srv.URL))
			_, err := a.FetchIssueComments(t.Context(), "9hx")
			assertTrackerErrorKind(t, err, tc.kind)
			var te *domain.TrackerError
			if errors.As(err, &te) && te.Status != tc.code {
				t.Errorf("status = %d, want %d", te.Status, tc.code)
			}
		})
	}
}

func TestSetTrackerStatesHonored(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := taskJSON("1", "", "A", "to do", "open", nil)
		b := taskJSON("2", "", "B", "custom state", "custom", nil)
		io.WriteString(w, fmt.Sprintf(`{"tasks":[%s,%s],"last_page":true}`, a, b)) //nolint:errcheck // test helper
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	a.SetTrackerStates(func() domain.TrackerStates {
		return domain.TrackerStates{Active: []string{"custom state"}}
	})
	got, err := a.FetchCandidateIssues(t.Context())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(got) != 1 || got[0].ID != "2" {
		t.Errorf("got %+v, want only the newly-active state", got)
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/task/9hx":
			io.WriteString(w, taskJSON("9hx", "", "A", "to do", "open", nil)) //nolint:errcheck // test helper
		case "/v2/task/9hx/comment":
			io.WriteString(w, `{"comments":[]}`) //nolint:errcheck // test helper
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := mustAdapter(t, validConfig(srv.URL))
	done := make(chan struct{}, 8)
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			_, _ = a.FetchIssueByID(context.Background(), "9hx")
			_, _ = a.FetchIssueComments(context.Background(), "9hx")
			_, _ = a.FetchIssueStatesByIDs(context.Background(), []string{"9hx"})
		}()
	}
	for range 8 {
		<-done
	}
}

// fieldsFromConfig builds the validation fields from a config map the
// way the preflight pipeline would.
func fieldsFromConfig(config map[string]any) registry.TrackerConfigFields {
	str := func(key string) string {
		v, _ := config[key].(string)
		return v
	}
	list := func(key string) []string {
		raw, _ := config[key].([]any)
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return registry.TrackerConfigFields{
		Kind:           "clickup",
		Project:        str("project"),
		Endpoint:       str("endpoint"),
		APIKey:         str("api_key"),
		ActiveStates:   list("active_states"),
		TerminalStates: list("terminal_states"),
		QueryFilter:    str("query_filter"),
	}
}
