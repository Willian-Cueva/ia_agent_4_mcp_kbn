package jira

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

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

// IssueFilter returns the JQL for the wanted issues. Epics are left out by
// level, because their type has another name on every site.
func (a *JiraAdapter) IssueFilter(want domain.IssueFilter) string {
	parts := []string{"hierarchyLevel < 1"}
	if want.OwnOnly {
		parts = append(parts, "assignee = currentUser()")
	}
	if want.ExcludeLabel != "" {
		label := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(want.ExcludeLabel)
		parts = append(parts, `(labels IS EMPTY OR labels != "`+label+`")`)
	}
	if want.Extra != "" {
		parts = append(parts, "("+want.Extra+")")
	}
	return strings.Join(parts, " AND ")
}
