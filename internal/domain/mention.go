package domain

import "context"

// TrackerUser is a person with an account on the tracker.
type TrackerUser struct {
	ID   string // compared exactly with [Comment.AuthorID]
	Name string // display name
}

// UserMentioner is implemented by a [TrackerAdapter] whose comments can
// notify a person. Both methods fail as [TrackerAdapter.CommentIssue] does.
type UserMentioner interface {
	// FindUser returns the one person in the project whose display name is
	// name, ignoring letter case, or whose email address is name. It returns
	// a [*TrackerError] with Kind [ErrTrackerNotFound] when no person matches
	// and [ErrTrackerPayload] when several do.
	FindUser(ctx context.Context, name string) (TrackerUser, error)

	// CommentMentioning posts text on the issue after a mention of user, and
	// returns the comment's identity as [TrackerAdapter.CommentIssue] does.
	CommentMentioning(ctx context.Context, issueID string, user TrackerUser, text string) (commentID string, err error)
}
