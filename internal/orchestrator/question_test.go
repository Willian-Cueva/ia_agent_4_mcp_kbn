package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/notify/route"
	"github.com/sortie-ai/sortie/internal/storage/sqlite"
	"github.com/sortie-ai/sortie/internal/waittest"
	"github.com/sortie-ai/sortie/internal/workspace"
)

// boardTracker holds one issue whose state and comments change as a real
// board's would.
type boardTracker struct {
	*mockTrackerAdapter
	mu       sync.Mutex
	state    string
	comments []domain.Comment
	labels   []string
	moveErr  error
	asked    func() // runs after a question is posted
}

const boardIssueID = "ASK-1"

func (b *boardTracker) FetchCandidateIssues(context.Context) ([]domain.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != "To Do" {
		return nil, nil
	}
	return []domain.Issue{{ID: boardIssueID, Identifier: "PROJ-1", Title: "t", State: b.state}}, nil
}

func (b *boardTracker) FetchIssueStatesByIDs(context.Context, []string) (map[string]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return map[string]string{boardIssueID: b.state}, nil
}

func (b *boardTracker) FetchIssueStatesAndLabelsByIDs(context.Context, []string) (map[string]domain.IssueStateAndLabels, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return map[string]domain.IssueStateAndLabels{boardIssueID: {State: b.state}}, nil
}

func (b *boardTracker) FetchIssueComments(context.Context, string) ([]domain.Comment, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.comments), nil
}

func (b *boardTracker) TransitionIssue(_ context.Context, _, target string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.moveErr != nil {
		return b.moveErr
	}
	b.state = target
	return nil
}

func (b *boardTracker) AddLabel(_ context.Context, _, label string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.labels = append(b.labels, label)
	return nil
}

func (b *boardTracker) FindUser(_ context.Context, name string) (domain.TrackerUser, error) {
	return domain.TrackerUser{ID: "expert-id", Name: name}, nil
}

func (b *boardTracker) CommentMentioning(_ context.Context, _ string, user domain.TrackerUser, text string) (string, error) {
	id := b.say("sortie-id", "@"+user.Name+"\n"+text)
	if b.asked != nil {
		b.asked()
	}
	return id, nil
}

func (b *boardTracker) say(authorID, body string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := "c-" + strconv.Itoa(len(b.comments)+1)
	b.comments = append(b.comments, domain.Comment{
		ID: id, AuthorID: authorID, AuthorKind: domain.CommentAuthorPerson, Body: body, CreatedAt: "2026-12-23T20:00:00Z",
	})
	return id
}

func (b *boardTracker) want(t *testing.T, when, state string, comments int) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != state || len(b.comments) != comments {
		t.Fatalf("%s: state = %q with %d comments, want %q with %d", when, b.state, len(b.comments), state, comments)
	}
}

type questionScene struct {
	*testing.T
	board   *boardTracker
	store   *sqlite.Store
	wm      *stubWorkflowManager
	resumes chan string
	orch    *Orchestrator
}

func newQuestionScene(t *testing.T, questions config.QuestionsConfig) *questionScene {
	t.Helper()
	s := &questionScene{
		T:       t,
		board:   &boardTracker{mockTrackerAdapter: &mockTrackerAdapter{}, state: "To Do"},
		store:   openParkStore(t),
		wm:      &stubWorkflowManager{config: defaultWorkerConfig(t.TempDir()), template: mustParseTemplate(t, "work")},
		resumes: make(chan string, 1),
	}
	s.wm.config.Tracker.Kind, s.wm.config.Tracker.APIKey = "mock", "key"
	s.wm.config.Agent.MaxTurns, s.wm.config.Agent.MaxConcurrentAgents = 1, 1
	s.wm.config.Questions = questions
	s.start(exitStateWithIssue(t, boardIssueID, "To Do"))
	return s
}

func (s *questionScene) start(state *State) {
	regs := passingPreflightRegistries()
	regs.ReloadWorkflow = func() error { return nil }
	regs.ConfigFunc = s.wm.Config
	agent := &mockAgentAdapter{startSessionFn: func(_ context.Context, params domain.StartSessionParams) (domain.Session, error) {
		s.resumes <- params.ResumeSessionID
		return domain.Session{ID: "sess-next"}, nil
	}}
	s.orch = NewOrchestrator(OrchestratorParams{
		State: state, Logger: discardLogger(), TrackerAdapter: s.board, Router: route.NewRouter(s.board, nil, nil, nil),
		AgentAdapter: agent, WorkflowManager: s.wm, Store: s.store, PreflightParams: regs,
	})
	s.Cleanup(state.WorkerWg.Wait)
}

