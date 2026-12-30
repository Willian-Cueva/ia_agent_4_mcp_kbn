package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/notify/route"
	"github.com/sortie-ai/sortie/internal/publish"
	"github.com/sortie-ai/sortie/internal/storage"
	"github.com/sortie-ai/sortie/internal/storage/sqlite"
	"github.com/sortie-ai/sortie/internal/waittest"
	"github.com/sortie-ai/sortie/internal/workspace"
)

const (
	pubFirst  = "PUB-1"
	pubSecond = "PUB-2"
)

// pubBoard is a tracker with the states and labels of several issues.
type pubBoard struct {
	*mockTrackerAdapter
	mu     sync.Mutex
	states map[string]string
	labels map[string][]string
}

func (b *pubBoard) FetchCandidateIssues(context.Context) ([]domain.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var issues []domain.Issue
	for id, state := range b.states {
		if state == "To Do" || state == "In Progress" {
			issues = append(issues, domain.Issue{ID: id, Identifier: id, Title: "t", State: state, Labels: slices.Clone(b.labels[id])})
		}
	}
	return issues, nil
}

func (b *pubBoard) FetchIssueStatesByIDs(_ context.Context, ids []string) (map[string]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	states := make(map[string]string)
	for _, id := range ids {
		states[id] = b.states[id]
	}
	return states, nil
}

func (b *pubBoard) FetchIssueStatesAndLabelsByIDs(_ context.Context, ids []string) (map[string]domain.IssueStateAndLabels, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	reads := make(map[string]domain.IssueStateAndLabels)
	for _, id := range ids {
		reads[id] = domain.IssueStateAndLabels{State: b.states[id], Labels: slices.Clone(b.labels[id])}
	}
	return reads, nil
}

func (b *pubBoard) AddLabel(_ context.Context, id, label string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.labels[id] = append(b.labels[id], label)
	return nil
}

func (b *pubBoard) TransitionIssue(_ context.Context, id, target string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.states[id] = target
	return nil
}

func (b *pubBoard) state(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.states[id]
}

// fakePublisher answers from its fields; only the pass calls it, and tests
// change it between ticks.
type fakePublisher struct {
	board   *pubBoard
	pushErr error
	ciErr   error
	passed  bool
	noWork  bool
	second  bool // the work spans a second repository
	left    bool // the workspace holds work nobody published

	pushes []string // issue and the merge it was given as the last one
	nexts  []string // merges given to Next
	kept   []string
	stops  []string
}

func (p *fakePublisher) Push(_ context.Context, issue domain.Issue, last string) (string, error) {
	p.pushes = append(p.pushes, issue.ID+" "+last)
	switch {
	case p.pushErr != nil:
		return "", p.pushErr
	case p.noWork:
		return last, nil
	}
	return "merge-of-" + issue.ID, nil
}

func (p *fakePublisher) Unpublished(context.Context, domain.Issue) (bool, error) { return p.left, nil }

func (p *fakePublisher) Next(_ context.Context, _ domain.Issue, merge string) (string, error) {
	p.nexts = append(p.nexts, merge)
	if p.second && !strings.HasSuffix(merge, "+second") {
		p.passed = false // CI starts for the new merge
		return merge + "+second", nil
	}
	return merge, nil
}

func (p *fakePublisher) CheckCI(context.Context, string) (bool, error) { return p.passed, p.ciErr }

func (p *fakePublisher) Finish(ctx context.Context, issue domain.Issue, merge string) error {
	target := "In Review"
	if merge == "" {
		target = "Nothing To Do"
	}
	return p.board.TransitionIssue(ctx, issue.ID, target)
}

func (p *fakePublisher) Stop(_ context.Context, issue domain.Issue, _, reason string) (string, error) {
	p.stops = append(p.stops, issue.ID+": "+reason)
	return "stop-comment", nil
}

func (p *fakePublisher) KeepOutput(_ context.Context, _ domain.Issue, output string) error {
	p.kept = append(p.kept, output)
	return nil
}

type publishScene struct {
	*testing.T
	board     *pubBoard
	publisher *fakePublisher
	settings  AutomaticPublish
	store     *sqlite.Store
	wm        *stubWorkflowManager
	resumes   chan string
	prompts   chan string
	orch      *Orchestrator
}

