package clickup

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

// serve answers each "METHOD path" with its body and 404s the rest.
func serve(t *testing.T, routes map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, body) //nolint:errcheck // test helper
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestAssigneeFilterDropsTasksOfOthers(t *testing.T) {
	t.Parallel()
	mine := taskJSON("mine", "", "Mine", "to do", "open", nil)
	other := strings.ReplaceAll(taskJSON("other", "", "Other", "to do", "open", nil), "2772463", "55")
	cfg := validConfig(serve(t, map[string]string{
		"GET /v2/user":            `{"user":{"id":2772463}}`,
		"GET /v2/list/12345/task": fmt.Sprintf(`{"tasks":[%s,%s],"last_page":true}`, mine, other),
	}))
	cfg["query_filter"] = "assignee=me"
	issues, err := mustAdapter(t, cfg).FetchCandidateIssues(t.Context())
	if err != nil || len(issues) != 1 || issues[0].ID != "mine" {
		t.Errorf("issues = %+v, %v, want only mine even when the server ignores the filter", issues, err)
	}
}

func TestDependencyBlocksOnlyTheWaitingTask(t *testing.T) {
	t.Parallel()
	waiter := taskJSON("waiter", "", "Waiter", "to do", "open", []string{"first"})
	first := strings.Replace(taskJSON("first", "", "First", "to do", "open", []string{"x"}),
		`"task_id":"first","depends_on":"x"`, `"task_id":"waiter","depends_on":"first"`, 1)
	cfg := validConfig(serve(t, map[string]string{
		"GET /v2/list/12345/task": fmt.Sprintf(`{"tasks":[%s,%s],"last_page":true}`, waiter, first),
	}))
	issues, err := mustAdapter(t, cfg).FetchCandidateIssues(t.Context())
	if err != nil || len(issues) != 2 {
		t.Fatalf("issues = %+v, %v", issues, err)
	}
	if got := issues[0].BlockedBy; len(got) != 1 || got[0].ID != "first" {
		t.Errorf("waiter blocked by %+v, want first", got)
	}
	if got := issues[1].BlockedBy; len(got) != 0 {
		t.Errorf("first blocked by %+v, want nothing: it would never start", got)
	}
}

func TestCommentsIncludeThreadReplies(t *testing.T) {
	t.Parallel()
	a := mustAdapter(t, validConfig(serve(t, map[string]string{
		"GET /v2/task/9hx/comment": `{"comments":[
			{"id":"3","comment_text":"later","user":{"id":1},"date":"3000","reply_count":0},
			{"id":"1","comment_text":"question","user":{"id":1},"date":"1000","reply_count":"1"}]}`,
		"GET /v2/comment/1/reply": `{"comments":[{"id":"2","comment_text":"answer","user":{"id":812},"date":"2000"}]}`,
	})))
	got, err := a.FetchIssueComments(t.Context(), "9hx")
	if err != nil || len(got) != 3 || got[0].ID != "1" || got[1].ID != "2" || got[2].ID != "3" {
		t.Fatalf("comments = %+v, %v, want 1, 2, 3", got, err)
	}
	if got[1].Body != "answer" || got[1].AuthorID != "812" {
		t.Errorf("reply = %+v, want the answer of 812", got[1])
	}
}

func TestCommentMentions(t *testing.T) {
	t.Parallel()
	a := mustAdapter(t, validConfig(serve(t, map[string]string{
		"GET /v2/task/9hx/comment": `{"comments":[
			{"id":"1","comment_text":"@Ana please","comment":[{"type":"tag","user":{"id":812,"username":"Ana"}},{"text":" please"}],"user":{"id":1},"date":"1000"},
			{"id":"2","comment_text":"plain","comment":[{"text":"plain"}],"user":{"id":1},"date":"2000"}]}`,
	})))
	got, err := a.FetchIssueComments(t.Context(), "9hx")
	if err != nil || len(got) != 2 {
		t.Fatalf("comments = %+v, %v, want two", got, err)
	}
	if !slices.Equal(got[0].Mentions, []string{"812"}) || len(got[1].Mentions) != 0 {
		t.Errorf("mentions = %q and %q, want 812 and none", got[0].Mentions, got[1].Mentions)
	}
}

