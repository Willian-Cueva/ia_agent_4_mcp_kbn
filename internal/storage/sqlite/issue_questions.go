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
		`INSERT INTO issue_questions (issue_id, parked_at, stage, question, expert_id, comment_id)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (issue_id) DO UPDATE SET
			parked_at  = excluded.parked_at,
			stage      = excluded.stage,
			question   = excluded.question,
			expert_id  = excluded.expert_id,
			comment_id = excluded.comment_id`,
		question.IssueID, question.ParkedAt, question.Stage, question.Text, question.ExpertID, question.CommentID,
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
		`SELECT parked_at, stage, question, expert_id, comment_id FROM issue_questions WHERE issue_id = ?`, issueID,
	).Scan(&question.ParkedAt, &question.Stage, &question.Text, &question.ExpertID, &question.CommentID)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.IssueQuestion{}, false, nil
	}
	if err != nil {
		return storage.IssueQuestion{}, false, fmt.Errorf("load issue question %q: %w", issueID, err)
	}
	return question, true, nil
}

// RecordQuestionComment stores who is asked and in which comment, unless a
// later park replaced the question.
func (s *Store) RecordQuestionComment(ctx context.Context, issueID, parkedAt, expertID, commentID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE issue_questions SET expert_id = ?, comment_id = ? WHERE issue_id = ? AND parked_at = ?`,
		expertID, commentID, issueID, parkedAt)
	if err != nil {
		return fmt.Errorf("record question comment %q: %w", issueID, err)
	}
	return nil
}

// MoveIssueQuestion changes the stage and text of the question and stores the
// answer, both or neither.
func (s *Store) MoveIssueQuestion(ctx context.Context, from string, to storage.IssueQuestion, answer *storage.IssueAnswer) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("move issue question %q: %w", to.IssueID, err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after the commit
	result, err := tx.ExecContext(ctx,
		`UPDATE issue_questions SET stage = ?, question = ? WHERE issue_id = ? AND parked_at = ? AND stage = ?`,
		to.Stage, to.Text, to.IssueID, to.ParkedAt, from)
	if err != nil {
		return false, fmt.Errorf("move issue question %q: %w", to.IssueID, err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		return false, err
	}
	if answer != nil {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO issue_answers (issue_id, body, answered_at) VALUES (?, ?, ?)`,
			answer.IssueID, answer.Body, answer.AnsweredAt); err != nil {
			return false, fmt.Errorf("store issue answer %q: %w", to.IssueID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("move issue question %q: %w", to.IssueID, err)
	}
	return true, nil
}

// ListIssueAnswers returns the answers for the issue, oldest first.
func (s *Store) ListIssueAnswers(ctx context.Context, issueID string) ([]storage.IssueAnswer, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, body, answered_at FROM issue_answers WHERE issue_id = ? ORDER BY id`, issueID)
	if err != nil {
		return nil, fmt.Errorf("list issue answers %q: %w", issueID, err)
	}
	defer rows.Close() //nolint:errcheck // read-only query

	var answers []storage.IssueAnswer
	for rows.Next() {
		answer := storage.IssueAnswer{IssueID: issueID}
		if err := rows.Scan(&answer.ID, &answer.Body, &answer.AnsweredAt); err != nil {
			return nil, fmt.Errorf("scan issue answer %q: %w", issueID, err)
		}
		answers = append(answers, answer)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list issue answers %q: %w", issueID, err)
	}
	return answers, nil
}
