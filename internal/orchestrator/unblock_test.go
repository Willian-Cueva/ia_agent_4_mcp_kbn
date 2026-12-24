package orchestrator

import (
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

func TestUnblockStatesReleaseDependentIssues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		unblock  []string
		blockers []string
		want     bool
	}{
		{"unset", nil, []string{"Staging"}, false},
		{"listed state", []string{"staging"}, []string{"Staging"}, true},
		{"terminal state still releases", []string{"Staging"}, []string{"Done"}, true},
		{"another state", []string{"Staging"}, []string{"In Review"}, false},
		{"one blocker still open", []string{"Staging"}, []string{"Staging", "In Review"}, false},
		{"unknown state", []string{"Staging"}, []string{""}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			issue := candidateIssue("DEP-1", "PROJ-2", "To Do")
			for _, state := range tt.blockers {
				issue.BlockedBy = append(issue.BlockedBy, domain.BlockerRef{ID: "B", Identifier: "PROJ-1", State: state})
			}

			o, _ := newBlockerGateOrchestrator(t, []domain.Issue{issue}, nil, nil)
			wm := o.workflowManager.(*stubWorkflowManager)
			wm.config.Tracker.UnblockStates = tt.unblock
			o.handleTick(t.Context())
			o.state.WorkerWg.Wait()
			if _, got := o.state.Running[issue.ID]; got != tt.want {
				t.Errorf("poll dispatched = %v, want %v", got, tt.want)
			}

			state := NewState(5000, 4, 0, nil, AgentTotals{})
			state.Claimed[issue.ID] = struct{}{}
			state.RetryAttempts[issue.ID] = &RetryEntry{IssueID: issue.ID, Identifier: issue.Identifier, Attempt: 1}
			params := defaultRetryParams(t, &mockRetryStore{}, &mockRetryTracker{fetchedIssue: issue})
			params.UnblockStates = tt.unblock
			HandleRetryTimer(state, issue.ID, params)
			if _, got := state.Running[issue.ID]; got != tt.want {
				t.Errorf("retry dispatched = %v, want %v", got, tt.want)
			}
		})
	}
}
