package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sortie-ai/sortie/internal/orchestrator"
)

// maxQuestionRequest bounds the body of a request to resolve a question.
const maxQuestionRequest = 64 << 10

// QuestionsFunc lists the questions of agents nobody has answered, oldest
// first; ctx is the request's context.
type QuestionsFunc func(ctx context.Context) ([]orchestrator.WaitingQuestion, orchestrator.QuestionStatus)

// ResolveQuestionFunc applies an action to the question the issue was left
// with at askedAt; ctx is the request's context.
type ResolveQuestionFunc func(ctx context.Context, identifier string, askedAt time.Time, action orchestrator.QuestionAction, text string) orchestrator.QuestionStatus

// questionsResponse is the body of a 200 from GET /api/v1/questions.
type questionsResponse struct {
	Questions []questionResponse `json:"questions"`
}

type questionResponse struct {
	IssueIdentifier   string    `json:"issue_identifier"`
	DisplayIdentifier string    `json:"display_identifier"`
	Title             string    `json:"title"`
	URL               string    `json:"url"`
	WaitsFor          string    `json:"waits_for"`
	Text              string    `json:"text"`
	AskedAt           time.Time `json:"asked_at"`
}

// resolveQuestionRequest is the body of POST /api/v1/questions/{identifier}.
type resolveQuestionRequest struct {
	AskedAt time.Time `json:"asked_at"`
	Action  string    `json:"action"`
	Text    string    `json:"text,omitempty"`
}

// resolveQuestionResponse is the body of a 200 from
// POST /api/v1/questions/{identifier}.
type resolveQuestionResponse struct {
	IssueIdentifier string `json:"issue_identifier"`
	Action          string `json:"action"`
}

func (s *Server) routeQuestions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.methodNotAllowed(w, r, http.MethodGet)
		return
	}
	if s.questionsFn == nil {
		s.questionError(w, orchestrator.QuestionDraining, "")
		return
	}
	waiting, status := s.questionsFn(r.Context())
	s.extendWrite(w)
	if status != orchestrator.QuestionDone {
		s.questionError(w, status, "")
		return
	}
	resp := questionsResponse{Questions: make([]questionResponse, len(waiting))}
	for i, q := range waiting {
		resp.Questions[i] = questionResponse{
			IssueIdentifier: q.Identifier, DisplayIdentifier: q.DisplayID, Title: q.Title, URL: q.URL,
			WaitsFor: q.Stage, Text: q.Text, AskedAt: q.AskedAt.UTC(),
		}
	}
	writeJSON(w, s.logger, http.StatusOK, resp)
}

func (s *Server) routeResolveQuestion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r, http.MethodPost)
		return
	}
	if s.resolveQuestionFn == nil || s.drainingFlag.Load() {
		s.questionError(w, orchestrator.QuestionDraining, "")
		return
	}
	var req resolveQuestionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxQuestionRequest)).Decode(&req); err != nil {
		writeErrorJSON(w, s.logger, http.StatusBadRequest, "invalid_request", "the body is not a valid request: "+err.Error())
		return
	}
	identifier := r.PathValue("identifier")
	status := s.resolveQuestionFn(r.Context(), identifier, req.AskedAt, orchestrator.QuestionAction(req.Action), req.Text)
	s.extendWrite(w)
	if status != orchestrator.QuestionDone {
		s.questionError(w, status, identifier)
		return
	}
	writeJSON(w, s.logger, http.StatusOK, resolveQuestionResponse{IssueIdentifier: identifier, Action: req.Action})
}

// extendWrite gives the response its time again: the wait for the event loop
// is unbounded, so the server's own deadline may have lapsed.
func (s *Server) extendWrite(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.httpServer.WriteTimeout))
}

func (s *Server) questionError(w http.ResponseWriter, status orchestrator.QuestionStatus, identifier string) {
	switch status {
	case orchestrator.QuestionInvalid:
		writeErrorJSON(w, s.logger, http.StatusBadRequest, "invalid_request", "action must be approve, answer, or reject, and the last two need a text")
	case orchestrator.QuestionNotFound:
		writeErrorJSON(w, s.logger, http.StatusNotFound, "question_not_waiting", fmt.Sprintf("issue %q has no such question waiting for that; nothing changed", identifier))
	case orchestrator.QuestionFailed:
		writeErrorJSON(w, s.logger, http.StatusInternalServerError, "questions_failed", "Sortie could not read or save the question; nothing changed")
	default:
		writeErrorJSON(w, s.logger, http.StatusServiceUnavailable, "questions_unavailable", "Sortie did not take the request; nothing changed")
	}
}
