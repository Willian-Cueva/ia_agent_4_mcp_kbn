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

	// OwnIssuesFilter returns the tracker.query_filter that keeps only the
	// issues assigned to the account the credential belongs to.
	OwnIssuesFilter() string
}
