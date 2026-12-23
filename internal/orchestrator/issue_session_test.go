package orchestrator

import (
	"context"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/notify/route"
	"github.com/sortie-ai/sortie/internal/storage"
	"github.com/sortie-ai/sortie/internal/waittest"
)

// TestHandleTickResumesIssueSession covers an issue a poll tick dispatches
// again, after a crash or after a person sent it back for rework: the run
// continues the recorded session only when the setting is on and the agent
// kind and template that created it are the ones in force.
func TestHandleTickResumesIssueSession(t *testing.T) {
	t.Parallel()

	const issueID = "RESUME-1"
	kind := defaultWorkerConfig("").Agent.Kind
	tests := []struct {
		name       string
		enabled    bool
		recorded   *storage.IssueSession
		wantResume string
	}{
		{name: "same selection", enabled: true, recorded: &storage.IssueSession{SessionID: "sess-1", AgentKind: kind}, wantResume: "sess-1"},
		{name: "off", recorded: &storage.IssueSession{SessionID: "sess-1", AgentKind: kind}},
		{name: "other agent kind", enabled: true, recorded: &storage.IssueSession{SessionID: "sess-1", AgentKind: "other"}},
		{name: "other template", enabled: true, recorded: &storage.IssueSession{SessionID: "sess-1", AgentKind: kind, TemplateID: "review.md"}},
		{name: "no record", enabled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			store := openParkStore(t)
			if tt.recorded != nil {
				tt.recorded.IssueID = issueID
				if err := store.RecordIssueSession(ctx, *tt.recorded); err != nil {
					t.Fatalf("RecordIssueSession: %v", err)
				}
			}

			wm := &stubWorkflowManager{config: defaultWorkerConfig(t.TempDir()), template: mustParseTemplate(t, "work")}
			wm.config.Tracker.Kind, wm.config.Tracker.APIKey = "mock", "key"
			wm.config.Agent.MaxTurns, wm.config.Agent.MaxConcurrentAgents = 1, 1
			wm.config.Agent.ResumeSessions = tt.enabled
			tracker := &candidateTrackerAdapter{
				mockTrackerAdapter: &mockTrackerAdapter{},
				fetchCandidatesFn: func(context.Context) ([]domain.Issue, error) {
					return []domain.Issue{{ID: issueID, Identifier: "PROJ-1", Title: "t", State: "To Do"}}, nil
				},
			}
			resumes := make(chan string, 1)
			agent := &mockAgentAdapter{
				startSessionFn: func(_ context.Context, params domain.StartSessionParams) (domain.Session, error) {
					resumes <- params.ResumeSessionID
					return domain.Session{ID: "sess-new"}, nil
				},
			}
			regs := passingPreflightRegistries()
			regs.ReloadWorkflow = func() error { return nil }
			regs.ConfigFunc = wm.Config
			state := NewState(1000, 10, 0, nil, AgentTotals{})
			NewOrchestrator(OrchestratorParams{
				State: state, Logger: discardLogger(), TrackerAdapter: tracker, Router: route.NewRouter(tracker, nil, nil, nil),
				AgentAdapter: agent, WorkflowManager: wm, Store: store, PreflightParams: regs,
			}).handleTick(ctx)
			t.Cleanup(state.WorkerWg.Wait)

			if got := waittest.Receive(t, resumes, "session start"); got != tt.wantResume {
				t.Errorf("ResumeSessionID = %q, want %q", got, tt.wantResume)
			}
		})
	}
}

// TestApplyAgentEventRecordsIssueSession checks that a session is stored as
// soon as the runtime reports it, so a crash right after loses nothing.
func TestApplyAgentEventRecordsIssueSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		enabled      bool
		reactionKind string
		want         bool
	}{
		{name: "work run", enabled: true, want: true},
		{name: "off"},
		{name: "read-only review", enabled: true, reactionKind: ReactionKindLabelReview},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			store := openParkStore(t)
			wm := &stubWorkflowManager{config: defaultWorkerConfig(t.TempDir()), template: mustParseTemplate(t, "work")}
			wm.config.Agent.ResumeSessions = tt.enabled
			state := NewState(1000, 10, 0, nil, AgentTotals{})
			state.Running["1"] = &RunningEntry{AgentKind: "mock", TemplateID: "fix.md", ReactionKind: tt.reactionKind}
			tracker := &mockTrackerAdapter{}
			o := NewOrchestrator(OrchestratorParams{
				State: state, Logger: discardLogger(), TrackerAdapter: tracker, Router: route.NewRouter(tracker, nil, nil, nil),
				AgentAdapter: &mockAgentAdapter{}, WorkflowManager: wm, Store: store,
			})

			o.applyAgentEvent(ctx, agentEventMsg{IssueID: "1", Event: domain.AgentEvent{Type: domain.EventSessionStarted, SessionID: "sess-1"}}, false)

			got, found, err := store.IssueSession(ctx, "1")
			if err != nil {
				t.Fatalf("IssueSession: %v", err)
			}
			got.UpdatedAt = ""
			want := storage.IssueSession{}
			if tt.want {
				want = storage.IssueSession{IssueID: "1", SessionID: "sess-1", AgentKind: "mock", TemplateID: "fix.md"}
			}
			if found != tt.want || got != want {
				t.Errorf("recorded session = %+v, %v, want %+v, %v", got, found, want, tt.want)
			}
		})
	}
}
