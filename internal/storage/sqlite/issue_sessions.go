package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/sortie-ai/sortie/internal/storage"
)

var _ storage.IssueSessionStore = (*Store)(nil)

// RecordIssueSession stores session as the issue's latest, replacing the one
// recorded before.
func (s *Store) RecordIssueSession(ctx context.Context, session storage.IssueSession) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO issue_sessions (issue_id, session_id, agent_kind, template_id, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (issue_id) DO UPDATE SET
			session_id  = excluded.session_id,
			agent_kind  = excluded.agent_kind,
			template_id = excluded.template_id,
			updated_at  = excluded.updated_at`,
		session.IssueID, session.SessionID, session.AgentKind, session.TemplateID, session.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("record issue session %q: %w", session.IssueID, err)
	}
	return nil
}

// ForgetIssueSession deletes the issue's record when it names sessionID. It is
// a no-op when the issue has no record or its record names another session.
func (s *Store) ForgetIssueSession(ctx context.Context, issueID, sessionID string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM issue_sessions WHERE issue_id = ? AND session_id = ?`, issueID, sessionID)
	if err != nil {
		return fmt.Errorf("forget issue session %q: %w", issueID, err)
	}
	return nil
}

// IssueSession returns the issue's latest session, or false when none is
// recorded.
func (s *Store) IssueSession(ctx context.Context, issueID string) (storage.IssueSession, bool, error) {
	session := storage.IssueSession{IssueID: issueID}
	err := s.db.QueryRowContext(ctx,
		`SELECT session_id, agent_kind, template_id, updated_at FROM issue_sessions WHERE issue_id = ?`, issueID,
	).Scan(&session.SessionID, &session.AgentKind, &session.TemplateID, &session.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.IssueSession{}, false, nil
	}
	if err != nil {
		return storage.IssueSession{}, false, fmt.Errorf("load issue session %q: %w", issueID, err)
	}
	return session, true, nil
}
