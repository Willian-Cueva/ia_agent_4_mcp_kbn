package domain

import "context"

// BoardCategory is the kind of progress a tracker assigns to a state. The
// empty value means the tracker reports none.
type BoardCategory string

const (
	BoardWaiting BoardCategory = "waiting" // work has not started
	BoardStarted BoardCategory = "started" // work has started and is not done
	BoardDone    BoardCategory = "done"    // no work remains
)

// BoardState is one state of the configured project, named as issues report it.
type BoardState struct {
	Name     string
	Category BoardCategory
}

// BoardReader is the optional capability a [TrackerAdapter] implements when
// it can describe the project a workflow is being written for.
type BoardReader interface {
	// FetchBoardStates returns every state an issue of the project can be in,
	// each once, and fails with a [*TrackerError].
	FetchBoardStates(ctx context.Context) ([]BoardState, error)

	// IssueFilter returns the tracker.query_filter for the wanted issues.
	IssueFilter(want IssueFilter) string
}

// IssueFilter says which issues a person wants worked on. The zero value
// wants every issue that can be worked on by itself.
type IssueFilter struct {
	OwnOnly      bool   // assigned to the account the credential belongs to
	ExcludeLabel string // not carrying this label
	Extra        string // also matching this condition, in the tracker's own syntax
}