// newPublishScene returns a scene in which an agent works on every issue.
func newPublishScene(t *testing.T, issueIDs ...string) *publishScene {
	t.Helper()
	board := &pubBoard{mockTrackerAdapter: &mockTrackerAdapter{}, states: map[string]string{}, labels: map[string][]string{}}
	publisher := &fakePublisher{board: board}
	s := &publishScene{
		T: t, board: board, publisher: publisher,
		settings: AutomaticPublish{Publisher: publisher, TargetState: "In Review", NoChangeState: "Nothing To Do", CITimeout: time.Hour, MaxAttempts: 2},
		store:    openParkStore(t),
		wm: &stubWorkflowManager{config: defaultWorkerConfig(t.TempDir()),
			template: mustParseTemplate(t, "{{ if .park }}{{ .park.reason }}: {{ .park.statement }}{{ else }}work{{ end }}")},
		resumes: make(chan string, 8),
		prompts: make(chan string, 8),
	}
	s.wm.config.Tracker.Kind, s.wm.config.Tracker.APIKey = "mock", "key"
	s.wm.config.Tracker.HandoffState = "In Review"
	s.wm.config.Agent.MaxTurns, s.wm.config.Agent.MaxConcurrentAgents = 1, 2
	state := NewState(1000, 2, 0, nil, AgentTotals{})
	for _, id := range issueIDs {
		board.states[id] = "To Do"
		for issueID, entry := range exitStateWithIssue(t, id, "To Do").Running {
			entry.Issue.ID = id
			state.Running[issueID], state.Claimed[issueID] = entry, struct{}{}
		}
	}
	s.start(state)
	return s
}

func (s *publishScene) start(state *State) {
	regs := passingPreflightRegistries()
	regs.ReloadWorkflow = func() error { return nil }
	regs.ConfigFunc = s.wm.Config
	agent := &mockAgentAdapter{
		startSessionFn: func(_ context.Context, params domain.StartSessionParams) (domain.Session, error) {
			s.resumes <- params.ResumeSessionID
			return domain.Session{ID: "sess-next"}, nil
		},
		runTurnFn: func(_ context.Context, _ domain.Session, params domain.RunTurnParams) (domain.TurnResult, error) {
			s.prompts <- params.Prompt
			return domain.TurnResult{ExitReason: domain.EventTurnCompleted}, nil
		},
	}
	s.orch = NewOrchestrator(OrchestratorParams{
		State: state, Logger: discardLogger(), TrackerAdapter: s.board, Router: route.NewRouter(s.board, nil, nil, nil),
		AgentAdapter: agent, WorkflowManager: s.wm, Store: s.store, PreflightParams: regs, Publish: s.settings,
	})
	s.Cleanup(state.WorkerWg.Wait)
}

// restart replaces the orchestrator with one that knows only what is stored.
func (s *publishScene) restart() {
	s.Helper()
	parked, err := s.store.ListParkedIssues(s.Context())
	if err != nil {
		s.Fatal(err)
	}
	state := NewState(1000, 2, 0, nil, AgentTotals{})
	PopulateParked(state, parked, discardLogger())
	s.start(state)
}

// restartRunning applies changed settings while an agent works on issueID.
func (s *publishScene) restartRunning(issueID string) {
	state := NewState(1000, 2, 0, nil, AgentTotals{})
	state.Running = exitStateWithIssue(s.T, issueID, "To Do").Running
	state.Claimed[issueID] = struct{}{}
	s.start(state)
}

func (s *publishScene) finishWork(issueID string) {
	s.finish(issueID, WorkerResult{})
}

// finishUnchanged ends a run that left its workspace as it found it.
func (s *publishScene) finishUnchanged(issueID string) {
	dir, baseline := handoffEvidenceGitWorkspace(s.T)
	s.finish(issueID, WorkerResult{WorkspacePath: dir, HandoffEvidenceBaseline: baseline})
}

