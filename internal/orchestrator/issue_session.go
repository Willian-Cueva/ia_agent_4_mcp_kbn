package orchestrator

import (
	"context"
	"log/slog"
	"time"

	"github.com/sortie-ai/sortie/internal/storage"
)

// recordIssueSession stores the running session of issueID the first time the
// runtime reports it, so a dispatch after a crash can continue it. A read-only
// review run is skipped: its session holds a review, not the issue's work. A
// failed write is logged and tried again on the next event. Must run on the
// single-writer event loop.
func (o *Orchestrator) recordIssueSession(ctx context.Context, issueID string) {
	entry := o.state.Running[issueID]
	if entry == nil || entry.SessionID == "" || entry.SessionID == entry.recordedSessionID ||
		entry.ReactionKind == ReactionKindLabelReview || !o.workflowManager.Config().Agent.ResumeSessions {
		return
	}
	err := o.store.RecordIssueSession(ctx, storage.IssueSession{
		IssueID:    issueID,
		SessionID:  entry.SessionID,
		AgentKind:  entry.AgentKind,
		TemplateID: entry.TemplateID,
		UpdatedAt:  time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		o.logger.Error("failed to record issue session", slog.String("issue_id", issueID), slog.Any("error", err))
		return
	}
	entry.recordedSessionID = entry.SessionID
}

// issueSessionFor returns the recorded session a run of issueID may continue
// under inForce, and "" when there is none. A failed read is logged and starts
// a new session, since the dispatch must proceed whatever the store says.
func (o *Orchestrator) issueSessionFor(ctx context.Context, issueID string, inForce DispatchResolution, log *slog.Logger) string {
	session, found, err := o.store.IssueSession(ctx, issueID)
	if err != nil {
		log.Warn("issue session read failed, starting a new session", slog.Any("error", err))
		return ""
	}
	if !found {
		return ""
	}
	return resumeSessionFor(session.SessionID, DispatchResolution{AgentKind: session.AgentKind, TemplateID: session.TemplateID}, inForce)
}

// forgetRefusedIssueSession drops the issue's record when result shows that
// its conversation failed in a way no retry can pass, so the next dispatch
// starts a new session instead of failing on the same one again. A run whose
// session never started leaves the record, since the conversation took no part
// in the failure.
func (o *Orchestrator) forgetRefusedIssueSession(ctx context.Context, result WorkerResult) {
	if result.ExitKind != WorkerExitError || result.StartupError != nil || result.SessionID == "" ||
		classifyWorkerError(result.Error).Retryable {
		return
	}
	if err := o.store.ForgetIssueSession(ctx, result.IssueID, result.SessionID); err != nil {
		o.logger.Error("failed to forget refused issue session", slog.String("issue_id", result.IssueID), slog.Any("error", err))
	}
}
