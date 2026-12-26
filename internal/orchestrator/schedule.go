package orchestrator

import (
	"context"
	"log/slog"
	"time"

	"github.com/sortie-ai/sortie/internal/config"
)

// scheduleClock reads the clock the working-hours gate compares
// against. scheduleNow, when set, replaces [time.Now].
func (o *Orchestrator) scheduleClock() time.Time {
	if o.scheduleNow != nil {
		return o.scheduleNow()
	}
	return time.Now()
}

// scheduleGate reports whether the configured working-hours window is
// closed at the current instant, logging one record per transition
// (and once at the first tick when closed). An absent schedule, and
// once mode, are always open. It must run on the event loop, after
// settlePublishes. The caller claims, moves, and records no new candidate
// while it reports closed; every other pass of the tick runs.
func (o *Orchestrator) scheduleGate(ctx context.Context, cfg config.ServiceConfig) bool {
	if cfg.Schedule == nil || o.once != nil {
		return false
	}
	now := o.scheduleClock()
	open := cfg.Schedule.Open(now)
	was := o.scheduleOpen
	o.scheduleOpen = &open
	switch {
	case was != nil && *was == open:
	case !open:
		next := cfg.Schedule.NextOpen(now)
		o.logger.InfoContext(ctx, "schedule closed, holding new dispatches",
			slog.Time("next_open", next),
		)
	case was != nil && !*was && open:
		o.logger.InfoContext(ctx, "schedule open, resuming dispatches")
	}
	return !open
}

// isPublishReturn reports whether issueID carries a pending park
// release whose gesture is a failed automatic publish. Such a release
// returns finished work to the same agent session, so it is the
// continuation of work already begun and the schedule does not hold
// it. Every other release gesture is a person's and waits.
func (o *Orchestrator) isPublishReturn(issueID string) bool {
	entry, ok := o.state.ParkReleases[issueID]
	return ok && entry.ReleaseGesture == unparkTriggerPublishFailed
}
