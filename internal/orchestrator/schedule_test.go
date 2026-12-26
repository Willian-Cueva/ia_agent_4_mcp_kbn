package orchestrator

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/notify/route"
	"github.com/sortie-ai/sortie/internal/prompt"
	"github.com/sortie-ai/sortie/internal/publish"
	"github.com/sortie-ai/sortie/internal/waittest"
)

// closedScheduleFixture builds a Mon-Fri 08:00-18:00 UTC schedule and a
// Saturday-noon instant at which it is closed.
func closedScheduleFixture(t *testing.T) (*config.Schedule, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) // Saturday
	sc, err := config.ParseSchedule(map[string]any{
		"days": []any{"mon", "tue", "wed", "thu", "fri"},
		"from": "08:00", "to": "18:00", "timezone": "UTC",
	})
	if err != nil {
		t.Fatalf("ParseSchedule: %v", err)
	}
	if sc.Open(now) {
		t.Fatal("fixture schedule must be closed at now")
	}
	return sc, now
}

func scheduleTickOrchestrator(t *testing.T, sc *config.Schedule, now time.Time, candidates []domain.Issue, store *stubStore) (*Orchestrator, *State, *candidateTrackerAdapter, *mockTrackerAdapter, *bytes.Buffer) {
	t.Helper()
	cfg := config.ServiceConfig{
		Tracker: config.TrackerConfig{
			Kind:           "mock",
			APIKey:         "key",
			ActiveStates:   []string{"To Do"},
			TerminalStates: []string{"Done"},
		},
		Polling:  config.PollingConfig{IntervalMS: 60000},
		Agent:    config.AgentConfig{Kind: "mock", MaxConcurrentAgents: 10},
		Schedule: sc,
	}
	tmpl, err := prompt.Parse("work on {{ .issue.identifier }}", "test", 0)
	if err != nil {
		t.Fatalf("prompt.Parse: %v", err)
	}
	wm := &stubWorkflowManager{config: cfg, template: tmpl}
	mt := &mockTrackerAdapter{}
	tracker := &candidateTrackerAdapter{
		mockTrackerAdapter: mt,
		fetchCandidatesFn:  func(_ context.Context) ([]domain.Issue, error) { return candidates, nil },
	}
	state := NewState(60000, 10, 0, nil, AgentTotals{})
	var logBuf bytes.Buffer
	regs := passingPreflightRegistries()
	regs.ReloadWorkflow = func() error { return nil }
	regs.ConfigFunc = wm.Config
	o := NewOrchestrator(OrchestratorParams{
		State:           state,
		Logger:          slog.New(slog.NewTextHandler(&logBuf, nil)),
		TrackerAdapter:  tracker,
		Router:          route.NewRouter(tracker, nil, nil, nil),
		AgentAdapter:    &mockAgentAdapter{},
		WorkflowManager: wm,
		Store:           store,
		PreflightParams: regs,
	})
	o.scheduleNow = func() time.Time { return now }
	return o, state, tracker, mt, &logBuf
}

func trackerWrites(mt *mockTrackerAdapter) (transitions, comments int) {
	mt.commentMu.Lock()
	defer mt.commentMu.Unlock()
	return len(mt.transitionCalls), len(mt.commentCalls)
}

func TestScheduleClosedTickDispatchesNothingAndWritesNothing(t *testing.T) {
	t.Parallel()

	sc, now := closedScheduleFixture(t)
	issue := domain.Issue{ID: "iss-1", Identifier: "TEST-1", Title: "title", State: "To Do"}
	o, state, _, mt, _ := scheduleTickOrchestrator(t, sc, now, []domain.Issue{issue}, &stubStore{})

	o.handleTick(context.Background())

	if _, running := state.Running[issue.ID]; running {
		t.Error("issue running while the schedule is closed, want no dispatch")
	}
	if _, claimed := state.Claimed[issue.ID]; claimed {
		t.Error("issue claimed while the schedule is closed, want unclaimed")
	}
	if transitions, comments := trackerWrites(mt); transitions != 0 || comments != 0 {
		t.Errorf("tracker writes = %d transitions, %d comments; want none", transitions, comments)
	}
}

