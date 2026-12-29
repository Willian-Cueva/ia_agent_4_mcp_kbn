package orchestrator

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/logging"
	"github.com/sortie-ai/sortie/internal/storage"
)

// WaitingQuestion is a question an agent left that nobody has answered.
type WaitingQuestion struct {
	Identifier string
	DisplayID  string
	Title      string
	URL        string
	Stage      string // [storage.QuestionForApproval], [storage.QuestionForOwner], or [storage.QuestionForExpert]
	Text       string
	AskedAt    time.Time // names the question among the ones of its issue
}

// QuestionAction is what the project's owner does with a question.
type QuestionAction string

const (
	QuestionApprove QuestionAction = "approve" // send it to the expert, with the text when one is given
	QuestionAnswer  QuestionAction = "answer"  // answer the agent with the text
	QuestionReject  QuestionAction = "reject"  // return it to the agent with the text as guidance
)

// QuestionStatus is what a request about questions did.
type QuestionStatus int

const (
	QuestionDone      QuestionStatus = iota + 1
	QuestionNotFound                 // the issue has no such question waiting for that; nothing changed
	QuestionInvalid                  // the action is unknown or needs a text; nothing changed
	QuestionFailed                   // the store failed; nothing changed
	QuestionDraining                 // shutdown began before the loop took the request; nothing changed
	QuestionWithdrawn                // the caller's context ended before the loop took the request; nothing changed
)

// QuestionsFunc returns a function that lists the questions that wait, oldest
// first. The function is safe for concurrent use.
func (o *Orchestrator) QuestionsFunc() func(ctx context.Context) ([]WaitingQuestion, QuestionStatus) {
	return func(ctx context.Context) ([]WaitingQuestion, QuestionStatus) {
		var waiting []WaitingQuestion
		status := o.questionOnLoop(ctx, func(loopCtx context.Context) QuestionStatus {
			var err error
			if waiting, err = o.waitingQuestions(loopCtx); err != nil {
				o.logger.Error("failed to list the questions", slog.Any("error", err))
				return QuestionFailed
			}
			return QuestionDone
		})
		return waiting, status
	}
}

// ResolveQuestionFunc returns a function that applies an action to the
// question the issue was left with at askedAt. The function is safe for
// concurrent use. An answer reaches the agent when a poll dispatches the issue
// again, which first has to be back in its state if it was moved.
func (o *Orchestrator) ResolveQuestionFunc() func(ctx context.Context, identifier string, askedAt time.Time, action QuestionAction, text string) QuestionStatus {
	return func(ctx context.Context, identifier string, askedAt time.Time, action QuestionAction, text string) QuestionStatus {
		return o.questionOnLoop(ctx, func(loopCtx context.Context) QuestionStatus {
			return o.resolveQuestion(loopCtx, identifier, askedAt, action, text)
		})
	}
}

func (o *Orchestrator) questionOnLoop(ctx context.Context, apply func(context.Context) QuestionStatus) QuestionStatus {
	var status QuestionStatus
	switch o.runOnLoop(ctx, func(loopCtx context.Context) { status = apply(loopCtx) }) {
	case loopRan:
		return status
	case loopDraining:
		return QuestionDraining
	default:
		return QuestionWithdrawn
	}
}

// waitingQuestions must run on the event loop.
func (o *Orchestrator) waitingQuestions(ctx context.Context) ([]WaitingQuestion, error) {
	var waiting []WaitingQuestion
	for _, open := range o.openQuestions(o.workflowManager.Config().Questions) {
		if open.left && o.questionsAway.has(open.issueID, open.parkedAt) {
			continue
		}
		record, found, err := o.store.IssueQuestion(ctx, open.issueID)
		if err != nil {
			return nil, err
		}
		if !found || record.ParkedAt != open.parkedAt || record.Stage == storage.QuestionAnswered {
			continue
		}
		entry := o.state.Parked[open.issueID]
		if open.left {
			entry = o.state.ParkReleases[open.issueID]
		}
		text := record.Text
		if text == "" {
			text = open.statement
		}
		waiting = append(waiting, WaitingQuestion{
			Identifier: entry.Identifier,
			DisplayID:  entry.DisplayID,
			Title:      entry.IssueIdentity.Title,
			URL:        entry.IssueIdentity.URL,
			Stage:      record.Stage,
			Text:       text,
			AskedAt:    entry.ParkedAt.UTC().Truncate(time.Second),
		})
	}
	slices.SortStableFunc(waiting, func(a, b WaitingQuestion) int { return a.AskedAt.Compare(b.AskedAt) })
	return waiting, nil
}

// resolveQuestion must run on the event loop.
func (o *Orchestrator) resolveQuestion(ctx context.Context, identifier string, askedAt time.Time, action QuestionAction, text string) QuestionStatus {
	text = strings.TrimSpace(text)
	if !slices.Contains([]QuestionAction{QuestionApprove, QuestionAnswer, QuestionReject}, action) || (text == "" && action != QuestionApprove) {
		return QuestionInvalid
	}
	open := o.openQuestions(o.workflowManager.Config().Questions)
	i := slices.IndexFunc(open, func(q openQuestion) bool {
		return q.identifier == identifier && q.parkedAt == askedAt.UTC().Format(time.RFC3339) && (!q.left || !o.questionsAway.has(q.issueID, q.parkedAt))
	})
	if i < 0 {
		return QuestionNotFound
	}
	question := open[i]
	log := logging.WithIssue(o.logger, question.issueID, question.identifier)
	record, found, err := o.store.IssueQuestion(ctx, question.issueID)
	if err != nil {
		log.Error("failed to read the question", slog.Any("error", err))
		return QuestionFailed
	}
	waitsForAction := record.Stage == storage.QuestionForApproval || (action == QuestionAnswer && record.Stage != storage.QuestionAnswered)
	if !found || record.ParkedAt != question.parkedAt || !waitsForAction {
		return QuestionNotFound
	}

	from, note := record.Stage, text
	record.Stage = storage.QuestionAnswered
	switch action {
	case QuestionApprove:
		record.Stage, note = storage.QuestionForExpert, ""
		if text != "" && text != record.Text {
			record.Text = text
			note = "The question was sent to the expert in these words, which the answer is for:\n" + text
		}
	case QuestionReject:
		note = "The question was not sent to the expert. Continue with this guidance:\n" + text
	}
	var answer *storage.IssueAnswer
	if note != "" {
		answer = &storage.IssueAnswer{IssueID: question.issueID, Body: note, AnsweredAt: time.Now().UTC().Format(time.RFC3339)}
	}
	moved, err := o.store.MoveIssueQuestion(ctx, from, record, answer)
	if err != nil {
		log.Error("failed to store the decision on the question", slog.Any("error", err))
		return QuestionFailed
	}
	if !moved {
		return QuestionNotFound
	}
	log.Info("question resolved by the owner", slog.String("action", string(action)))
	o.advanceQuestions(ctx)
	o.notifyObservers()
	return QuestionDone
}