// restart replaces the orchestrator with one that knows only what is stored.
func (s *questionScene) restart() {
	s.Helper()
	parked, err := s.store.ListParkedIssues(s.Context())
	if err != nil {
		s.Fatal(err)
	}
	state := NewState(1000, 10, 0, nil, AgentTotals{})
	PopulateParked(state, parked, discardLogger())
	s.start(state)
}

func (s *questionScene) exitBlocked(statement string) {
	entry := s.orch.state.Running[boardIssueID]
	entry.SessionID = "sess-1"
	entry.AgentKind = s.wm.config.Agent.Kind
	s.orch.handleWorkerExit(s.Context(), WorkerResult{
		IssueID: boardIssueID, Identifier: "PROJ-1", ExitKind: WorkerExitNormal, AgentAdapter: "mock", SessionID: "sess-1",
		SoftStop: true, SoftStopReason: "blocked", SoftStopStatement: workspace.StatusStatement{Text: statement},
	})
	s.orch.state.TrackerOpsWg.Wait()
}

func (s *questionScene) tick() {
	s.orch.handleTick(s.Context())
	s.orch.state.TrackerOpsWg.Wait()
}

var askWillian = config.QuestionsConfig{Expert: "Willian", State: "Blocked"}

func TestQuestionReachesExpertAndAnswerResumesSession(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, askWillian)
	s.exitBlocked("Is VAT included?")
	s.board.want(t, "after the question", "Blocked", 1)
	if got := s.board.comments[0].Body; got != "@Willian\nIs VAT included?" {
		t.Errorf("question = %q", got)
	}
	if len(s.board.labels) != 0 {
		t.Errorf("labels = %v, want none", s.board.labels)
	}

	s.tick()
	s.board.say("someone-else", "I would like to know too")
	s.restart()
	s.tick()
	s.board.want(t, "without the expert's answer", "Blocked", 2)

	s.board.say("expert-id", "Yes, it is")
	s.tick()
	s.board.want(t, "after the answer", "To Do", 3)
	s.tick()
	if got := waittest.Receive(t, s.resumes, "session start"); got != "sess-1" {
		t.Errorf("resumed session = %q, want sess-1", got)
	}
}

func TestQuestionIsPostedOnce(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, askWillian)
	s.board.moveErr = errors.New("tracker is down")
	s.exitBlocked("Is VAT included?")
	s.board.want(t, "with the move failing", "To Do", 1)

	// The comment was sent but its identity was not stored.
	record, _, err := s.store.IssueQuestion(t.Context(), boardIssueID)
	if err != nil {
		t.Fatal(err)
	}
	record.CommentID = ""
	if err := s.store.RecordIssueQuestion(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	s.restart()
	s.board.moveErr = nil
	s.tick()
	s.board.want(t, "after a restart", "Blocked", 1)
}

func TestBlockedIssueMovedByHandIsLeftAlone(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, askWillian)
	s.exitBlocked("Is VAT included?")
	s.tick()
	s.board.say("expert-id", "Yes")
	s.board.state = "Canceled"
	s.tick()
	s.board.want(t, "after a person moved it", "Canceled", 2)
}

func TestIssueMovedByHandWhileAskingIsLeftAlone(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, askWillian)
	s.board.asked = func() {
		s.board.mu.Lock()
		defer s.board.mu.Unlock()
		s.board.state = "Canceled"
	}
	s.exitBlocked("Is VAT included?")
	s.board.want(t, "after a person moved it", "Canceled", 1)
	s.tick()
	s.board.want(t, "on the next poll", "Canceled", 1)
}

func TestBlockedRunWithoutQuestionKeepsParkingLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		questions config.QuestionsConfig
		statement string
	}{
		{"setting off", config.QuestionsConfig{}, "Is VAT included?"},
		{"no statement", askWillian, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newQuestionScene(t, tt.questions)
			s.exitBlocked(tt.statement)
			s.board.want(t, "after the exit", "To Do", 0)
			if !slices.Equal(s.board.labels, []string{"needs-human"}) {
				t.Errorf("labels = %v, want needs-human", s.board.labels)
			}
		})
	}
}
