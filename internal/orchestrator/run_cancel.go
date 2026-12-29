package orchestrator

import (
	"errors"
	"strings"

	"github.com/sortie-ai/sortie/internal/storage"
)

// The texts a cancelled run records as its error, one per reason the
// orchestrator cancels a worker. Run history stores them verbatim and the
// sentence layer words them for a person.
const (
	// StallCancelError is recorded when stall detection cancelled the run.
	StallCancelError = "stall timeout exceeded"

	// ShutdownCancelError is recorded when the service shut down under the run.
	ShutdownCancelError = storage.ShutdownError

	// TerminalCancelErrorPrefix leads the error of a run cancelled because its
	// issue reached a terminal tracker state; the state name follows.
	TerminalCancelErrorPrefix = "issue reached terminal state: "

	// InactiveCancelErrorPrefix leads the error of a run cancelled because its
	// issue left the active tracker states without becoming terminal; the state
	// name follows when the tracker reported one.
	InactiveCancelErrorPrefix = "issue left the active states: "
)

// cancelReason is the cause of every cancellation the orchestrator decides on,
// a budget ceiling's aside.
type cancelReason string

func (r cancelReason) Error() string { return string(r) }

const (
	errCancelStall    = cancelReason(StallCancelError)
	errCancelShutdown = cancelReason(ShutdownCancelError)
)

func terminalCancelCause(stateName string) error {
	return cancelReason(TerminalCancelErrorPrefix + stateName)
}

func inactiveCancelCause(stateName string) error {
	return cancelReason(strings.TrimSuffix(InactiveCancelErrorPrefix+stateName, ": "))
}

// cancelRun cancels the entry's run context and records cause as the reason
// the worker observes through [context.Cause]. An entry built without
// [DispatchIssue] falls back to CancelFunc.
func (e *RunningEntry) cancelRun(cause error) {
	switch {
	case e.CancelCauseFunc != nil:
		e.CancelCauseFunc(cause)
	case e.CancelFunc != nil:
		e.CancelFunc()
	}
}

// cancelRunError returns the error a cancelled run records for the cause its
// worker context carried, or nil when the cause is a budget ceiling's, which
// records its own error, or when none was carried. Any other cause than a
// [cancelReason] comes from the parent context, which ends at shutdown and
// names the signal it received.
func cancelRunError(cause error) error {
	if cause == nil || errors.Is(cause, errCeilingStop) {
		return nil
	}
	if reason, ok := errors.AsType[cancelReason](cause); ok {
		return reason
	}
	return errCancelShutdown
}
