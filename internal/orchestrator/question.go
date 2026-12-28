package orchestrator

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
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
	statement  string
	left       bool // the issue was seen outside fromState since the park
}

// routeQuestion returns the question in the statement of a run that ended
// blocked and the stage it starts at. The first line of the statement says
// whether it is a business question; anything else is a technical one, which
// never goes to the expert. It returns an empty text when there is no question
// to leave, and the issue only waits under the parking label.
func routeQuestion(questions config.QuestionsConfig, tracker domain.TrackerAdapter, statement string) (stage, text string) {
	if questions.State == "" {
		return "", ""
	}
	if questions.Mode == "" {
		if _, mentions := tracker.(domain.UserMentioner); !mentions {
			return "", ""
		}
		return storage.QuestionForExpert, statement
	}
	text = strings.TrimSpace(statement)
	first, rest, _ := strings.Cut(text, "\n")
	kind := strings.ToLower(strings.TrimSpace(first))
	if kind == "business" || kind == "technical" {
		text = strings.TrimSpace(rest)
	}
	switch {
	case questions.Mode == config.QuestionsOwner:
		return storage.QuestionForExpert, text
	case kind != "business":
		return storage.QuestionForOwner, text
	case questions.Mode == config.QuestionsDirect:
		return storage.QuestionForExpert, text
	default:
		return storage.QuestionForApproval, text
	}
}

// leavesQuestion reports whether a run that ended blocked with statement asks
// somebody instead of only waiting under the parking label.
func leavesQuestion(questions config.QuestionsConfig, tracker domain.TrackerAdapter, statement string) bool {
	_, text := routeQuestion(questions, tracker, statement)
	return text != ""
}

// openQuestions returns the parks agents left with a question, in issue ID
// order. Must run on the event loop.
func (o *Orchestrator) openQuestions(questions config.QuestionsConfig) []openQuestion {
	var open []openQuestion
	for _, parks := range []struct {
		entries map[string]*ParkedEntry
		left    bool
	}{{o.state.Parked, false}, {o.state.ParkReleases, true}} {
		for _, issueID := range slices.Sorted(maps.Keys(parks.entries)) {
			entry := parks.entries[issueID]
			// A park without a state would take the waiting state as its own
			// and never be released; the next observation fills it.
			if entry.Reason != parkReasonAgentBlocked || entry.ParkedState == "" || !leavesQuestion(questions, o.trackerAdapter, entry.Statement) {
				continue
			}
			open = append(open, openQuestion{
				issueID:    issueID,
				identifier: entry.Identifier,
				parkedAt:   entry.ParkedAt.UTC().Format(time.RFC3339),
				fromState:  entry.ParkedState,
				statement:  entry.Statement,
				left:       parks.left,
			})
		}
	}
	return open
}

// advanceQuestions starts one detached pass over the questions agents left
// open. A pass moves an issue its question is new for to the waiting state,
// comments when the question is for the expert, and moves an issue whose
// question was answered back to the state it was asked from, where the
// released park resumes its session. The park itself keeps the issue from
// being dispatched until it leaves that state. A pass still running makes the
// call a no-op, since the next tick starts another. Must run on the event loop.
func (o *Orchestrator) advanceQuestions(ctx context.Context) {
	questions := o.workflowManager.Config().Questions
	open := o.openQuestions(questions)
	if len(open) == 0 || !o.questionPass.TryLock() {
		return
	}
	o.state.TrackerOpsWg.Go(func() {
		defer o.questionPass.Unlock()
		passCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), questionPassTimeout)
		defer cancel()
		for _, question := range open {
			step := o.leaveQuestion
			if question.left {
				step = o.followQuestion
			}
			if err := step(passCtx, questions, question); err != nil {
				logging.WithIssue(o.logger, question.issueID, question.identifier).Warn("question not advanced, retrying on the next poll", slog.Any("error", err))
			}
		}
	})
}

