package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/orchestrator"
	"github.com/sortie-ai/sortie/internal/storage"
)

func TestQuestions(t *testing.T) {
	t.Parallel()

	askedAt := time.Date(2026, 2, 24, 20, 0, 0, 0, time.UTC)
	var got []string
	waiting := func(context.Context) ([]orchestrator.WaitingQuestion, orchestrator.QuestionStatus) {
		return []orchestrator.WaitingQuestion{{Identifier: "o/r#1", DisplayID: "#1", Title: "Prices", URL: "https://x/1", Stage: storage.QuestionForApproval, Text: "Is VAT included?", AskedAt: askedAt}}, orchestrator.QuestionDone
	}
	status := orchestrator.QuestionDone
	resolve := func(_ context.Context, identifier string, at time.Time, action orchestrator.QuestionAction, text string) orchestrator.QuestionStatus {
		got = append(got, identifier+"|"+at.Format(time.RFC3339)+"|"+string(action)+"|"+text)
		return status
	}
	handler := func(p Params) http.Handler {
		p.SnapshotFn, p.RefreshFn, p.Logger = fixedSnapshot(orchestrator.RuntimeSnapshotResult{}), acceptingRefresh(), slog.New(slog.DiscardHandler)
		return New(p).httpServer.Handler
	}
	full := handler(Params{QuestionsFn: waiting, ResolveQuestionFn: resolve})
	const body = `{"asked_at":"2026-02-24T20:00:00Z","action":"approve","text":"Do prices include VAT?"}`

	for _, tt := range []struct {
		name, method, path, body string
		handler                  http.Handler
		status                   orchestrator.QuestionStatus
		want                     int
		contains                 string
	}{
		{"list", "GET", "/api/v1/questions", "", full, 0, 200, `"questions":[{"issue_identifier":"o/r#1","display_identifier":"#1","title":"Prices","url":"https://x/1","waits_for":"approval","text":"Is VAT included?","asked_at":"2026-02-24T20:00:00Z"}]`},
		{"list by post", "POST", "/api/v1/questions", "", full, 0, 405, "method_not_allowed"},
		{"list without a source", "GET", "/api/v1/questions", "", handler(Params{}), 0, 503, "questions_unavailable"},
		{"approve", "POST", "/api/v1/questions/o%2Fr%231", body, full, orchestrator.QuestionDone, 200, `{"issue_identifier":"o/r#1","action":"approve"}`},
		{"resolve by get", "GET", "/api/v1/questions/x", "", full, 0, 405, "method_not_allowed"},
		{"not JSON", "POST", "/api/v1/questions/x", "approve", full, 0, 400, "invalid_request"},
		{"too long", "POST", "/api/v1/questions/x", `{"text":"` + strings.Repeat("a", maxQuestionRequest) + `"}`, full, 0, 400, "invalid_request"},
		{"refused", "POST", "/api/v1/questions/x", body, full, orchestrator.QuestionInvalid, 400, "invalid_request"},
		{"gone", "POST", "/api/v1/questions/x", body, full, orchestrator.QuestionNotFound, 404, "question_not_waiting"},
		{"not saved", "POST", "/api/v1/questions/x", body, full, orchestrator.QuestionFailed, 500, "questions_failed"},
		{"stopping", "POST", "/api/v1/questions/x", body, full, orchestrator.QuestionDraining, 503, "questions_unavailable"},
	} {
		status = tt.status
		rec := httptest.NewRecorder()
		tt.handler.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))
		if text, _ := io.ReadAll(rec.Body); rec.Code != tt.want || !strings.Contains(string(text), tt.contains) {
			t.Errorf("%s: %d %s, want %d with %s", tt.name, rec.Code, text, tt.want, tt.contains)
		}
	}
	if want := "o/r#1|2026-02-24T20:00:00Z|approve|Do prices include VAT?"; len(got) != 5 || got[0] != want {
		t.Errorf("resolved %q, want 5 with the first %q", got, want)
	}

	foreign := httptest.NewRequest("POST", "/api/v1/questions/x", strings.NewReader(body))
	foreign.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	full.ServeHTTP(rec, foreign)
	if rec.Code != http.StatusForbidden || len(got) != 5 {
		t.Errorf("request of another site = %d after %d calls, want 403 and none", rec.Code, len(got)-5)
	}
}
