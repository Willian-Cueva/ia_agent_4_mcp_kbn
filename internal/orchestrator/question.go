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
// open. A pass comments a question that is for the expert and then moves its
// issue to the waiting state, and moves an issue whose question was answered
// back to the state it was asked from, where the released park resumes its
// session. A question the owner still holds leaves the issue in that state,
// where its park keeps it from being dispatched. A pass still running makes
// the call a no-op, since the next tick starts another. Must run on the event
// loop.
func (o *Orchestrator) advanceQuestions(ctx context.Context) {
	questions := o.workflowManager.Config().Questions
	if len(o.openQuestions(questions)) == 0 || !o.questionPass.TryLock() {
		return
	}
	o.settleQuestions(ctx, questions)
	open := o.openQuestions(questions)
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

// ownerHolds reports whether a question at stage waits for the project's
// owner, so the tracker shows nothing of it.
func ownerHolds(stage string) bool {
	return stage == storage.QuestionForApproval || stage == storage.QuestionForOwner
}

// settleQuestions releases the park of each question its owner answered, and
// parks an issue again whose question is held although it is in the waiting
// state, where versions that moved every question left it. Must run on the
// event loop while no pass does: a pass could still move an issue whose park
// was released.
func (o *Orchestrator) settleQuestions(ctx context.Context, questions config.QuestionsConfig) {
	for _, question := range o.openQuestions(questions) {
		log := logging.WithIssue(o.logger, question.issueID, question.identifier)
		record, found, err := o.store.IssueQuestion(ctx, question.issueID)
		if err != nil {
			log.Warn("question not read, retrying on the next poll", slog.Any("error", err))
			continue
		}
		if !found || record.ParkedAt != question.parkedAt {
			continue
		}
		switch {
		case !question.left && record.Stage == storage.QuestionAnswered:
			unparkIssue(ctx, o.state, question.issueID, unparkTriggerAnswered, o.store, log)
		case question.left && ownerHolds(record.Stage) && o.questionsMisplaced.has(question.issueID, question.parkedAt):
			o.questionsMisplaced.set(question.issueID, question.parkedAt, false)
			entry := o.state.ParkReleases[question.issueID]
			entry.ReleasedAt, entry.ReleaseGesture = time.Time{}, ""
			delete(o.state.ParkReleases, question.issueID)
			o.state.Parked[question.issueID] = entry
			if err := o.store.UpsertParkedIssue(ctx, parkedIssueRow(question.issueID, entry)); err != nil {
				log.Error("failed to persist the park of a held question", slog.Any("error", err))
			}
		}
	}
}

// heldInWaitingState reports whether a parked issue was observed in the
// waiting state with a question its owner still holds. That is no release: a
// pass moves the issue back. Must run on the event loop.
func (o *Orchestrator) heldInWaitingState(ctx context.Context, issueID string, entry *ParkedEntry, observed string) bool {
	waiting := o.workflowManager.Config().Questions.State
	if waiting == "" || entry.Reason != parkReasonAgentBlocked || !strings.EqualFold(observed, waiting) {
		return false
	}
	record, found, err := o.store.IssueQuestion(ctx, issueID)
	if err != nil {
		logging.WithIssue(o.logger, issueID, entry.Identifier).Warn("question not read, keeping the park", slog.Any("error", err))
		return true
	}
	return found && record.ParkedAt == entry.ParkedAt.UTC().Format(time.RFC3339) && ownerHolds(record.Stage)
}

// leaveQuestion records the question unless this park already did, posts one
// that is for the expert, and then moves the issue to the waiting state. The
// issue of a question its owner holds stays in the state it was asked from, or
// goes back to it. An issue a person moved elsewhere is left alone.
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
	state, err := o.issueState(ctx, question.issueID)
	if err != nil {
		return err
	}
	if record.Stage != storage.QuestionForExpert {
		if !strings.EqualFold(state, questions.State) {
			return nil
		}
		if err := o.trackerAdapter.TransitionIssue(ctx, question.issueID, question.fromState); err != nil {
			return fmt.Errorf("move back to %q: %w", question.fromState, err)
		}
		logging.WithIssue(o.logger, question.issueID, question.identifier).Info("issue of a held question returned", slog.String("state", question.fromState))
		return nil
	}
	if record.CommentID == "" {
		if !strings.EqualFold(state, question.fromState) && !strings.EqualFold(state, questions.State) {
			return nil
		}
		if err := o.postQuestion(ctx, questions, question, record); err != nil {
			return err
		}
		if state, err = o.issueState(ctx, question.issueID); err != nil {
			return err
		}
	}
	if !strings.EqualFold(state, question.fromState) {
		return nil
	}
	if err := o.trackerAdapter.TransitionIssue(ctx, question.issueID, questions.State); err != nil {
		return fmt.Errorf("move to %q: %w", questions.State, err)
	}
	logging.WithIssue(o.logger, question.issueID, question.identifier).Info("question left", slog.String("waits_for", record.Stage), slog.String("state", questions.State))
	return nil
}

