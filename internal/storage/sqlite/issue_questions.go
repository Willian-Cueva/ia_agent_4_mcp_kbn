package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/sortie-ai/sortie/internal/storage"
)

var _ storage.IssueQuestionStore = (*Store)(nil)

// RecordIssueQuestion stores question as the issue's latest, replacing the one
// recorded before.
func (s *Store) RecordIssueQuestion(ctx context.Context, question storage.IssueQuestion) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO issue_questions (issue_id, parked_at, expert_id, comment_id)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (issue_id) DO UPDATE SET
			parked_at  = excluded.parked_at,
			expert_id  = excluded.expert_id,
			comment_id = excluded.comment_id`,
		question.IssueID, question.ParkedAt, question.ExpertID, question.CommentID,
	)
	if err != nil {
		return fmt.Errorf("record issue question %q: %w", question.IssueID, err)
	}
	return nil
}

// IssueQuestion returns the issue's latest question, or false when none is
// recorded.
func (s *Store) IssueQuestion(ctx context.Context, issueID string) (storage.IssueQuestion, bool, error) {
	question := storage.IssueQuestion{IssueID: issueID}
	err := s.db.QueryRowContext(ctx,
		`SELECT parked_at, expert_id, comment_id FROM issue_questions WHERE issue_id = ?`, issueID,
	).Scan(&question.ParkedAt, &question.ExpertID, &question.CommentID)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.IssueQuestion{}, false, nil
	}
	if err != nil {
		return storage.IssueQuestion{}, false, fmt.Errorf("load issue question %q: %w", issueID, err)
	}
	return question, true, nil
}
