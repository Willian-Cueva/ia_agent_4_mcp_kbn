package storage

import (
	"context"
)

// IssueSession is the agent session an issue's work last ran in, with the
// selection that created it. AgentKind and TemplateID decide whether a later
// dispatch may continue it.
type IssueSession struct {
	IssueID    string
	SessionID  string
	AgentKind  string
	TemplateID string // empty for the workflow body template
	UpdatedAt  string // RFC 3339 in UTC
}

// IssueSessionStore records the latest agent session of each issue.
type IssueSessionStore interface {
	RecordIssueSession(ctx context.Context, session IssueSession) error
	// ForgetIssueSession deletes the issue's record when it names sessionID,
	// and does nothing otherwise.
	ForgetIssueSession(ctx context.Context, issueID, sessionID string) error
	// IssueSession returns the issue's record, or false when it has none.
	IssueSession(ctx context.Context, issueID string) (IssueSession, bool, error)
}
