package jira

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/sortie-ai/sortie/internal/domain"
)

var _ domain.BoardReader = (*JiraAdapter)(nil)

var boardCategories = map[string]domain.BoardCategory{
	"new":           domain.BoardWaiting,
	"indeterminate": domain.BoardStarted,
	"done":          domain.BoardDone,
}

// FetchBoardStates merges the statuses Jira lists per issue type, in the
// order Jira lists them.
func (a *JiraAdapter) FetchBoardStates(ctx context.Context) ([]domain.BoardState, error) {
	body, _, err := a.client.Get(ctx, a.basePath+"/project/"+url.PathEscape(a.project)+"/statuses", nil)
	if err != nil {
		return nil, err
	}
	var types []struct {
		Statuses []struct {
			Name           string `json:"name"`
			StatusCategory struct {
				Key string `json:"key"`
			} `json:"statusCategory"`
		} `json:"statuses"`
	}
	if err := json.Unmarshal(body, &types); err != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse project statuses response", Err: err}
	}

	var states []domain.BoardState
	seen := map[string]bool{}
	for _, issueType := range types {
		for _, status := range issueType.Statuses {
			if !seen[status.Name] {
				seen[status.Name] = true
				states = append(states, domain.BoardState{Name: status.Name, Category: boardCategories[status.StatusCategory.Key]})
			}
		}
	}
	return states, nil
}

// OwnIssuesFilter returns the JQL for issues assigned to the credential's account.
func (a *JiraAdapter) OwnIssuesFilter() string { return "assignee = currentUser()" }