func (s *publishScene) finish(issueID string, result WorkerResult) {
	entry := s.orch.state.Running[issueID]
	entry.SessionID = "sess-1"
	entry.AgentKind = s.wm.config.Agent.Kind
	result.IssueID, result.Identifier = issueID, issueID
	result.ExitKind, result.AgentAdapter, result.SessionID = WorkerExitNormal, "mock", "sess-1"
	s.orch.handleWorkerExit(s.Context(), result)
	s.orch.state.TrackerOpsWg.Wait()
}

func (s *publishScene) tick() {
	s.orch.handleTick(s.Context())
	s.orch.state.TrackerOpsWg.Wait()
}

// want checks the first issue's state and the reason it is parked for, "" for none.
func (s *publishScene) want(when, state, parked string) {
	s.Helper()
	reason := ""
	if entry := s.orch.state.Parked[pubFirst]; entry != nil {
		reason = entry.Reason
	}
	if got := s.board.state(pubFirst); got != state || reason != parked {
		s.Fatalf("%s: %s is in %q parked for %q, want %q parked for %q", when, pubFirst, got, reason, state, parked)
	}
}

func (s *publishScene) records() []storage.IssuePublish {
	s.Helper()
	records, err := s.store.ListIssuePublishes(s.Context())
	if err != nil {
		s.Fatal(err)
	}
	return records
}

func TestSecondRepositoryIsPushedAfterTheCIOfTheFirst(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.publisher.second = true
	s.finishWork(pubFirst)
	s.tick()
	if len(s.publisher.nexts) != 0 {
		t.Fatalf("the second repository was asked for before CI passed: %q", s.publisher.nexts)
	}

	s.publisher.passed = true
	s.tick()
	s.want("while the second CI runs", "To Do", parkReasonPublishing)
	const both = "merge-of-" + pubFirst + "+second"
	if records := s.records(); len(records) != 1 || records[0].Merge != both {
		t.Fatalf("records = %+v, want merge %q", records, both)
	}

	s.restart()
	s.tick()
	s.want("after a restart", "To Do", parkReasonPublishing)
	s.publisher.passed = true
	s.tick()
	s.want("once both passed", "In Review", parkReasonPublishing)
	s.tick()
	s.want("on the next poll", "In Review", "")
	if len(s.publisher.pushes) != 1 {
		t.Errorf("pushes = %q, want one", s.publisher.pushes)
	}
}

func TestFinishedIssueMovesOnlyAfterCIPassed(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.finishWork(pubFirst)
	s.want("while CI runs", "To Do", parkReasonPublishing)
	if len(s.orch.state.Running) != 0 || len(s.orch.state.Claimed) != 0 {
		t.Error("the wait for CI holds an agent slot")
	}
	if causes := AttentionCauses(s.orch.SnapshotFunc()(), nil); len(causes) != 0 {
		t.Errorf("attention causes = %+v, want none while publishing", causes)
	}

	s.tick()
	s.restart()
	s.tick()
	s.want("after a restart", "To Do", parkReasonPublishing)
	if want := []string{pubFirst + " "}; !slices.Equal(s.publisher.pushes, want) {
		t.Errorf("pushes = %q, want %q", s.publisher.pushes, want)
	}

	s.publisher.passed = true
	s.tick()
	s.want("once CI passed", "In Review", parkReasonPublishing)
	s.tick()
	s.want("on the next poll", "In Review", "")
	if records := s.records(); len(records) != 0 {
		t.Errorf("records left = %+v", records)
	}
	if len(s.resumes) != 0 || len(s.board.labels[pubFirst]) != 0 {
		t.Errorf("%d sessions started and labels %v, want neither", len(s.resumes), s.board.labels[pubFirst])
	}
}

func TestIssueWithoutWorkMovesWithoutCI(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.publisher.noWork = true
	s.finishWork(pubFirst)
	s.want("after the exit", "Nothing To Do", parkReasonPublishing)
	s.tick()
	s.want("on the next poll", "Nothing To Do", "")
}

