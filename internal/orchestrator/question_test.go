package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/notify/route"
	"github.com/sortie-ai/sortie/internal/storage"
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

func (b *boardTracker) CommentIssue(_ context.Context, _, text string) (string, error) {
	return b.say("sortie-id", text), nil
}

func (b *boardTracker) CommentMentioning(_ context.Context, _ string, user domain.TrackerUser, text string) (string, error) {
	id := b.say("sortie-id", "@"+user.Name+"\n"+text)
	if b.asked != nil {
		b.asked()
	}
	return id, nil
}

func (b *boardTracker) say(authorID, body string, mentions ...string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := "c-" + strconv.Itoa(len(b.comments)+1)
	b.comments = append(b.comments, domain.Comment{
		ID: id, AuthorID: authorID, AuthorKind: domain.CommentAuthorPerson, Body: body, Mentions: mentions, CreatedAt: "2026-12-23T20:00:00Z",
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
	prompts chan string // the last prompt of each run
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
		prompts: make(chan string, 1),
	}
	s.wm.config.Tracker.Kind, s.wm.config.Tracker.APIKey = "mock", "key"
	s.wm.config.Agent.MaxTurns, s.wm.config.Agent.MaxConcurrentAgents = 1, 1
	s.wm.config.Questions = questions
	s.wm.config.CommentFeed = config.CommentFeedConfig{Enabled: true, Authors: config.CommentFeedAuthorsMembers}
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
	}, runTurnFn: func(_ context.Context, session domain.Session, params domain.RunTurnParams) (domain.TurnResult, error) {
		s.prompts <- params.Prompt
		return domain.TurnResult{SessionID: session.ID, ExitReason: domain.EventTurnCompleted}, nil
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
	s.exitWith("blocked", statement)
}

func (s *questionScene) exitWith(status, statement string) {
	entry := s.orch.state.Running[boardIssueID]
	entry.SessionID = "sess-1"
	entry.AgentKind = s.wm.config.Agent.Kind
	s.orch.handleWorkerExit(s.Context(), WorkerResult{
		IssueID: boardIssueID, Identifier: "PROJ-1", ExitKind: WorkerExitNormal, AgentAdapter: "mock", SessionID: "sess-1",
		SoftStop: true, SoftStopReason: status, SoftStopStatement: workspace.StatusStatement{Text: statement},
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

func TestForwardedQuestionWaitsForWhomItWasForwardedTo(t *testing.T) {
	t.Parallel()

	type comment struct {
		author   string
		mentions []string
	}
	forward := comment{"expert-id", []string{"client-id"}}
	tests := []struct {
		name     string
		comments []comment
		answered bool
	}{
		{"forwarded", []comment{forward}, false},
		{"answered by whom it was forwarded to", []comment{forward, {"client-id", nil}}, true},
		{"answered to whoever asked", []comment{forward, {"client-id", []string{"sortie-id"}}}, true},
		{"forwarded twice", []comment{forward, {"client-id", []string{"lawyer-id"}}}, false},
		{"answered by the second", []comment{forward, {"client-id", []string{"lawyer-id"}}, {"lawyer-id", nil}}, true},
		{"answered by the expert after all", []comment{forward, {"expert-id", nil}}, true},
		{"comment by someone else", []comment{forward, {"other-id", nil}}, false},
		{"reminder to whom it was forwarded to", []comment{forward, forward}, false},
		{"answered to whoever forwarded it", []comment{forward, {"client-id", []string{"expert-id"}}}, true},
		{"answer that also tells someone else", []comment{{"expert-id", []string{"client-id", "sortie-id"}}}, true},
		{"comment before it was forwarded", []comment{{"client-id", nil}, forward}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := newQuestionScene(t, askWillian)
			s.exitBlocked("Is VAT included?")
			for _, c := range tt.comments {
				s.board.say(c.author, "text", c.mentions...)
			}
			s.tick()
			state := "Blocked"
			if tt.answered {
				state = "To Do"
			}
			s.board.want(t, "after the comments", state, 1+len(tt.comments))
		})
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

// What an agent left undone is for whoever looks after Sortie, however
// questions are routed.
func TestIncompleteRunAsksNobody(t *testing.T) {
	t.Parallel()

	for _, questions := range []config.QuestionsConfig{askWillian, reviewFirst, sendDirect, ownerOnly} {
		s := newQuestionScene(t, questions)
		s.exitWith("incomplete", "business\nThe export is missing.")
		s.tick()
		s.board.want(t, questions.Mode+": after the exit", "To Do", 0)
		if !slices.Equal(s.board.labels, []string{"needs-human"}) {
			t.Errorf("%q: labels = %v, want needs-human", questions.Mode, s.board.labels)
		}
		if waiting, err := s.orch.waitingQuestions(t.Context()); err != nil || len(waiting) != 0 {
			t.Errorf("%q: waiting questions = %v, %v", questions.Mode, waiting, err)
		}
	}
}

var (
	reviewFirst = config.QuestionsConfig{Mode: config.QuestionsReview, Expert: "Willian", State: "Blocked"}
	sendDirect  = config.QuestionsConfig{Mode: config.QuestionsDirect, Expert: "Willian", State: "Blocked"}
	ownerOnly   = config.QuestionsConfig{Mode: config.QuestionsOwner, State: "Blocked"}
)

func (s *questionScene) waiting(stage, text string) WaitingQuestion {
	s.Helper()
	waiting, err := s.orch.waitingQuestions(s.Context())
	if err != nil || len(waiting) != 1 || waiting[0].Stage != stage || waiting[0].Text != text || waiting[0].Identifier != "PROJ-1" {
		s.Fatalf("waiting = %+v, %v, want %q at stage %q", waiting, err, text, stage)
	}
	return waiting[0]
}

func (s *questionScene) resolve(q WaitingQuestion, action QuestionAction, text string, want QuestionStatus) {
	s.Helper()
	if got := s.orch.resolveQuestion(s.Context(), q.Identifier, q.AskedAt, action, text); got != want {
		s.Fatalf("%s = %v, want %v", action, got, want)
	}
	s.orch.state.TrackerOpsWg.Wait()
}

// wantResumed runs the agent again and checks that it is told text.
func (s *questionScene) wantResumed(text string) {
	s.Helper()
	s.tick()
	if got := waittest.Receive(s.T, s.resumes, "session start"); got != "sess-1" {
		s.Errorf("resumed session = %q, want sess-1", got)
	}
	if got := waittest.Receive(s.T, s.prompts, "prompt"); !strings.Contains(got, text) {
		s.Errorf("prompt = %q, want it to carry %q", got, text)
	}
}

func TestQuestionStartsWhereItsKindAndTheModeSay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		questions config.QuestionsConfig
		statement string
		stage     string
		text      string
		comment   string // empty when nothing may be posted
	}{
		{"review, business", reviewFirst, "business\nIs VAT included?", storage.QuestionForApproval, "Is VAT included?", ""},
		{"review, technical", reviewFirst, "technical\nWhich index?", storage.QuestionForOwner, "Which index?", ""},
		{"review, unclassified", reviewFirst, "Is VAT included?", storage.QuestionForOwner, "Is VAT included?", ""},
		{"review, doubtful kind", reviewFirst, "business or technical\nWhich?", storage.QuestionForOwner, "business or technical\nWhich?", ""},
		{"direct, business", sendDirect, " Business \r\nIs VAT included?\n", storage.QuestionForExpert, "Is VAT included?", "@Willian\nIs VAT included?"},
		{"direct, technical", sendDirect, "technical\nWhich index?", storage.QuestionForOwner, "Which index?", ""},
		{"direct, unclassified", sendDirect, "Which index?", storage.QuestionForOwner, "Which index?", ""},
		{"owner, technical", ownerOnly, "technical\nWhich index?", storage.QuestionForExpert, "Which index?", "Which index?"},
		{"owner with a name", config.QuestionsConfig{Mode: config.QuestionsOwner, Expert: "Willian", State: "Blocked"}, "Which index?", storage.QuestionForExpert, "Which index?", "@Willian\nWhich index?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newQuestionScene(t, tt.questions)
			s.exitBlocked(tt.statement)
			s.restart()
			s.tick()
			s.waiting(tt.stage, tt.text)
			want, state := 0, "To Do"
			if tt.comment != "" {
				want, state = 1, "Blocked"
			}
			s.board.want(t, "with the question open", state, want)
			if want == 1 && s.board.comments[0].Body != tt.comment {
				t.Errorf("comment = %q, want %q", s.board.comments[0].Body, tt.comment)
			}
			if len(s.board.labels) != 0 {
				t.Errorf("labels = %v, want none", s.board.labels)
			}
		})
	}
}

func TestKindWithoutQuestionKeepsParkingLabel(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("business\n")
	s.board.want(t, "after the exit", "To Do", 0)
	if !slices.Equal(s.board.labels, []string{"needs-human"}) {
		t.Errorf("labels = %v, want needs-human", s.board.labels)
	}
}

func TestApprovedQuestionReachesExpert(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, edited, comment, told string }{
		{"as written", "", "@Willian\nIs VAT included?", "Yes, it is"},
		{"edited", "Do prices include VAT?", "@Willian\nDo prices include VAT?", "Do prices include VAT?"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newQuestionScene(t, reviewFirst)
			s.exitBlocked("business\nIs VAT included?")
			s.tick()
			held := s.waiting(storage.QuestionForApproval, "Is VAT included?")
			s.board.want(t, "before the approval", "To Do", 0)

			s.resolve(held, QuestionApprove, tt.edited, QuestionDone)
			s.board.want(t, "after the approval", "Blocked", 1)
			if got := s.board.comments[0].Body; got != tt.comment {
				t.Errorf("question = %q, want %q", got, tt.comment)
			}
			s.resolve(held, QuestionApprove, "", QuestionNotFound)

			s.board.say("expert-id", "Yes, it is")
			s.tick()
			s.board.want(t, "after the expert's answer", "To Do", 2)
			s.wantResumed(tt.told)
		})
	}
}