func TestScheduleOpenTickDispatches(t *testing.T) {
	t.Parallel()

	sc, _ := closedScheduleFixture(t)
	openNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC) // Monday
	issue := domain.Issue{ID: "iss-1", Identifier: "TEST-1", Title: "title", State: "To Do"}
	o, state, _, _, _ := scheduleTickOrchestrator(t, sc, openNow, []domain.Issue{issue}, &stubStore{})

	o.handleTick(context.Background())

	if _, running := state.Running[issue.ID]; !running {
		t.Error("issue not running while the schedule is open, want dispatch")
	}
	state.WorkerWg.Wait()
}

func TestScheduleAbsentTickDispatches(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	issue := domain.Issue{ID: "iss-1", Identifier: "TEST-1", Title: "title", State: "To Do"}
	o, state, _, _, _ := scheduleTickOrchestrator(t, nil, now, []domain.Issue{issue}, &stubStore{})

	o.handleTick(context.Background())

	if _, running := state.Running[issue.ID]; !running {
		t.Error("issue not running without a schedule block, want dispatch")
	}
	state.WorkerWg.Wait()
}

func TestScheduleClosedTickLogsTransitionOnce(t *testing.T) {
	t.Parallel()

	sc, now := closedScheduleFixture(t)
	issue := domain.Issue{ID: "iss-1", Identifier: "TEST-1", Title: "title", State: "To Do"}
	o, _, _, _, logBuf := scheduleTickOrchestrator(t, sc, now, []domain.Issue{issue}, &stubStore{})

	o.handleTick(context.Background())
	o.handleTick(context.Background())

	if got := strings.Count(logBuf.String(), "schedule closed"); got != 1 {
		t.Errorf("schedule closed records = %d, want 1; log:\n%s", got, logBuf.String())
	}
}

func TestScheduleOnceIgnoresTheSchedule(t *testing.T) {
	t.Parallel()

	sc, now := closedScheduleFixture(t)
	issue := domain.Issue{ID: "iss-1", Identifier: "TEST-1", Title: "title", State: "To Do"}
	o, state, _, _, _ := scheduleTickOrchestrator(t, sc, now, []domain.Issue{issue}, &stubStore{})
	o.once = newOnceState()

	o.handleTick(context.Background())

	if _, running := state.Running[issue.ID]; !running {
		t.Error("once issue not running while the schedule is closed, want dispatch")
	}
	state.WorkerWg.Wait()
}

func TestScheduleRetryStillRunsWhileClosed(t *testing.T) {
	t.Parallel()

	sc, _ := closedScheduleFixture(t)
	id := "ISS-1"
	state := retryState(t, id, id, 2)
	store := &mockRetryStore{}
	tracker := &mockRetryTracker{fetchedIssue: candidateIssue(id, id, "To Do")}
	params := defaultRetryParams(t, store, tracker)
	params.Dispatch = config.DispatchConfig{}
	// A closed schedule must not gate the retry lane: HandleRetryTimer
	// carries no schedule field, so dispatch proves the lane is free.
	_ = sc

	ran := make(chan struct{}, 1)
	params.MakeWorkerFn = func(_, _, _, _, _ string, _ domain.AgentAdapter, _ AttemptSettings) WorkerFunc {
		return func(_ context.Context, _ domain.Issue, _ *int) { ran <- struct{}{} }
	}
	HandleRetryTimer(state, id, params)
	waittest.Receive(t, ran, "retry worker")
}

func TestSchedulePublishFailureReturnStillRunsWhileClosed(t *testing.T) {
	t.Parallel()

	sc, now := closedScheduleFixture(t)
	issueID := pubFirst
	// The scene parks the issue for publishing, then a rejected publish
	// returns it to its agent session through settlePublishes and the
	// poll dispatch. While closed, that return must still dispatch.
	s := newPublishScene(t, issueID)
	s.wm.config.Schedule = sc
	s.orch.scheduleNow = func() time.Time { return now }
	s.publisher.ciErr = &publish.Rejection{Summary: "CI failed: build", Output: "the log"}

	s.finishWork(issueID)
	s.tick()
	s.tick()

	if got := waittest.Receive(t, s.resumes, "session start"); got != "sess-1" {
		t.Errorf("resumed session = %q, want sess-1 (the publish failure return must not wait for the schedule)", got)
	}
}