// Work its agent calls incomplete is never published, and what is missing is
// shown to a person and reaches the agent's next run.
func TestIncompleteWorkIsNotPublished(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	const missing = "The export is missing."
	s.finish(pubFirst, WorkerResult{SoftStop: true, SoftStopReason: "incomplete", SoftStopStatement: workspace.StatusStatement{Text: missing + "\n"}})
	s.want("after the exit", "To Do", parkReasonAgentIncomplete)
	s.tick()
	s.want("on the next poll", "To Do", parkReasonAgentIncomplete)
	if len(s.publisher.pushes) != 0 || len(s.records()) != 0 {
		t.Errorf("pushed %v with records %v, want nothing published", s.publisher.pushes, s.records())
	}
	entry := s.orch.state.Parked[pubFirst]
	if entry.Label != "needs-human" || entry.Statement != missing || entry.SessionID != "sess-1" {
		t.Errorf("park = %+v", entry)
	}
	if parked := RuntimeSnapshot(s.orch.state, time.Now()).Parked; len(parked) != 1 || parked[0].Missing != missing {
		t.Errorf("snapshot = %+v", parked)
	}
}

func TestFailedCIReturnsToTheSameSessionThenStops(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.publisher.ciErr = &publish.Rejection{Summary: "CI failed: build", Output: "the log"}
	s.finishWork(pubFirst)
	s.restart()
	s.tick() // hears of the stored failure
	s.tick()
	if got := waittest.Receive(t, s.resumes, "session start"); got != "sess-1" {
		t.Errorf("resumed session = %q, want sess-1", got)
	}
	if got := waittest.Receive(t, s.prompts, "prompt"); !strings.HasPrefix(got, "publishing: CI failed: build. ") || !strings.Contains(got, ".sortie/publish-failure.txt") {
		t.Errorf("prompt = %q", got)
	}
	if want := []string{"CI failed: build\nthe log"}; !slices.Equal(s.publisher.kept, want) {
		t.Errorf("kept output = %q, want %q", s.publisher.kept, want)
	}
	s.want("while the agent corrects", "To Do", "")

	s.finishWork(pubFirst)
	s.tick()
	s.want("after the last attempt", "To Do", parkReasonPublishFailed)
	if want := []string{pubFirst + ": CI failed: build"}; !slices.Equal(s.publisher.stops, want) {
		t.Errorf("stop comments = %q, want %q", s.publisher.stops, want)
	}
	if want := []string{pubFirst + " ", pubFirst + " merge-of-" + pubFirst}; !slices.Equal(s.publisher.pushes, want) {
		t.Errorf("pushes = %q, want %q", s.publisher.pushes, want)
	}
	if posted, err := s.store.ListPostedComments(t.Context(), pubFirst); err != nil || !slices.Contains(posted, "stop-comment") {
		t.Errorf("posted comments = %v, %v", posted, err)
	}
	if causes := AttentionCauses(s.orch.SnapshotFunc()(), nil); len(causes) != 1 {
		t.Errorf("attention causes = %+v, want the parked issue", causes)
	}

	// A person repairs CI and removes the label.
	s.orch.state.TrackerOpsWg.Wait()
	s.tick()
	s.publisher.ciErr, s.publisher.passed = nil, true
	s.board.mu.Lock()
	s.board.labels[pubFirst] = nil
	s.board.mu.Unlock()
	s.tick()
	s.tick()
	s.want("after the label was removed", "In Review", "")
	if len(s.resumes) != 0 {
		t.Error("the agent ran again without a new failure")
	}
}

// A failure the agent cannot correct, such as a full disk, leaves its next run
// with nothing to change while the work still waits to be published.
func TestRunWithoutChangesAfterAFailedPublishPublishesAgain(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.settings.MaxAttempts = 3
	s.restartRunning(pubFirst)
	s.publisher.pushErr = &publish.Rejection{Summary: "check failed: disk quota exceeded"}
	s.finishWork(pubFirst)
	s.tick()
	waittest.Receive(t, s.prompts, "prompt")
	s.want("while the agent looks at the failure", "To Do", "")

	s.finishUnchanged(pubFirst)
	s.want("after a run without changes", "To Do", parkReasonPublishing)
	if len(s.publisher.pushes) != 2 {
		t.Errorf("pushes = %q, want a second one", s.publisher.pushes)
	}
	s.tick()
	waittest.Receive(t, s.prompts, "prompt")

	s.finishUnchanged(pubFirst)
	s.tick()
	s.want("after the last attempt", "To Do", parkReasonPublishFailed)
	if len(s.publisher.pushes) != 3 || len(s.publisher.stops) != 1 {
		t.Errorf("pushes = %q and stops = %q, want 3 and 1", s.publisher.pushes, s.publisher.stops)
	}
}

