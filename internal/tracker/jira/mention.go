package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/trackermetrics"
)

var _ domain.UserMentioner = (*JiraAdapter)(nil)

// FindUser searches the people who can be assigned issues of the project.
// Jira does not show every email address, so an address is trusted to have
// matched when it brings back exactly one person.
func (a *JiraAdapter) FindUser(ctx context.Context, name string) (domain.TrackerUser, error) {
	queryKey := "query"
	if a.apiVersion == "2" {
		queryKey = "username"
	}
	body, _, err := a.client.Get(ctx, a.basePath+"/user/assignable/search", url.Values{"project": {a.project}, queryKey: {name}})
	if err != nil {
		return domain.TrackerUser{}, err
	}
	var users []jiraUser
	if err := json.Unmarshal(body, &users); err != nil {
		return domain.TrackerUser{}, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse user search response", Err: err}
	}
	if !strings.Contains(name, "@") {
		users = slices.DeleteFunc(users, func(user jiraUser) bool { return !strings.EqualFold(user.DisplayName, name) })
	}
	switch len(users) {
	case 0:
		return domain.TrackerUser{}, &domain.TrackerError{
			Kind:    domain.ErrTrackerNotFound,
			Message: fmt.Sprintf("nobody named %q can be assigned issues of project %s", name, a.project),
		}
	case 1:
		id, _ := jiraCommentAuthor(&users[0])
		return domain.TrackerUser{ID: id, Name: users[0].DisplayName}, nil
	default:
		return domain.TrackerUser{}, &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: fmt.Sprintf("%d people in project %s match %q; use an email address", len(users), a.project, name),
		}
	}
}

// CommentMentioning posts text below a line that mentions user.
func (a *JiraAdapter) CommentMentioning(ctx context.Context, issueID string, user domain.TrackerUser, text string) (string, error) {
	var payload any
	if a.apiVersion == "2" {
		payload = map[string]any{"body": "[~" + user.ID + "]\n" + text}
	} else {
		mention := map[string]any{
			"type": "paragraph",
			"content": []any{map[string]any{
				"type":  "mention",
				"attrs": map[string]any{"id": user.ID, "text": "@" + user.Name},
			}},
		}
		payload = adfCommentDocument(append([]any{mention}, adfParagraphs(text)...))
	}

	var commentID string
	err := trackermetrics.Track(a.metrics, "comment", func() error {
		id, err := a.postComment(ctx, issueID, payload)
		commentID = id
		return err
	})
	if err != nil {
		return "", err
	}
	return commentID, nil
}
