package trello

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/trackermetrics"
)

var _ domain.UserMentioner = (*TrelloAdapter)(nil)

// FindUser returns the one board member whose full name or username is
// name, ignoring letter case. Two members with the same full name are
// ambiguous and fail with a payload error; nobody matching fails with
// not found. The returned user's ID is the member's stable id, the same
// value comment reads report as AuthorID, and the username is remembered
// so CommentMentioning can render the @username mention.
func (a *TrelloAdapter) FindUser(ctx context.Context, name string) (domain.TrackerUser, error) {
	members, err := a.fetchBoardMembers(ctx)
	if err != nil {
		return domain.TrackerUser{}, err
	}
	var matches []member
	for _, m := range members {
		if strings.EqualFold(m.FullName, name) || strings.EqualFold(m.Username, name) {
			matches = append(matches, m)
		}
	}
	// The same member can match on both fields; deduplicate by id.
	seen := make(map[string]struct{}, len(matches))
	unique := matches[:0]
	for _, m := range matches {
		if _, dup := seen[m.ID]; dup {
			continue
		}
		seen[m.ID] = struct{}{}
		unique = append(unique, m)
	}
	matches = unique
	switch len(matches) {
	case 0:
		return domain.TrackerUser{}, &domain.TrackerError{
			Kind:    domain.ErrTrackerNotFound,
			Message: fmt.Sprintf("nobody named %q is a member of the configured board", name),
		}
	case 1:
		m := matches[0]
		a.rememberUsername(m)
		return domain.TrackerUser{ID: m.ID, Name: m.FullName}, nil
	default:
		return domain.TrackerUser{}, &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: fmt.Sprintf("%d members of the configured board match %q; use a username instead", len(matches), name),
		}
	}
}

// CommentMentioning posts text below an @username mention of user.
// Trello notifies a person only through the @username form, so the
// username this adapter resolved for user.ID must be known: a user this
// adapter never resolved (for example a TrackerUser built by hand from
// comment author fields) fails with a payload error rather than posting
// a mention nobody receives. When the ID is unknown here the adapter
// resolves it once from the board's member list; an ID no member carries
// still fails. The call sends one create request.
func (a *TrelloAdapter) CommentMentioning(ctx context.Context, issueID string, user domain.TrackerUser, text string) (string, error) {
	username, ok := a.usernameOf(user.ID)
	if !ok {
		if _, err := a.fetchBoardMembers(ctx); err != nil { // remembers the usernames
			return "", err
		}
		username, ok = a.usernameOf(user.ID)
	}
	if !ok {
		return "", &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: fmt.Sprintf("cannot mention user %q: username unknown; resolve the user with FindUser first", user.Name),
		}
	}
	var commentID string
	err := trackermetrics.Track(a.metrics, "comment", func() error {
		id, err := a.postComment(ctx, issueID, "@"+username+" "+text)
		commentID = id
		return err
	})
	if err != nil {
		return "", err
	}
	return commentID, nil
}

// usernameMention matches an @username that is not part of an address.
var usernameMention = regexp.MustCompile(`(?:^|[^\w@.])@(\w+)`)

// readMentions sets the members each comment mentions. It reads the board's
// members only when a comment has an @name this adapter has not resolved, and
// skips names that no member carries, such as @board.
func (a *TrelloAdapter) readMentions(ctx context.Context, comments []domain.Comment) error {
	fetched := false
	for i := range comments {
		for _, match := range usernameMention.FindAllStringSubmatch(comments[i].Body, -1) {
			id, ok := a.memberNamed(match[1])
			if !ok && !fetched {
				if _, err := a.fetchBoardMembers(ctx); err != nil { // remembers the usernames
					return err
				}
				fetched = true
				id, ok = a.memberNamed(match[1])
			}
			if ok {
				comments[i].Mentions = append(comments[i].Mentions, id)
			}
		}
	}
	return nil
}

// memberNamed returns the ID of the remembered member with username, ignoring
// letter case.
func (a *TrelloAdapter) memberNamed(username string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, name := range a.usernames {
		if strings.EqualFold(name, username) {
			return id, true
		}
	}
	return "", false
}
