package sqlite

import (
	"context"
	"fmt"

	"github.com/sortie-ai/sortie/internal/storage"
)

var _ storage.IssuePublishStore = (*Store)(nil)

// RecordIssuePublish stores publish, replacing the issue's record.
func (s *Store) RecordIssuePublish(ctx context.Context, publish storage.IssuePublish) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO issue_publishes
			(issue_id, parked_at, merge_commit, pushed_at, failures, reason, stopped)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		publish.IssueID, publish.ParkedAt, publish.Merge, publish.PushedAt, publish.Failures, publish.Reason, publish.Stopped,
	)
	if err != nil {
		return fmt.Errorf("record issue publish %q: %w", publish.IssueID, err)
	}
	return nil
}

// ListIssuePublishes returns every record, in issue ID order.
func (s *Store) ListIssuePublishes(ctx context.Context) ([]storage.IssuePublish, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT issue_id, parked_at, merge_commit, pushed_at, failures, reason, stopped
		FROM issue_publishes ORDER BY issue_id`)
	if err != nil {
		return nil, fmt.Errorf("list issue publishes: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only query

	var publishes []storage.IssuePublish
	for rows.Next() {
		var p storage.IssuePublish
		if err := rows.Scan(&p.IssueID, &p.ParkedAt, &p.Merge, &p.PushedAt, &p.Failures, &p.Reason, &p.Stopped); err != nil {
			return nil, fmt.Errorf("scan issue publish: %w", err)
		}
		publishes = append(publishes, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list issue publishes: %w", err)
	}
	return publishes, nil
}

// DeleteIssuePublish removes the issue's record, if it has one.
func (s *Store) DeleteIssuePublish(ctx context.Context, issueID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM issue_publishes WHERE issue_id = ?`, issueID); err != nil {
		return fmt.Errorf("delete issue publish %q: %w", issueID, err)
	}
	return nil
}