func TestOwnerAnswersInsteadOfTheExpert(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, statement, stage string
		action                 QuestionAction
	}{
		{"technical", "technical\nWhich index?", storage.QuestionForOwner, QuestionAnswer},
		{"business", "business\nWhich index?", storage.QuestionForApproval, QuestionAnswer},
		{"rejected", "business\nWhich index?", storage.QuestionForApproval, QuestionReject},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newQuestionScene(t, reviewFirst)
			s.exitBlocked(tt.statement)
			s.tick()
			question := s.waiting(tt.stage, "Which index?")
			s.resolve(question, tt.action, "  ", QuestionInvalid)
			s.resolve(question, tt.action, "Use a partial one", QuestionDone)
			s.board.want(t, "after the owner's answer", "To Do", 0)
			if waiting, err := s.orch.waitingQuestions(t.Context()); err != nil || len(waiting) != 0 {
				t.Errorf("waiting = %+v, %v, want none", waiting, err)
			}
			s.restart() // the answer is kept
			s.wantResumed("Use a partial one")
		})
	}
}

func TestOwnerAnswersBeforeTheIssueIsSeenWaiting(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("technical\nWhich index?")
	s.resolve(s.waiting(storage.QuestionForOwner, "Which index?"), QuestionAnswer, "Use a partial one", QuestionDone)
	s.tick()
	s.board.want(t, "on the next poll", "To Do", 0)
	s.wantResumed("Use a partial one")
}