func TestCommentIdentityAsNumber(t *testing.T) {
	t.Parallel()
	a := mustAdapter(t, validConfig(serve(t, map[string]string{"POST /v2/task/9hx/comment": `{"id":458}`})))
	if id, err := a.CommentIssue(t.Context(), "9hx", "hello"); err != nil || id != "458" {
		t.Errorf("CommentIssue = %q, %v, want 458: a posted comment must not read as failed", id, err)
	}
}

func TestWorkspaceLookupRecoversFromFailure(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/team":
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			io.WriteString(w, `{"teams":[{"id":"999"}]}`) //nolint:errcheck // test helper
		case "/v2/task/PROJ-7":
			if r.URL.Query().Get("team_id") != "999" {
				w.WriteHeader(http.StatusUnauthorized) // no such native id
				return
			}
			io.WriteString(w, taskJSON("9hx", "PROJ-7", "A", "complete", "closed", nil)) //nolint:errcheck // test helper
		}
	}))
	defer srv.Close()
	cfg := validConfig(srv.URL)
	delete(cfg, "workspace_id")
	a := mustAdapter(t, cfg)
	_, err := a.FetchIssueStatesByIdentifiers(t.Context(), []string{"PROJ-7"})
	assertTrackerErrorKind(t, err, domain.ErrTrackerTransport)
	got, err := a.FetchIssueStatesByIdentifiers(t.Context(), []string{"PROJ-7"})
	if err != nil || got["PROJ-7"] != "complete" {
		t.Errorf("states = %v, %v, want the second read to recover", got, err)
	}
}

func TestFindUserSeesNewMembersOfTheWorkspace(t *testing.T) {
	t.Parallel()
	routes := map[string]string{
		"GET /v2/list/12345/member": `{"members":[]}`,
		"GET /v2/team": `{"teams":[{"id":"999","members":[{"user":{"id":812,"username":"Willian Cueva"}}]},
			{"id":"1000","members":[{"user":{"id":900,"username":"Willian Cueva"}}]}]}`,
	}
	a := mustAdapter(t, validConfig(serve(t, routes)))
	if user, err := a.FindUser(t.Context(), "Willian Cueva"); err != nil || user.ID != "812" {
		t.Errorf("FindUser = %+v, %v, want 812 from the configured workspace", user, err)
	}
	routes["GET /v2/list/12345/member"] = `{"members":[{"id":7,"username":"New Person"}]}`
	if user, err := a.FindUser(t.Context(), "New Person"); err != nil || user.ID != "7" {
		t.Errorf("FindUser = %+v, %v, want a person added after the first read", user, err)
	}
}

func TestProjectURLNeedsTheWorkspace(t *testing.T) {
	t.Parallel()
	cfg := validConfig("https://api.clickup.com/api")
	if got := mustAdapter(t, cfg).ProjectURL(); got != "https://app.clickup.com/999/v/li/12345" {
		t.Errorf("ProjectURL = %q", got)
	}
	delete(cfg, "workspace_id")
	if got := mustAdapter(t, cfg).ProjectURL(); got != "" {
		t.Errorf("ProjectURL = %q, want none without a workspace", got)
	}
}

func TestErrorsNeverCarryTheToken(t *testing.T) {
	t.Parallel()
	for _, status := range []int{400, 401, 409, 500} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			io.WriteString(w, `{"err":"failed for pk_SECRET","ECODE":"ITEM_013"}`) //nolint:errcheck // test helper
		}))
		cfg := validConfig(srv.URL)
		cfg["api_key"] = "pk_SECRET"
		_, err := mustAdapter(t, cfg).FetchCandidateIssues(t.Context())
		srv.Close()
		if err == nil || strings.Contains(err.Error(), "pk_SECRET") {
			t.Errorf("status %d: err = %v, want an error without the token", status, err)
		}
		if status != 401 && (err == nil || !strings.Contains(err.Error(), "ITEM_013")) {
			t.Errorf("status %d: err = %v, want the ClickUp error code", status, err)
		}
	}
	cfg := validConfig("://bad pk_SECRET")
	if _, err := NewClickUpAdapter(cfg); err == nil || strings.Contains(err.Error(), "pk_SECRET") {
		t.Errorf("err = %v, want an error without the endpoint text", err)
	}
	diags := validateConfig(fieldsFromConfig(cfg))
	if len(diags) == 0 {
		t.Error("want the endpoint reported")
	}
	for _, d := range diags {
		if strings.Contains(d.Message, "pk_SECRET") {
			t.Errorf("diagnostic carries the token: %+v", d)
		}
	}
}
