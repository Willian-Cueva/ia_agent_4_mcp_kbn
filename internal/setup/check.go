// Package setup helps a person write a workflow for their own board. It reads
// the tracker and never writes to it.
package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
)

// ErrNoBoard reports a tracker that cannot list its states.
var ErrNoBoard = errors.New("this tracker kind cannot list its states yet")

// Use is one state name a workflow setting holds.
type Use struct {
	Field string
	State string // empty when the setting is unset
}

// Report is what [Check] found.
type Report struct {
	States   []domain.BoardState
	Problems []string // one line per name the tracker does not know
}

// Check compares the names a workflow uses with the ones the tracker has. A
// name differing only in letter case matches, as it does when Sortie runs. An
// empty expert is not looked up. The error reports a tracker that could not be
// read, which says nothing about the names.
func Check(ctx context.Context, tracker domain.TrackerAdapter, uses []Use, expert string) (Report, error) {
	board, ok := tracker.(domain.BoardReader)
	if !ok {
		return Report{}, ErrNoBoard
	}
	states, err := board.FetchBoardStates(ctx)
	if err != nil {
		return Report{}, err
	}
	report := Report{States: states}
	for _, use := range uses {
		known := func(state domain.BoardState) bool { return strings.EqualFold(state.Name, use.State) }
		if use.State != "" && !slices.ContainsFunc(states, known) {
			report.Problems = append(report.Problems, fmt.Sprintf("%s: the board has no state %q", use.Field, use.State))
		}
	}
	if expert != "" {
		problem, err := checkExpert(ctx, tracker, expert)
		if err != nil {
			return Report{}, err
		}
		if problem != "" {
			report.Problems = append(report.Problems, "questions.expert: "+problem)
		}
	}
	return report, nil
}

// checkExpert returns what is wrong with the name, empty when it is one
// person's, or an error when the tracker could not answer.
func checkExpert(ctx context.Context, tracker domain.TrackerAdapter, expert string) (string, error) {
	mentioner, ok := tracker.(domain.UserMentioner)
	if !ok {
		return "this tracker kind cannot mention a person", nil
	}
	_, err := mentioner.FindUser(ctx, expert)
	var trackerErr *domain.TrackerError
	if errors.As(err, &trackerErr) && (trackerErr.Kind == domain.ErrTrackerNotFound || trackerErr.Kind == domain.ErrTrackerPayload) {
		return err.Error(), nil
	}
	return "", err
}