func TestTechnicalQuestionCannotBeSentToTheExpert(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("technical\nWhich index?")
	s.tick()
	question := s.waiting(storage.QuestionForOwner, "Which index?")
	s.resolve(question, QuestionApprove, "", QuestionNotFound)
	s.resolve(question, "shrug", "x", QuestionInvalid)
	question.AskedAt = question.AskedAt.Add(-time.Hour)
	s.resolve(question, QuestionAnswer, "for an older question", QuestionNotFound)
	s.board.want(t, "after the refusals", "To Do", 0)
}

func TestAnyPersonAnswersWhenNobodyIsNamed(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, ownerOnly)
	s.exitBlocked("Which index?")
	s.tick()
	s.board.want(t, "without an answer", "Blocked", 1)
	s.board.say("owner-id", "The partial one")
	s.tick()
	s.board.want(t, "after the answer", "To Do", 2)
}

func TestQuestionOfAnIssueMovedByHandNoLongerWaits(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("business\nIs VAT included?")
	s.tick()
	question := s.waiting(storage.QuestionForApproval, "Is VAT included?")
	s.board.state = "Canceled"
	s.tick()
	if waiting, err := s.orch.waitingQuestions(t.Context()); err != nil || len(waiting) != 0 {
		t.Errorf("waiting = %+v, %v, want none", waiting, err)
	}
	s.resolve(question, QuestionApprove, "", QuestionNotFound)
	s.board.want(t, "after a person moved it", "Canceled", 0)
}

