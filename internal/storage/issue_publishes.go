package storage

import "context"

// IssuePublish is how far the automatic publish of one issue got. It lasts
// from the first push or failure until CI passes.
type IssuePublish struct {
	IssueID  string
	ParkedAt string // RFC 3339 in UTC; names the park the rest belongs to, "" once that park ended

	Merge    string // latest merge pushed for the issue, "" when none was
	PushedAt string // RFC 3339 in UTC; when the wait for that merge's CI began

	Failures int    // failures in a row since the publish last waited for a person
	Reason   string // why the publish of this park failed, "" while it has not
	Stopped  bool   // the failure waits for a person instead of the agent
}

// IssuePublishStore records the publish of each issue.
type IssuePublishStore interface {
	// RecordIssuePublish stores publish, replacing the issue's record.
	RecordIssuePublish(ctx context.Context, publish IssuePublish) error
	// ListIssuePublishes returns every record, in issue ID order.
	ListIssuePublishes(ctx context.Context) ([]IssuePublish, error)
	// DeleteIssuePublish removes the issue's record, if it has one.
	DeleteIssuePublish(ctx context.Context, issueID string) error
}