func TestRunWithoutChangesAndWithoutAFailedPublishIsAnAbsence(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.finishUnchanged(pubFirst)
	s.want("after a run without changes", "To Do", "")
	if len(s.publisher.pushes) != 0 || s.orch.state.RetryAttempts[pubFirst] == nil {
		t.Errorf("pushes = %q, retry = %v, want none and a retry", s.publisher.pushes, s.orch.state.RetryAttempts[pubFirst])
	}
	CancelRetry(s.orch.state, pubFirst)
}

func TestRunWithoutChangesPublishesEarlierWorkBeforeTheNextStage(t *testing.T) {
	t.Parallel()

	dir, baseline := handoffEvidenceGitWorkspace(t)
	state := exitStateWithIssue(t, pubFirst, "In Progress")
	state.Running[pubFirst].RuleName = "dev"
	params := handoffEvidenceExitParams(t, &mockExitStore{}, &mockTrackerAdapter{}, &spyMetrics{})
	params.PublishFirst = true
	params.WorkUnpublished = func(context.Context, string) bool { return true }
	params.Dispatch = config.DispatchConfig{Rules: []config.DispatchRule{
		{Name: "dev", Next: "review"}, {Name: "review", Stage: "In Review"},
	}}
	HandleWorkerExit(state, WorkerResult{
		IssueID: pubFirst, Identifier: pubFirst, ExitKind: WorkerExitNormal, AgentAdapter: "mock",
		WorkspacePath: dir, HandoffEvidenceBaseline: baseline, HandoffEvidencePolicy: config.HandoffEvidenceObserved,
	}, params)
	if entry := state.Parked[pubFirst]; entry == nil || entry.Reason != parkReasonPublishing {
		t.Errorf("parked = %+v, want it publishing", entry)
	}
}

func TestPublishStopsWhenCIGivesNoResult(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.finishWork(pubFirst)
	record := s.records()[0]
	record.PushedAt = time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	if err := s.store.RecordIssuePublish(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	s.tick()
	s.tick()
	s.want("after the time limit", "To Do", parkReasonPublishFailed)
	if len(s.publisher.stops) != 1 || !strings.Contains(s.publisher.stops[0], "no result") {
		t.Errorf("stop comments = %q", s.publisher.stops)
	}
}

func TestPublishRetriesPassingTroubleAndStopsWhenItLasts(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.publisher.pushErr = errors.New("network is down")
	s.finishWork(pubFirst)
	s.tick()
	s.want("while the network is down", "To Do", parkReasonPublishing)
	if len(s.publisher.pushes) != 2 {
		t.Errorf("pushes = %d, want one per pass", len(s.publisher.pushes))
	}

	for key := range s.orch.publishing.trouble {
		s.orch.publishing.trouble[key] = time.Now().Add(-2 * time.Hour)
	}
	s.tick()
	s.tick()
	s.want("after the time limit", "To Do", parkReasonPublishFailed)
}

func TestSecondIssueWaitsForTheFirstIssuesCI(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst, pubSecond)
	s.finishWork(pubFirst)
	s.finishWork(pubSecond)
	if want := []string{pubFirst + " "}; !slices.Equal(s.publisher.pushes, want) {
		t.Fatalf("pushes = %q, want %q", s.publisher.pushes, want)
	}

	// The first issue is out of the way once a person takes it.
	if err := s.board.TransitionIssue(t.Context(), pubFirst, "Done"); err != nil {
		t.Fatal(err)
	}
	s.tick()
	s.want("after a person closed it", "Done", "")
	if want := []string{pubFirst + " ", pubSecond + " "}; !slices.Equal(s.publisher.pushes, want) {
		t.Errorf("pushes = %q, want %q", s.publisher.pushes, want)
	}
}