func TestQuestionOpenBeforeAModeWasChosenIsKept(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, askWillian)
	s.exitBlocked("Is VAT included?")
	s.wm.config.Questions = reviewFirst
	s.restart()
	s.tick()
	s.waiting(storage.QuestionForExpert, "Is VAT included?")
	s.board.say("expert-id", "Yes")
	s.tick()
	s.board.want(t, "after the answer", "To Do", 2)
}

// A held question keeps the issue where it was, without starting its agent,
// however many polls and restarts go by.
func TestHeldQuestionKeepsTheIssueInItsState(t *testing.T) {
	t.Parallel()

	for _, statement := range []string{"business\nIs VAT included?", "technical\nIs VAT included?"} {
		s := newQuestionScene(t, reviewFirst)
		s.board.moveErr = errors.New("nothing may move")
		s.exitBlocked(statement)
		for range 2 {
			s.tick()
			s.restart()
			s.tick()
		}
		s.board.want(t, "while it is held", "To Do", 0)
		if len(s.orch.state.Running) != 0 || s.orch.state.Parked[boardIssueID] == nil {
			t.Errorf("%q: running = %d, parked = %v, want a parked issue", statement, len(s.orch.state.Running), s.orch.state.Parked[boardIssueID])
		}
	}
}

func TestApprovedQuestionIsPostedBeforeTheIssueMoves(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("business\nIs VAT included?")
	s.board.asked = func() { s.board.want(t, "when the question is posted", "To Do", 1) }
	s.board.moveErr = errors.New("tracker is down")
	s.resolve(s.waiting(storage.QuestionForApproval, "Is VAT included?"), QuestionApprove, "", QuestionDone)
	s.board.want(t, "with the move failing", "To Do", 1)
	s.waiting(storage.QuestionForExpert, "Is VAT included?")

	s.board.moveErr = nil
	s.restart()
	s.tick()
	s.board.want(t, "on the next poll", "Blocked", 1)
}

func TestApprovedQuestionOfAnIssueMovedByHandIsNotPosted(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("business\nIs VAT included?")
	s.board.state = "Canceled" // and no poll has seen it
	s.resolve(s.waiting(storage.QuestionForApproval, "Is VAT included?"), QuestionApprove, "", QuestionDone)
	s.tick()
	s.board.want(t, "after the approval", "Canceled", 0)
}

// The answer is stored first, so a stop before the release does not lose it.
func TestAnswerStoredBeforeAStopReleasesTheIssue(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("technical\nWhich index?")
	s.orch.questionPass.Lock() // a pass still runs, so the release waits
	s.resolve(s.waiting(storage.QuestionForOwner, "Which index?"), QuestionAnswer, "Use a partial one", QuestionDone)
	if s.orch.state.Parked[boardIssueID] == nil {
		t.Fatal("the issue was released during a pass")
	}
	s.restart()
	s.wantResumed("Use a partial one")
}

// leaveAsBefore puts the issue where versions that moved it with its question
// still held left it.
func (s *questionScene) leaveAsBefore() {
	s.Helper()
	unparkIssue(s.Context(), s.orch.state, boardIssueID, unparkTriggerStateChanged, s.store, discardLogger())
	s.board.state = "Blocked"
	s.restart()
}

