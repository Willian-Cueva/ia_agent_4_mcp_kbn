package jira

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/sortie-ai/sortie/internal/domain"
)

// statusNames remembers the untranslated names of the site's statuses.
//
// Jira answers with a status name in the language of the credential's
// account, and that is the name a person reads on the board and configures.
// JQL matches a built-in status only by its untranslated name, and answers a
// name it does not know with an empty result instead of an error.
type statusNames struct {
	mu sync.Mutex
	// byDisplay maps a lowercased displayed name to the untranslated names
	// behind it, empty when there is none that differs.
	byDisplay map[string][]string
}

type jiraStatusName struct {
	Name             string `json:"name"`
	UntranslatedName string `json:"untranslatedName"`
}

// searchStates returns states followed by the untranslated names they are
// searched under. The site's statuses are read once, and again when a state
// is not among them. A failed read is logged and leaves states as they are,
// so a search never fails because of it.
func (a *JiraAdapter) searchStates(ctx context.Context, states []string) []string {
	a.statuses.mu.Lock()
	defer a.statuses.mu.Unlock()

	unknown := func(state string) bool {
		_, ok := a.statuses.byDisplay[strings.ToLower(state)]
		return !ok
	}
	if slices.ContainsFunc(states, unknown) {
		byDisplay, err := a.fetchStatusNames(ctx)
		if err != nil {
			slog.WarnContext(ctx, "jira status names unavailable; states shown in translation may match no issues",
				slog.Any("error", err))
			return states
		}
		a.statuses.byDisplay = byDisplay
	}

	names := slices.Clone(states)
	for _, state := range states {
		for _, name := range a.statuses.byDisplay[strings.ToLower(state)] {
			if !containsFold(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func (a *JiraAdapter) fetchStatusNames(ctx context.Context) (map[string][]string, error) {
	body, _, err := a.client.Get(ctx, a.basePath+"/status", nil)
	if err != nil {
		return nil, err
	}
	var statuses []jiraStatusName
	if err := json.Unmarshal(body, &statuses); err != nil {
		return nil, &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: "failed to parse statuses response",
			Err:     err,
		}
	}
	byDisplay := make(map[string][]string, len(statuses))
	for _, status := range statuses {
		key := strings.ToLower(status.Name)
		names := byDisplay[key]
		if status.UntranslatedName != "" && !strings.EqualFold(status.UntranslatedName, status.Name) &&
			!containsFold(names, status.UntranslatedName) {
			names = append(names, status.UntranslatedName)
		}
		byDisplay[key] = names
	}
	return byDisplay, nil
}

// searchByStates returns the issues displayed in one of states, found with the
// query build makes. An untranslated name added to the query can also be the
// displayed name of another status, so what it brings in is filtered.
func (a *JiraAdapter) searchByStates(ctx context.Context, states []string, build func(project string, states []string, queryFilter string) string) ([]domain.Issue, error) {
	names := a.searchStates(ctx, states)
	issues, err := a.paginatedSearch(ctx, build(a.project, names, a.queryFilter), searchFields)
	if err != nil || len(names) == len(states) {
		return issues, err
	}
	return slices.DeleteFunc(issues, func(issue domain.Issue) bool {
		return !containsFold(states, issue.State)
	}), nil
}

func containsFold(names []string, name string) bool {
	return slices.ContainsFunc(names, func(other string) bool { return strings.EqualFold(other, name) })
}
