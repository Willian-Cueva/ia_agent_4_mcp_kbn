package storage

import (
	"context"
)

// IssueQuestion is the question an agent last left on an issue for its expert.
type IssueQuestion struct {
	IssueID  string
	ParkedAt string // RFC 3339 in UTC; names the park the question belongs to
	ExpertID string // the expert's account identity on the tracker

	// CommentID is the comment that asks the question, empty from before the
	// comment is sent until its identity is recorded.
	CommentID string
}

// IssueQuestionStore records the latest question of each issue.
type IssueQuestionStore interface {
	// RecordIssueQuestion stores question as the issue's latest, replacing the
	// one recorded before.
	RecordIssueQuestion(ctx context.Context, question IssueQuestion) error
	// IssueQuestion returns the issue's record, or false when it has none.
	IssueQuestion(ctx context.Context, issueID string) (IssueQuestion, bool, error)
}