func (o *Orchestrator) issueState(ctx context.Context, issueID string) (string, error) {
	states, err := o.trackerAdapter.FetchIssueStatesByIDs(ctx, []string{issueID})
	if err != nil {
		return "", fmt.Errorf("read the state: %w", err)
	}
	return states[issueID], nil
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
	state, err := o.issueState(ctx, question.issueID)
	if err != nil {
		return err
	}
	waits := strings.EqualFold(state, questions.State)
	o.questionsAway.set(question.issueID, question.parkedAt, !waits)
	if !waits {
		return nil
	}
	switch {
	case record.Stage == storage.QuestionAnswered:
	case record.Stage != storage.QuestionForExpert:
		// The issue has to be parked again before it goes back, or its agent
		// would start without an answer.
		o.questionsMisplaced.set(question.issueID, question.parkedAt, true)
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

// expertAnswered reports whether the question has an answer after it: a comment
// by whom it asks, or by someone they forwarded it to. When any person can
// answer, every comment by one is an answer.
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
	if asked < 0 {
		return false, nil
	}
	replies := slices.DeleteFunc(comments[asked+1:], func(c domain.Comment) bool { return slices.Contains(posted, c.ID) })
	if record.ExpertID == storage.AnyPerson {
		return slices.ContainsFunc(replies, func(c domain.Comment) bool {
			return c.AuthorKind != domain.CommentAuthorBot && c.AuthorKind != domain.CommentAuthorApp
		}), nil
	}
	return answeredAfterForwards(comments[asked].AuthorID, record.ExpertID, replies), nil
}

// answeredAfterForwards reports whether replies, oldest first, answer what
// asker asked expert. A reply that mentions people, and none the question came
// through, forwards it to them instead.
func answeredAfterForwards(asker, expert string, replies []domain.Comment) bool {
	chain := []string{asker, expert}
	for _, reply := range replies {
		// The expert can be the asker's own account.
		at := len(chain) - 1
		for at > 0 && chain[at] != reply.AuthorID {
			at--
		}
		if at == 0 {
			continue
		}
		cameThrough := chain[:at]
		if len(reply.Mentions) == 0 || slices.ContainsFunc(reply.Mentions, func(id string) bool { return slices.Contains(cameThrough, id) }) {
			return true
		}
		for _, id := range reply.Mentions {
			if !slices.Contains(chain, id) {
				chain = append(chain, id)
			}
		}
	}
	return false
}

// questionSet holds questions by issue ID with the park each belongs to. It is
// safe for concurrent use.
type questionSet struct {
	mu    sync.Mutex
	parks map[string]string
}

func (q *questionSet) set(issueID, parkedAt string, in bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !in {
		delete(q.parks, issueID)
		return
	}
	if q.parks == nil {
		q.parks = map[string]string{}
	}
	q.parks[issueID] = parkedAt
}

func (q *questionSet) has(issueID, parkedAt string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.parks[issueID] == parkedAt
}
