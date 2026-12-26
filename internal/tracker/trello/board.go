package trello

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
)

var _ domain.BoardReader = (*TrelloAdapter)(nil)

// FetchBoardStates returns every open list of the configured board, in
// board order. Lists that share a name are one state; a transition to that
// name fails rather than guessing. Trello lists carry no progress category,
// so Category is always empty.
func (a *TrelloAdapter) FetchBoardStates(ctx context.Context) ([]domain.BoardState, error) {
	lists, err := a.fetchLists(ctx)
	if err != nil {
		return nil, err
	}
	states := make([]domain.BoardState, 0, len(lists))
	for _, l := range lists {
		if l.Closed || slices.ContainsFunc(states, func(s domain.BoardState) bool { return strings.EqualFold(s.Name, l.Name) }) {
			continue
		}
		states = append(states, domain.BoardState{Name: l.Name})
	}
	return states, nil
}

// IssueFilter returns the tracker.query_filter for the wanted issues.
func (a *TrelloAdapter) IssueFilter(want domain.IssueFilter) string {
	var parts []string
	if want.OwnOnly {
		parts = append(parts, "assignee=me")
	}
	if want.ExcludeLabel != "" {
		parts = append(parts, "exclude_label="+url.QueryEscape(want.ExcludeLabel))
	}
	if want.Extra != "" {
		parts = append(parts, want.Extra)
	}
	return strings.Join(parts, "&")
}
