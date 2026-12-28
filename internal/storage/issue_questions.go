package storage

import (
	"context"
)

// Stages of a question: whom it waits for.
const (
	QuestionForApproval = "approval" // the owner decides whether the expert sees it
	QuestionForOwner    = "owner"    // the owner answers, and the tracker never shows it
	QuestionForExpert   = "expert"   // it is, or is about to be, a comment on the issue
	QuestionAnswered    = "answered" // the owner answered; the issue is on its way back
)

// AnyPerson is the ExpertID of a question that anyone may answer.
const AnyPerson = "*"

// IssueQuestion is the question an agent last left on an issue.
type IssueQuestion struct {
	IssueID  string
	ParkedAt string // RFC 3339 in UTC; names the park the question belongs to
	Stage    string // one of the Question constants
	Text     string // what is asked; empty in a record from before stages
	ExpertID string // whom the comment asks: an account identity on the tracker or [AnyPerson]; empty until it is about to be sent

	// CommentID is the comment that asks the question, empty until its
	// identity is recorded.
	CommentID string
}

// IssueAnswer is something the owner told the agent of an issue outside the
// tracker.
type IssueAnswer struct {
	ID         int64
	IssueID    string
	Body       string
	AnsweredAt string // RFC 3339 in UTC
}

// IssueQuestionStore records the latest question of each issue, and every
// answer its owner gave.
type IssueQuestionStore interface {
	// RecordIssueQuestion stores question as the issue's latest, replacing the
	// one recorded before.
	RecordIssueQuestion(ctx context.Context, question IssueQuestion) error
	// RecordQuestionComment stores who is asked, and in which comment, unless
	// a later park replaced the question. It leaves the stage alone, which the
	// owner can change while the comment is sent.
	RecordQuestionComment(ctx context.Context, issueID, parkedAt, expertID, commentID string) error
	// MoveIssueQuestion gives the question the stage and text of to, and
	// stores answer when it is not nil. It changes nothing and returns false
	// when the question of that park is not at the stage from.
	MoveIssueQuestion(ctx context.Context, from string, to IssueQuestion, answer *IssueAnswer) (bool, error)
	// IssueQuestion returns the issue's record, or false when it has none.
	IssueQuestion(ctx context.Context, issueID string) (IssueQuestion, bool, error)
	// ListIssueAnswers returns the answers for the issue, oldest first.
	ListIssueAnswers(ctx context.Context, issueID string) ([]IssueAnswer, error)
}