func TestHeldQuestionInTheWaitingStateGoesBack(t *testing.T) {
	t.Parallel()

	t.Run("left there by an earlier version", func(t *testing.T) {
		t.Parallel()
		s := newQuestionScene(t, reviewFirst)
		s.exitBlocked("business\nIs VAT included?")
		s.leaveAsBefore()
		for range 4 {
			s.tick()
		}
		s.board.want(t, "after some polls", "To Do", 0)
		if len(s.orch.state.Running) != 0 {
			t.Fatal("the agent started without an answer")
		}
		s.resolve(s.waiting(storage.QuestionForApproval, "Is VAT included?"), QuestionAnswer, "Yes, it is", QuestionDone)
		s.wantResumed("Yes, it is")
	})
	t.Run("the tracker refuses", func(t *testing.T) {
		t.Parallel()
		s := newQuestionScene(t, reviewFirst)
		s.exitBlocked("business\nIs VAT included?")
		s.leaveAsBefore()
		s.board.moveErr = errors.New("tracker is down")
		for range 4 {
			s.tick()
		}
		s.restart()
		s.tick()
		question := s.waiting(storage.QuestionForApproval, "Is VAT included?")
		s.board.moveErr = nil
		s.resolve(question, QuestionApprove, "", QuestionDone)
		s.tick()
		s.board.want(t, "after the approval", "Blocked", 1)
		s.board.say("expert-id", "Yes, it is")
		s.tick()
		s.board.want(t, "after the expert's answer", "To Do", 2)
		s.wantResumed("Yes, it is")
	})
	t.Run("answered before a poll", func(t *testing.T) {
		t.Parallel()
		s := newQuestionScene(t, reviewFirst)
		s.exitBlocked("technical\nWhich index?")
		s.leaveAsBefore()
		s.resolve(s.waiting(storage.QuestionForOwner, "Which index?"), QuestionAnswer, "Use a partial one", QuestionDone)
		s.board.want(t, "after the answer", "To Do", 0)
		s.wantResumed("Use a partial one")
	})
}

func TestApprovalBeforeAPollOfAnIssueLeftInTheWaitingState(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("business\nIs VAT included?")
	s.leaveAsBefore()
	s.resolve(s.waiting(storage.QuestionForApproval, "Is VAT included?"), QuestionApprove, "", QuestionDone)
	s.tick()
	s.board.want(t, "after the approval", "Blocked", 1)
	s.board.say("expert-id", "Yes, it is")
	s.tick()
	s.board.want(t, "after the expert's answer", "To Do", 2)
	s.wantResumed("Yes, it is")
}

func TestHeldIssueGoesBackOnceTheTrackerRecovers(t *testing.T) {
	t.Parallel()

	s := newQuestionScene(t, reviewFirst)
	s.exitBlocked("business\nIs VAT included?")
	s.leaveAsBefore()
	s.board.moveErr = errors.New("tracker is down")
	for range 3 {
		s.tick()
	}
	s.board.want(t, "while the tracker refuses", "Blocked", 0)
	s.board.moveErr = nil
	for range 2 {
		s.tick()
	}
	s.board.want(t, "after it recovers", "To Do", 0)
	if len(s.orch.state.Running) != 0 || s.orch.state.Parked[boardIssueID] == nil {
		t.Errorf("running = %d, parked = %v, want a parked issue", len(s.orch.state.Running), s.orch.state.Parked[boardIssueID])
	}
}

func TestHeldIssueMovedByHand(t *testing.T) {
	t.Parallel()

	t.Run("to a finished state", func(t *testing.T) {
		t.Parallel()
		s := newQuestionScene(t, reviewFirst)
		s.exitBlocked("business\nIs VAT included?")
		s.board.state = "Canceled"
		for range 2 {
			s.tick()
		}
		s.board.want(t, "after some polls", "Canceled", 0)
		if len(s.orch.state.Running) != 0 {
			t.Error("the agent started for a finished issue")
		}
	})
	t.Run("into the waiting state and back", func(t *testing.T) {
		t.Parallel()
		s := newQuestionScene(t, reviewFirst)
		s.exitBlocked("technical\nWhich index?")
		s.board.state = "Blocked"
		s.tick()
		s.board.want(t, "after a poll", "To Do", 0)
		s.resolve(s.waiting(storage.QuestionForOwner, "Which index?"), QuestionAnswer, "Use a partial one", QuestionDone)
		s.wantResumed("Use a partial one")
	})
}
