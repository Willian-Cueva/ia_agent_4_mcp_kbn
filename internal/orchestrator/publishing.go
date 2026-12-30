package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/logging"
	"github.com/sortie-ai/sortie/internal/publish"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/storage"
)

// publishCallTimeout bounds each step of a publish but the push, whose checks
// have a limit of their own.
const publishCallTimeout = 2 * time.Minute

// IssuePublisher brings finished work to the shared branch in steps, each of
// which is repeated safely. [publish.AutomaticPublisher] is the real one.
type IssuePublisher interface {
	Push(ctx context.Context, issue domain.Issue, last string) (merge string, err error)
	Next(ctx context.Context, issue domain.Issue, merge string) (all string, err error)
	Unpublished(ctx context.Context, issue domain.Issue) (bool, error)
	CheckCI(ctx context.Context, merge string) (passed bool, err error)
	Finish(ctx context.Context, issue domain.Issue, merge string) error
	Stop(ctx context.Context, issue domain.Issue, merge, reason string) (commentID string, err error)
	KeepOutput(ctx context.Context, issue domain.Issue, output string) error
}

// AutomaticPublish makes a finished issue wait, parked, until its work is
// published and CI passed. The zero value hands issues off right away.
type AutomaticPublish struct {
	Publisher     IssuePublisher
	TargetState   string        // where a published issue goes
	NoChangeState string        // where an issue without work goes; "" means TargetState
	CITimeout     time.Duration // longest wait for a CI result, and for failures that are not the work's own
	MaxAttempts   int           // failures in a row that leave the issue to a person
}

func (p AutomaticPublish) enabled() bool { return p.Publisher != nil }

// publishing is what the detached publish pass and the event loop share.
type publishing struct {
	AutomaticPublish
	pass    sync.Mutex               // held while a pass runs
	trouble map[publishKey]time.Time // since when a park's steps fail for reasons not the work's own; owned by the pass

	mu       sync.Mutex
	ended    []endedPublish        // decided by a pass and not applied yet
	blockers map[publishKey]string // issue whose merge each waiting park found in its way
}

// publishingIssue is what a pass needs of a park with reason publishing. The
// pass never dereferences entry, which belongs to the event loop.
type publishingIssue struct {
	entry    *ParkedEntry
	parkedAt string
	issue    domain.Issue
}

// publishKey names one park.
type publishKey struct{ issueID, parkedAt string }

func (p publishingIssue) key() publishKey { return publishKey{p.issue.ID, p.parkedAt} }

// endedPublish is how the publish of one park ended.
type endedPublish struct {
	publishingIssue
	record storage.IssuePublish // Reason is empty when the work was published
}

// advancePublishes starts one detached pass over the issues whose finished
// work waits to be published. The parks keep the issues from being dispatched
// and hold no agent slot, and the stored record lets a pass continue after a
// restart. A pass still running makes the call a no-op. Must run on the event
// loop.
func (o *Orchestrator) advancePublishes(ctx context.Context) {
	o.publishAgain(ctx)
	var waiting []publishingIssue
	for issueID, entry := range o.state.Parked {
		if entry.Reason != parkReasonPublishing || entry.ParkedState == "" {
			continue
		}
		waiting = append(waiting, publishingIssue{entry: entry, parkedAt: formatWholeSecondUTC(entry.ParkedAt), issue: domain.Issue{
			ID: issueID, Identifier: entry.Identifier, DisplayID: entry.DisplayID,
			Title: entry.IssueIdentity.Title, URL: entry.IssueIdentity.URL, State: entry.ParkedState,
		}})
	}
	o.applyPublishBlockers(waiting)
	if len(waiting) == 0 {
		return
	}
	slices.SortFunc(waiting, func(a, b publishingIssue) int {
		return cmp.Or(cmp.Compare(a.parkedAt, b.parkedAt), cmp.Compare(a.issue.ID, b.issue.ID))
	})
	if !o.publishing.enabled() {
		for _, p := range waiting {
			o.parkUnpublished(ctx, p.issue.ID, p.entry, "publish.automatic is no longer set")
		}
		return
	}
	if o.publishUnsettled() || !o.publishing.pass.TryLock() {
		return
	}
	active := o.workflowManager.Config().Tracker.ActiveStates
	o.state.TrackerOpsWg.Go(func() {
		defer o.publishing.pass.Unlock()
		for _, p := range waiting {
			// The shutdown cancels ctx, and the next start repeats the step.
			if ctx.Err() != nil {
				return
			}
			if err := o.advancePublish(ctx, p, active); err != nil && ctx.Err() == nil {
				logging.WithIssue(o.logger, p.issue.ID, p.issue.Identifier).Warn("publish not advanced, retrying on the next poll", slog.Any("error", err))
			}
		}
	})
}