// leaveQuestion records the question unless this park already did, posts one
// that is for the expert, and moves the issue to the waiting state. An issue a
// person moved meanwhile is left alone.
func (o *Orchestrator) leaveQuestion(ctx context.Context, questions config.QuestionsConfig, question openQuestion) error {
	record, found, err := o.store.IssueQuestion(ctx, question.issueID)
	if err != nil {
		return err
	}
	if !found || record.ParkedAt != question.parkedAt {
		stage, text := routeQuestion(questions, o.trackerAdapter, question.statement)
		record = storage.IssueQuestion{IssueID: question.issueID, ParkedAt: question.parkedAt, Stage: stage, Text: text}
		if err := o.store.RecordIssueQuestion(ctx, record); err != nil {
			return err
		}
	}
	if record.Stage == storage.QuestionForExpert && record.CommentID == "" {
		if err := o.postQuestion(ctx, questions, question, record); err != nil {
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
	logging.WithIssue(o.logger, question.issueID, question.identifier).Info("question left", slog.String("waits_for", record.Stage), slog.String("state", questions.State))
	return nil
}

// postQuestion comments the question. It records whom it asks before it
// comments, so a comment whose identity was never recorded is looked for
// instead of posted twice.
func (o *Orchestrator) postQuestion(ctx context.Context, questions config.QuestionsConfig, question openQuestion, record storage.IssueQuestion) error {
	text := record.Text
	if text == "" {
		text = question.statement
	}
	comment := func() (string, error) { return o.trackerAdapter.CommentIssue(ctx, question.issueID, text) }
	asked := storage.AnyPerson
	if mentioner, ok := o.trackerAdapter.(domain.UserMentioner); ok && questions.Expert != "" {
		expert, err := mentioner.FindUser(ctx, questions.Expert)
		if err != nil {
			return fmt.Errorf("find the expert: %w", err)
		}
		asked = expert.ID
		comment = func() (string, error) { return mentioner.CommentMentioning(ctx, question.issueID, expert, text) }
	}
	commentID := ""
	if record.ExpertID != "" {
		comments, err := o.trackerAdapter.FetchIssueComments(ctx, question.issueID)
		if err != nil {
			return fmt.Errorf("look for the question: %w", err)
		}
		for _, comment := range comments {
			if strings.Contains(comment.Body, text) {
				commentID = comment.ID
			}
		}
	}
	if commentID == "" {
		if err := o.store.RecordQuestionComment(ctx, question.issueID, question.parkedAt, asked, ""); err != nil {
			return err
		}
		var err error
		if commentID, err = comment(); err != nil {
			return fmt.Errorf("comment: %w", err)
		}
	}
	if err := o.store.AddPostedComment(ctx, question.issueID, commentID); err != nil {
		return err
	}
	return o.store.RecordQuestionComment(ctx, question.issueID, question.parkedAt, asked, commentID)
}

// followQuestion posts a question that was approved, and moves the issue back
// once it is answered. An issue a person already moved elsewhere is left
// alone.
func (o *Orchestrator) followQuestion(ctx context.Context, questions config.QuestionsConfig, question openQuestion) error {
	record, found, err := o.store.IssueQuestion(ctx, question.issueID)
	if err != nil {
		return err
	}
	if !found || record.ParkedAt != question.parkedAt {
		return nil
	}
	states, err := o.trackerAdapter.FetchIssueStatesByIDs(ctx, []string{question.issueID})
	if err != nil {
		return fmt.Errorf("read the state: %w", err)
	}
	waits := strings.EqualFold(states[question.issueID], questions.State)
	o.questionsAway.set(question.issueID, question.parkedAt, !waits)
	if !waits {
		return nil
	}
	switch {
	case record.Stage == storage.QuestionAnswered:
	case record.Stage != storage.QuestionForExpert:
		return nil
	case record.CommentID == "":
		return o.postQuestion(ctx, questions, question, record)
	default:
		answered, err := o.expertAnswered(ctx, record)
		if err != nil || !answered {
			return err
		}
	}
	if err := o.trackerAdapter.TransitionIssue(ctx, question.issueID, question.fromState); err != nil {
		return fmt.Errorf("move back to %q: %w", question.fromState, err)
	}
	o.questionsAway.set(question.issueID, question.parkedAt, true)
	logging.WithIssue(o.logger, question.issueID, question.identifier).Info("question answered, issue returned", slog.String("state", question.fromState))
	return nil
}

// expertAnswered reports whether whom the question asks commented after it.
func (o *Orchestrator) expertAnswered(ctx context.Context, record storage.IssueQuestion) (bool, error) {
	comments, err := o.trackerAdapter.FetchIssueComments(ctx, record.IssueID)
	if err != nil {
		return false, fmt.Errorf("read the comments: %w", err)
	}
	// The expert's account may be the one Sortie itself comments with.
	posted, err := o.store.ListPostedComments(ctx, record.IssueID)
	if err != nil {
		return false, err
	}
	asked := slices.IndexFunc(comments, func(c domain.Comment) bool { return c.ID == record.CommentID })
	return asked >= 0 && slices.ContainsFunc(comments[asked+1:], func(c domain.Comment) bool {
		byAsked := c.AuthorID == record.ExpertID
		if record.ExpertID == storage.AnyPerson {
			byAsked = c.AuthorKind != domain.CommentAuthorBot && c.AuthorKind != domain.CommentAuthorApp
		}
		return byAsked && !slices.Contains(posted, c.ID)
	}), nil
}

// awayQuestions holds the questions whose issue was last seen outside the
// waiting state, by issue ID with the park each belongs to. It is safe for
// concurrent use.
type awayQuestions struct {
	mu    sync.Mutex
	parks map[string]string
}

func (a *awayQuestions) set(issueID, parkedAt string, away bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !away {
		delete(a.parks, issueID)
		return
	}
	if a.parks == nil {
		a.parks = map[string]string{}
	}
	a.parks[issueID] = parkedAt
}

func (a *awayQuestions) has(issueID, parkedAt string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.parks[issueID] == parkedAt
}
