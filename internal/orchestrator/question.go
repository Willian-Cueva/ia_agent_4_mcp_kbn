package orchestrator

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/logging"
	"github.com/sortie-ai/sortie/internal/storage"
)

// questionPassTimeout bounds one pass over the open questions.
const questionPassTimeout = time.Minute

// openQuestion is what a pass needs of a park an agent left with a question.
type openQuestion struct {
	issueID    string
	identifier string
	parkedAt   string
	fromState  string // the active state the question was asked from
	text       string
	left       bool // the issue was seen outside fromState since the park
}

// asksExpert reports whether a run that ended blocked with statement asks the
// configured expert instead of only waiting under the parking label.
func asksExpert(questions config.QuestionsConfig, tracker domain.TrackerAdapter, statement string) bool {
	_, mentions := tracker.(domain.UserMentioner)
	return mentions && questions.Expert != "" && statement != ""
}

// advanceQuestions starts one detached pass over the questions agents left
// open. A pass comments and moves an issue its question is new for, and moves
// an issue whose expert answered back to the state it was asked from, where
// the released park resumes its session. The park itself keeps the issue from
// being dispatched until it leaves that state. A pass still running makes the
// call a no-op, since the next tick starts another. Must run on the event loop.
func (o *Orchestrator) advanceQuestions(ctx context.Context) {
	questions := o.workflowManager.Config().Questions
	var open []openQuestion
	for _, parks := range []struct {
		entries map[string]*ParkedEntry
		left    bool
	}{{o.state.Parked, false}, {o.state.ParkReleases, true}} {
		for _, issueID := range slices.Sorted(maps.Keys(parks.entries)) {
			entry := parks.entries[issueID]
			// A park without a state would take the waiting state as its own
			// and never be released; the next observation fills it.
			if entry.Reason != parkReasonAgentBlocked || entry.ParkedState == "" || !asksExpert(questions, o.trackerAdapter, entry.Statement) {
				continue
			}
			open = append(open, openQuestion{
				issueID:    issueID,
				identifier: entry.Identifier,
				parkedAt:   entry.ParkedAt.UTC().Format(time.RFC3339),
				fromState:  entry.ParkedState,
				text:       entry.Statement,
				left:       parks.left,
			})
		}
	}
	if len(open) == 0 || !o.questionPass.TryLock() {
		return
	}
	o.state.TrackerOpsWg.Go(func() {
		defer o.questionPass.Unlock()
		passCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), questionPassTimeout)
		defer cancel()
		for _, question := range open {
			step := o.askExpert
			if question.left {
				step = o.returnAnswered
			}
			if err := step(passCtx, questions, question); err != nil {
				logging.WithIssue(o.logger, question.issueID, question.identifier).Warn("question to the expert not advanced, retrying on the next poll", slog.Any("error", err))
			}
		}
	})
}

// askExpert posts the question unless this park already did, and moves the
// issue to the waiting state. An issue a person moved meanwhile is left alone.
func (o *Orchestrator) askExpert(ctx context.Context, questions config.QuestionsConfig, question openQuestion) error {
	record, found, err := o.store.IssueQuestion(ctx, question.issueID)
	if err != nil {
		return err
	}
	if !found || record.ParkedAt != question.parkedAt || record.CommentID == "" {
		interrupted := found && record.ParkedAt == question.parkedAt
		if err := o.postQuestion(ctx, questions, question, interrupted); err != nil {
			return err
		}
	}
	states, err := o.trackerAdapter.FetchIssueStatesByIDs(ctx, []string{question.issueID})
	if err != nil {
		return fmt.Errorf("read the state: %w", err)
	}
	if !strings.EqualFold(states[question.issueID], question.fromState) {
		return nil
	}
	if err := o.trackerAdapter.TransitionIssue(ctx, question.issueID, questions.State); err != nil {
		return fmt.Errorf("move to %q: %w", questions.State, err)
	}
	logging.WithIssue(o.logger, question.issueID, question.identifier).Info("question left for the expert", slog.String("state", questions.State))
	return nil
}

// postQuestion records the question before it comments, so a comment whose
// identity was never recorded is looked for instead of posted twice.
func (o *Orchestrator) postQuestion(ctx context.Context, questions config.QuestionsConfig, question openQuestion, interrupted bool) error {
	mentioner := o.trackerAdapter.(domain.UserMentioner) //nolint:errcheck // asksExpert checked it
	expert, err := mentioner.FindUser(ctx, questions.Expert)
	if err != nil {
		return fmt.Errorf("find the expert: %w", err)
	}
	record := storage.IssueQuestion{IssueID: question.issueID, ParkedAt: question.parkedAt, ExpertID: expert.ID}
	if interrupted {
		comments, err := o.trackerAdapter.FetchIssueComments(ctx, question.issueID)
		if err != nil {
			return fmt.Errorf("look for the question: %w", err)
		}
		for _, comment := range comments {
			if strings.Contains(comment.Body, question.text) {
				record.CommentID = comment.ID
			}
		}
	}
	if record.CommentID == "" {
		if err := o.store.RecordIssueQuestion(ctx, record); err != nil {
			return err
		}
		if record.CommentID, err = mentioner.CommentMentioning(ctx, question.issueID, expert, question.text); err != nil {
			return fmt.Errorf("comment: %w", err)
		}
	}
	if err := o.store.AddPostedComment(ctx, question.issueID, record.CommentID); err != nil {
		return err
	}
	return o.store.RecordIssueQuestion(ctx, record)
}

// returnAnswered moves the issue back once the expert commented after the
// question. An issue a person already moved elsewhere is left alone.
func (o *Orchestrator) returnAnswered(ctx context.Context, questions config.QuestionsConfig, question openQuestion) error {
	record, found, err := o.store.IssueQuestion(ctx, question.issueID)
	if err != nil {
		return err
	}
	if !found || record.ParkedAt != question.parkedAt || record.CommentID == "" {
		return nil
	}
	states, err := o.trackerAdapter.FetchIssueStatesByIDs(ctx, []string{question.issueID})
	if err != nil {
		return fmt.Errorf("read the state: %w", err)
	}
	if !strings.EqualFold(states[question.issueID], questions.State) {
		return nil
	}
	comments, err := o.trackerAdapter.FetchIssueComments(ctx, question.issueID)
	if err != nil {
		return fmt.Errorf("read the comments: %w", err)
	}
	// The expert's account may be the one Sortie itself comments with.
	posted, err := o.store.ListPostedComments(ctx, question.issueID)
	if err != nil {
		return err
	}
	asked := slices.IndexFunc(comments, func(c domain.Comment) bool { return c.ID == record.CommentID })
	answered := asked >= 0 && slices.ContainsFunc(comments[asked+1:], func(c domain.Comment) bool {
		return c.AuthorID == record.ExpertID && !slices.Contains(posted, c.ID)
	})
	if !answered {
		return nil
	}
	if err := o.trackerAdapter.TransitionIssue(ctx, question.issueID, question.fromState); err != nil {
		return fmt.Errorf("move back to %q: %w", question.fromState, err)
	}
	logging.WithIssue(o.logger, question.issueID, question.identifier).Info("expert answered, issue returned", slog.String("state", question.fromState))
	return nil
}