// advancePublish takes the issue as far as it goes without waiting.
func (o *Orchestrator) advancePublish(ctx context.Context, p publishingIssue, active []string) error {
	publishes, err := o.store.ListIssuePublishes(ctx)
	if err != nil {
		return err
	}
	record := storage.IssuePublish{IssueID: p.issue.ID}
	if at := slices.IndexFunc(publishes, func(r storage.IssuePublish) bool { return r.IssueID == p.issue.ID }); at >= 0 {
		record = publishes[at]
	}
	if record.ParkedAt != p.parkedAt {
		record.Reason, record.Stopped = "", false // of a park that ended before its record was cleared
	}
	if record.Reason != "" {
		o.endPublish(p, record) // decided before a restart
		return nil
	}

	err = o.publishStep(ctx, p, &record, publishes, active)
	if rejection, ok := errors.AsType[*publish.Rejection](err); ok && ctx.Err() == nil {
		err = o.rejectPublish(ctx, p, record, rejection)
	}
	if err == nil {
		delete(o.publishing.trouble, p.key())
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	since, ok := o.publishing.trouble[p.key()]
	if !ok {
		o.publishing.trouble[p.key()] = time.Now()
		return err
	}
	if time.Since(since) < o.publishing.CITimeout {
		return err
	}
	delete(o.publishing.trouble, p.key())
	return o.stopPublish(ctx, p, record, "publishing keeps failing: "+redact.Mask(firstLine(err.Error())))
}

// publishStep pushes the work, unless this park already did. Once CI passed it
// pushes the work of the next repository, and ends the publish when none is
// left.
func (o *Orchestrator) publishStep(ctx context.Context, p publishingIssue, record *storage.IssuePublish, publishes []storage.IssuePublish, active []string) error {
	if record.ParkedAt != p.parkedAt {
		by, err := o.heldBy(ctx, *record, publishes, active)
		if err != nil {
			return err
		}
		o.notePublishBlocker(p, by)
		if by != "" {
			return nil
		}
		merge, err := o.publishing.Publisher.Push(ctx, p.issue, record.Merge)
		if err != nil {
			return err
		}
		record.ParkedAt, record.Merge, record.PushedAt = p.parkedAt, merge, time.Now().UTC().Format(time.RFC3339)
		if err := o.store.RecordIssuePublish(ctx, *record); err != nil {
			return err
		}
	}

	if record.Merge != "" {
		ciCtx, cancelCI := context.WithTimeout(ctx, publishCallTimeout)
		passed, err := o.publishing.Publisher.CheckCI(ciCtx, record.Merge)
		cancelCI()
		if err != nil {
			return err
		}
		if !passed {
			pushedAt, _ := time.Parse(time.RFC3339, record.PushedAt) //nolint:errcheck // an unreadable time ends the wait
			if time.Since(pushedAt) < o.publishing.CITimeout {
				return nil
			}
			return o.stopPublish(ctx, p, *record, fmt.Sprintf("CI gave no result in %s", o.publishing.CITimeout))
		}
		// Like Push, it can run checks, which have a limit of their own.
		merge, err := o.publishing.Publisher.Next(ctx, p.issue, record.Merge)
		if err != nil {
			return err
		}
		if merge != record.Merge {
			record.Merge, record.PushedAt = merge, time.Now().UTC().Format(time.RFC3339)
			return o.store.RecordIssuePublish(ctx, *record)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, publishCallTimeout)
	defer cancel()
	if err := o.publishing.Publisher.Finish(callCtx, p.issue, record.Merge); err != nil {
		return err
	}
	if err := o.store.DeleteIssuePublish(ctx, p.issue.ID); err != nil {
		return err
	}
	o.endPublish(p, storage.IssuePublish{IssueID: p.issue.ID, Merge: record.Merge})
	return nil
}

// notePublishBlocker keeps which issue the publish of p waits for, "" for none,
// and asks for a poll when that changed, so that the event loop shows it.
func (o *Orchestrator) notePublishBlocker(p publishingIssue, by string) {
	o.publishing.mu.Lock()
	changed := o.publishing.blockers[p.key()] != by
	if by == "" {
		delete(o.publishing.blockers, p.key())
	} else {
		o.publishing.blockers[p.key()] = by
	}
	o.publishing.mu.Unlock()
	if !changed {
		return
	}
	if by != "" {
		logging.WithIssue(o.logger, p.issue.ID, p.issue.Identifier).Info("publish waits for another issue", slog.String("blocking_issue_id", by))
	}
	o.requestPoll()
}

// applyPublishBlockers copies what the passes found to the parks in waiting and
// forgets the parks that ended. Must run on the event loop.
func (o *Orchestrator) applyPublishBlockers(waiting []publishingIssue) {
	o.publishing.mu.Lock()
	defer o.publishing.mu.Unlock()
	kept := make(map[publishKey]string)
	for _, p := range waiting {
		p.entry.publishBlockedBy = o.publishing.blockers[p.key()]
		if p.entry.publishBlockedBy != "" {
			kept[p.key()] = p.entry.publishBlockedBy
		}
	}
	o.publishing.blockers = kept
}

// heldBy returns the issue whose merge must pass CI before record's issue may
// push, or "". A push on top of a merge that waits for CI, or that broke it,
// would blame one issue for the other's work. Only an issue still in an active
// state holds others: the record of one that a person took away is dropped, so
// it does not hold them again when it comes back. Of two issues that both left
// the branch unproven, the earlier may push.
func (o *Orchestrator) heldBy(ctx context.Context, record storage.IssuePublish, publishes []storage.IssuePublish, active []string) (string, error) {
	var ids []string
	for _, other := range publishes {
		if other.IssueID != record.IssueID && other.Merge != "" && (record.Merge == "" || other.PushedAt < record.PushedAt) {
			ids = append(ids, other.IssueID)
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	states, err := o.trackerAdapter.FetchIssueStatesByIDs(ctx, ids)
	if err != nil {
		return "", fmt.Errorf("read the states of the issues published before: %w", err)
	}
	for _, id := range ids {
		state, found := states[id]
		if isActiveState(state, active) {
			return id, nil
		}
		if found {
			if err := o.store.DeleteIssuePublish(ctx, id); err != nil {
				return "", err
			}
		}
	}
	return "", nil
}

// rejectPublish sends the work back to the agent, or stops when it was sent
// back too often. The full output may hold anything a build prints, so it goes
// to a file in the workspace and never to the store.
func (o *Orchestrator) rejectPublish(ctx context.Context, p publishingIssue, record storage.IssuePublish, rejection *publish.Rejection) error {
	callCtx, cancel := context.WithTimeout(ctx, publishCallTimeout)
	defer cancel()
	if err := o.publishing.Publisher.KeepOutput(callCtx, p.issue, rejection.Error()); err != nil {
		return fmt.Errorf("keep the output of the failure: %w", err)
	}
	reason := redact.Mask(rejection.Summary)
	record.Failures++
	if record.Failures >= o.publishing.MaxAttempts {
		return o.stopPublish(ctx, p, record, reason)
	}
	record.ParkedAt, record.Reason, record.Stopped = p.parkedAt, reason, false
	if err := o.store.RecordIssuePublish(ctx, record); err != nil {
		return err
	}
	o.endPublish(p, record)
	return nil
}

// stopPublish leaves the issue to a person. The comment follows the record, so
// a failed or interrupted comment is not repeated; the park shows the issue
// anyway.
func (o *Orchestrator) stopPublish(ctx context.Context, p publishingIssue, record storage.IssuePublish, reason string) error {
	record.ParkedAt, record.Reason, record.Stopped, record.Failures = p.parkedAt, reason, true, 0
	if err := o.store.RecordIssuePublish(ctx, record); err != nil {
		return err
	}
	o.endPublish(p, record)
	callCtx, cancel := context.WithTimeout(ctx, publishCallTimeout)
	defer cancel()
	commentID, err := o.publishing.Publisher.Stop(callCtx, p.issue, record.Merge, reason)
	if err == nil {
		err = o.store.AddPostedComment(ctx, p.issue.ID, commentID)
	}
	if err != nil {
		return fmt.Errorf("comment why it stopped: %w", err)
	}
	return nil
}

// endPublish leaves the end for the event loop and asks for a poll.
func (o *Orchestrator) endPublish(p publishingIssue, record storage.IssuePublish) {
	o.publishing.mu.Lock()
	o.publishing.ended = append(o.publishing.ended, endedPublish{publishingIssue: p, record: record})
	o.publishing.mu.Unlock()
	o.requestPoll()
}

func (o *Orchestrator) requestPoll() {
	select {
	case o.refreshCh <- struct{}{}:
	default:
	}
}

// publishUnsettled reports whether a pass left ends to apply.
func (o *Orchestrator) publishUnsettled() bool {
	o.publishing.mu.Lock()
	defer o.publishing.mu.Unlock()
	return len(o.publishing.ended) != 0
}

// settlePublishes applies what passes decided: a published issue leaves its
// park, a rejected one goes back to its agent session, and a stopped one is
// parked for a person. It must run before the poll reads the candidates: a
// list read earlier can still show a published issue as active, and its park
// no longer keeps it from a new run. Must run on the event loop.
func (o *Orchestrator) settlePublishes(ctx context.Context) {
	o.publishing.mu.Lock()
	ended := o.publishing.ended
	o.publishing.ended = nil
	o.publishing.mu.Unlock()

	for _, end := range ended {
		issueID, entry := end.issue.ID, end.entry
		if o.state.Parked[issueID] != entry {
			continue
		}
		log := logging.WithIssue(o.logger, issueID, entry.Identifier)
		switch {
		case end.record.Reason == "":
			target := o.publishing.TargetState
			if end.record.Merge == "" {
				target = cmp.Or(o.publishing.NoChangeState, target)
			}
			unparkIssue(ctx, o.state, issueID, unparkTriggerPublished, o.store, log)
			recordIssueOutcome(ctx, o.store, handoffOutcome(issueID, target, o.workflowManager.Config().Tracker.TerminalStates, time.Now()), log)
			o.metrics.IncHandoffTransitions(handoffSuccess)
			continue
		case end.record.Stopped:
			o.parkUnpublished(ctx, issueID, entry, end.record.Reason)
		default:
			entry.Statement = fmt.Sprintf("%s. The full output is in %s. Correct the work, or change nothing when the work is not the cause; Sortie publishes it again.",
				strings.TrimSuffix(end.record.Reason, "."), publish.FailurePath())
			log.Warn("publish failed, returning the issue to its agent", slog.String("reason", end.record.Reason), slog.Int("failures", end.record.Failures))
			unparkIssue(ctx, o.state, issueID, unparkTriggerPublishFailed, o.store, log)
		}
		// The next park of this issue starts a publish of its own.
		end.record.ParkedAt, end.record.Reason, end.record.Stopped = "", "", false
		if err := o.store.RecordIssuePublish(ctx, end.record); err != nil {
			log.Error("failed to persist the publish record", slog.Any("error", err))
		}
	}
}

// parkUnpublished parks an issue whose publish needs a person.
func (o *Orchestrator) parkUnpublished(ctx context.Context, issueID string, entry *ParkedEntry, reason string) {
	o.reparkIssue(ctx, issueID, entry, parkReasonPublishFailed, o.handoffParkingLabel, reason)
}

// publishAgain returns to publishing the issues whose parking label a person
// removed after a publish stopped. The work was finished, so the agent has
// nothing to do until a new attempt says so.
func (o *Orchestrator) publishAgain(ctx context.Context) {
	if !o.publishing.enabled() {
		return
	}
	for _, issueID := range slices.Sorted(maps.Keys(o.state.ParkReleases)) {
		entry := o.state.ParkReleases[issueID]
		if entry.Reason == parkReasonPublishFailed && entry.ReleaseGesture == unparkTriggerLabelRemoved {
			o.reparkIssue(ctx, issueID, entry, parkReasonPublishing, "", entry.Statement)
		}
	}
}

// reparkIssue replaces a park with one of another reason after the same run.
func (o *Orchestrator) reparkIssue(ctx context.Context, issueID string, entry *ParkedEntry, reason, label, statement string) {
	parkIssue(o.state, parkIssueParams{
		IssueID:       issueID,
		Identifier:    entry.Identifier,
		DisplayID:     entry.DisplayID,
		IssueIdentity: entry.IssueIdentity,
		ObservedState: entry.ParkedState,
		Reason:        reason,
		Label:         label,
		Run: parkedRun{
			RuleName:        entry.RuleName,
			StageLineage:    entry.StageLineage,
			AgentKind:       entry.AgentKind,
			ConfiguredModel: entry.ConfiguredModel,
			HandOver: parkHandOver{
				SessionID: entry.SessionID, TemplateID: entry.TemplateID, Statement: statement, LastPromptAt: entry.LastPromptAt,
			},
		},
		Store:          o.store,
		TrackerAdapter: o.trackerAdapter,
		Metrics:        o.metrics,
		Logger:         logging.WithIssue(o.logger, issueID, entry.Identifier),
		Ctx:            ctx,
	})
}

// observePublishing evaluates a tracker state read for a park with reason
// publishing. The publish goes on when a person moves the issue between active
// states and ends when the issue leaves them, with nothing kept for a later
// run. A read taken while a pass may be moving the issue says nothing.
func (o *Orchestrator) observePublishing(ctx context.Context, issueID string, entry *ParkedEntry, observed string, terminalStates []string) {
	if !o.publishing.pass.TryLock() {
		return
	}
	o.publishing.pass.Unlock()
	if observed == "" || o.publishUnsettled() || strings.EqualFold(observed, entry.ParkedState) {
		return
	}
	log := logging.WithIssue(o.logger, issueID, entry.Identifier)
	if isActiveState(observed, o.workflowManager.Config().Tracker.ActiveStates) {
		entry.ParkedState = observed
		if err := o.store.UpsertParkedIssue(ctx, parkedIssueRow(issueID, entry)); err != nil {
			log.Error("failed to persist the park's new state", slog.Any("error", err))
		}
		return
	}
	unparkIssue(ctx, o.state, issueID, unparkTriggerLeftPublishing, o.store, log)
	if err := o.store.DeleteIssuePublish(ctx, issueID); err != nil {
		log.Error("failed to delete the publish record", slog.Any("error", err))
	}
	o.recordParkReleaseOutcome(ctx, issueID, entry.Identifier, observed, terminalStates)
}

// workUnpublished reports whether the issue has a publish that failed or that
// CI has not passed. The attempt limit of the publish bounds how often a run
// without changes can start it again.
func (o *Orchestrator) workUnpublished(ctx context.Context, issueID string) bool {
	if !o.publishing.enabled() {
		return false
	}
	publishes, err := o.store.ListIssuePublishes(ctx)
	if err != nil {
		o.logger.Warn("failed to read the publish records", slog.String("issue_id", issueID), slog.Any("error", err))
		return false
	}
	return slices.ContainsFunc(publishes, func(r storage.IssuePublish) bool { return r.IssueID == issueID })
}

// workLeftBehind reports whether an earlier run of the issue can have left work
// and its workspace holds some that is not published. Without such a run, what
// the workspace holds comes from its preparation.
func (o *Orchestrator) workLeftBehind(ctx context.Context, issue domain.Issue) bool {
	if !o.publishing.enabled() {
		return false
	}
	log := logging.WithIssue(o.logger, issue.ID, issue.Identifier)
	runs, err := o.store.QueryRunHistoryByIssue(ctx, issue.ID)
	if err != nil {
		log.Warn("failed to read the earlier runs", slog.Any("error", err))
		return false
	}
	if !slices.ContainsFunc(runs, func(run storage.RunHistory) bool {
		return run.Status != "usage_limited" && run.Status != "ci_failed" &&
			(run.Error == nil || !strings.HasPrefix(*run.Error, storage.HandoffAbsenceErrorPrefix))
	}) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, handoffEvidenceTimeout)
	defer cancel()
	left, err := o.publishing.Publisher.Unpublished(ctx, issue)
	if err != nil {
		log.Warn("failed to look for work of earlier runs", slog.Any("error", err))
		return false
	}
	return left
}

// publishBlocker names the issue the publish of entry waits for, nil when it
// waits for none. Its identifiers are empty when state no longer holds it.
func publishBlocker(state *State, entry *ParkedEntry) *SnapshotPublishBlocker {
	id := entry.publishBlockedBy
	if id == "" {
		return nil
	}
	blocker := &SnapshotPublishBlocker{IssueID: id}
	if parked := cmp.Or(state.Parked[id], state.ParkReleases[id]); parked != nil {
		blocker.Identifier, blocker.DisplayID = parked.Identifier, parked.DisplayID
		blocker.Failed = state.Parked[id] != nil && parked.Reason == parkReasonPublishFailed
	} else if running := state.Running[id]; running != nil {
		blocker.Identifier, blocker.DisplayID = running.Identifier, running.Issue.DisplayID
	} else if retry := state.RetryAttempts[id]; retry != nil {
		blocker.Identifier, blocker.DisplayID = retry.Identifier, retry.DisplayID
	}
	return blocker
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}