func TestWaitingPublishNamesTheIssueThatHoldsIt(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst, pubSecond)
	s.finishWork(pubFirst)
	s.finishWork(pubSecond)
	want := func(when string, wants *SnapshotPublishBlocker) {
		t.Helper()
		for _, row := range RuntimeSnapshot(s.orch.state, time.Now()).Parked {
			if row.IssueID == pubSecond && !reflect.DeepEqual(row.PublishBlockedBy, wants) {
				t.Errorf("%s: PublishBlockedBy = %+v, want %+v", when, row.PublishBlockedBy, wants)
			}
			if row.IssueID == pubFirst && row.PublishBlockedBy != nil {
				t.Errorf("%s: the first issue waits for %+v, want nothing", when, row.PublishBlockedBy)
			}
		}
		if s.orch.state.Parked[pubSecond] == nil {
			t.Fatalf("%s: %s is not parked", when, pubSecond)
		}
	}
	s.tick()
	want("while CI runs", &SnapshotPublishBlocker{IssueID: pubFirst, Identifier: pubFirst})

	// CI gives no result in time, which leaves the first issue to a person.
	s.orch.publishing.CITimeout = 0
	s.tick()
	s.tick()
	s.want("after the publish stopped", "To Do", parkReasonPublishFailed)
	s.tick()
	want("after the publish stopped", &SnapshotPublishBlocker{IssueID: pubFirst, Identifier: pubFirst, Failed: true})

	s.orch.publishing.CITimeout = time.Hour
	if err := s.board.TransitionIssue(t.Context(), pubFirst, "Done"); err != nil {
		t.Fatal(err)
	}
	s.tick()
	s.tick()
	want("after a person closed the first", nil)
}

func TestPublishBlockerNamesAnIssueBackWithItsAgent(t *testing.T) {
	t.Parallel()

	state := NewState(1000, 2, 0, nil, AgentTotals{})
	state.ParkReleases["released"] = &ParkedEntry{Identifier: "MT-1", DisplayID: "a/b#1", Reason: parkReasonPublishFailed}
	state.Running["running"] = &RunningEntry{Identifier: "MT-2", Issue: domain.Issue{DisplayID: "a/b#2"}}
	state.RetryAttempts["retrying"] = &RetryEntry{Identifier: "MT-3", DisplayID: "a/b#3"}
	for id, want := range map[string]*SnapshotPublishBlocker{
		"":         nil,
		"released": {IssueID: "released", Identifier: "MT-1", DisplayID: "a/b#1"},
		"running":  {IssueID: "running", Identifier: "MT-2", DisplayID: "a/b#2"},
		"retrying": {IssueID: "retrying", Identifier: "MT-3", DisplayID: "a/b#3"},
		"unknown":  {IssueID: "unknown"},
	} {
		if got := publishBlocker(state, &ParkedEntry{publishBlockedBy: id}); !reflect.DeepEqual(got, want) {
			t.Errorf("publishBlocker(%q) = %+v, want %+v", id, got, want)
		}
	}
}

func TestPublishGoesOnWhenAPersonMovesTheIssueBetweenActiveStates(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.finishWork(pubFirst)
	if err := s.board.TransitionIssue(t.Context(), pubFirst, "In Progress"); err != nil {
		t.Fatal(err)
	}
	s.tick()
	s.want("after the move", "In Progress", parkReasonPublishing)
	s.publisher.passed = true
	s.tick()
	s.tick()
	s.want("once CI passed", "In Review", "")
	if len(s.publisher.pushes) != 1 || len(s.resumes) != 0 {
		t.Errorf("pushes = %q and %d sessions, want one push and none", s.publisher.pushes, len(s.resumes))
	}
}

func TestPublishingParkNeedsAPersonOnceAutomaticPublishIsOff(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	s.finishWork(pubFirst)
	s.settings = AutomaticPublish{}
	s.restart()
	s.tick()
	s.want("with the setting off", "To Do", parkReasonPublishFailed)
}

