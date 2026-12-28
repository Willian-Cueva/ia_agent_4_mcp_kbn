package setup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

type fakeBoard struct {
	domain.TrackerAdapter
	states []domain.BoardState
	err    error
}

func (f fakeBoard) FetchBoardStates(context.Context) ([]domain.BoardState, error) {
	return f.states, f.err
}
func (fakeBoard) IssueFilter(f domain.IssueFilter) string {
	filter := "all"
	if f.OwnOnly {
		filter = "mine"
	}
	if f.ExcludeLabel != "" {
		filter += " without " + f.ExcludeLabel
	}
	if f.Extra != "" {
		filter += " and " + f.Extra
	}
	return filter
}

func (fakeBoard) FetchCandidateIssues(context.Context) ([]domain.Issue, error) {
	return []domain.Issue{{Identifier: "KAN-1", Title: "First issue"}}, nil
}

func (fakeBoard) FetchIssuesByStates(_ context.Context, states []string) ([]domain.Issue, error) {
	return []domain.Issue{{Identifier: "KAN-9", Title: "In " + strings.Join(states, ", ")}}, nil
}

func (fakeBoard) FindUser(_ context.Context, name string) (domain.TrackerUser, error) {
	if name != "Willian Cueva" {
		return domain.TrackerUser{}, &domain.TrackerError{Kind: domain.ErrTrackerNotFound, Message: "nobody named " + name}
	}
	return domain.TrackerUser{ID: "w", Name: name}, nil
}

func (fakeBoard) CommentMentioning(context.Context, string, domain.TrackerUser, string) (string, error) {
	return "", errors.New("setup must not write to the tracker")
}

func TestCheck(t *testing.T) {
	t.Parallel()

	board := fakeBoard{states: []domain.BoardState{{Name: "Por hacer"}, {Name: "Finalizada"}}}
	tests := []struct {
		name    string
		uses    []Use
		expert  string
		want    []string
		wantErr bool
	}{
		{name: "all exist, in any letter case", uses: []Use{{"tracker.active_states", "por hacer"}}, expert: "Willian Cueva"},
		{
			name: "misspelled and padded names",
			uses: []Use{{"tracker.active_states", "Por acer"}, {"tracker.unblock_states", " Finalizada"}},
			want: []string{
				`tracker.active_states: the board has no state "Por acer"`,
				`tracker.unblock_states: the board has no state " Finalizada"`,
			},
		},
		{name: "unset setting", uses: []Use{{"tracker.handoff_state", ""}}},
		{name: "unknown expert", expert: "Nadie", want: []string{"questions.expert: tracker: tracker_not_found: nobody named Nadie"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			report, err := Check(t.Context(), board, tt.uses, tt.expert)
			if err != nil || !slices.Equal(report.Problems, tt.want) {
				t.Errorf("Check = %q, %v, want %q", report.Problems, err, tt.want)
			}
		})
	}

	broken := fakeBoard{err: errors.New("offline")}
	if _, err := Check(t.Context(), broken, nil, ""); err == nil {
		t.Error("Check with an unreadable board = nil error")
	}
}