// The record of an earlier publish must not carry unfinished work with it.
func TestIncompleteWorkIsNotPublishedWithAnEarlierPublishPending(t *testing.T) {
	t.Parallel()

	s := newPublishScene(t, pubFirst)
	if err := s.store.RecordIssuePublish(s.Context(), storage.IssuePublish{
		IssueID: pubFirst, ParkedAt: time.Now().UTC().Format(time.RFC3339), Merge: "earlier",
	}); err != nil {
		t.Fatal(err)
	}
	s.finish(pubFirst, WorkerResult{SoftStop: true, SoftStopReason: "incomplete", SoftStopStatement: workspace.StatusStatement{Text: "still missing\n"}})
	s.tick()
	s.want("after a poll", "To Do", parkReasonAgentIncomplete)
	if len(s.publisher.pushes) != 0 {
		t.Errorf("pushed %v, want nothing", s.publisher.pushes)
	}
}

// Runs that were cut short leave work behind, and the run that finds nothing
// more to do says that it is finished.
func TestRunWithoutChangesPublishesWorkOfInterruptedRuns(t *testing.T) {
	t.Parallel()

	const finished = "needs-human-review"
	absence := storage.HandoffAbsenceErrorPrefix + "no work"
	for _, tt := range []struct {
		name    string
		earlier []*string // errors of the runs before this one
		left    bool
		status  string
		want    string
	}{
		{"interrupted", []*string{new(storage.ShutdownError)}, true, finished, parkReasonPublishing},
		{"judged an absence since", []*string{new(storage.ShutdownError), &absence}, true, finished, parkReasonPublishing},
		{"not said to be finished", []*string{new(storage.ShutdownError)}, true, "", ""},
		{"nothing left", []*string{new(storage.ShutdownError)}, false, finished, ""},
		{"left by the preparation, first run", nil, true, finished, ""},
		{"left by the preparation, later run", []*string{&absence}, true, finished, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := newPublishScene(t, pubFirst)
			s.publisher.left = tt.left
			for i, runErr := range tt.earlier {
				if _, err := s.store.AppendRunHistory(s.Context(), storage.RunHistory{
					IssueID: pubFirst, Identifier: pubFirst, Attempt: i + 1, AgentAdapter: "mock", Status: "cancelled", Error: runErr,
					StartedAt: "2026-01-01T00:00:00Z", CompletedAt: "2026-01-01T00:01:00Z",
				}); err != nil {
					t.Fatal(err)
				}
			}
			dir, baseline := handoffEvidenceGitWorkspace(t)
			s.finish(pubFirst, WorkerResult{WorkspacePath: dir, HandoffEvidenceBaseline: baseline, SoftStop: tt.status != "", SoftStopReason: tt.status})
			s.want("after a run without changes", "To Do", tt.want)
			if tt.want != "" {
				s.tick()
				if len(s.publisher.pushes) != 1 {
					t.Errorf("pushes = %q, want one", s.publisher.pushes)
				}
			}
			CancelRetry(s.orch.state, pubFirst)
		})
	}
}

// Work a stage left behind goes to the next stage like any other.
func TestWorkOfInterruptedRunsGoesThroughTheNextStage(t *testing.T) {
	t.Parallel()

	dir, baseline := handoffEvidenceGitWorkspace(t)
	state := exitStateWithIssue(t, pubFirst, "In Progress")
	state.Running[pubFirst].RuleName = "dev"
	params := handoffEvidenceExitParams(t, &mockExitStore{}, &mockTrackerAdapter{}, &spyMetrics{})
	params.PublishFirst = true
	params.WorkLeftBehind = func(context.Context, domain.Issue) bool { return true }
	params.Dispatch = config.DispatchConfig{Rules: []config.DispatchRule{
		{Name: "dev", Next: "review"}, {Name: "review", Stage: "In Review"},
	}}
	HandleWorkerExit(state, WorkerResult{
		IssueID: pubFirst, Identifier: pubFirst, ExitKind: WorkerExitNormal, AgentAdapter: "mock",
		SoftStop: true, SoftStopReason: "needs-human-review",
		WorkspacePath: dir, HandoffEvidenceBaseline: baseline, HandoffEvidencePolicy: config.HandoffEvidenceObserved,
	}, params)
	if entry := state.Parked[pubFirst]; entry != nil {
		t.Errorf("parked = %+v, want the next stage", entry)
	}
}
