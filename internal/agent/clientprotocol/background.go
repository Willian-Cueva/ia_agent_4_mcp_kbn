package clientprotocol

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/sortie-ai/sortie/internal/agent/agentcore"
	"github.com/sortie-ai/sortie/internal/agent/clientprotocol/usagesource"
	"github.com/sortie-ai/sortie/internal/agent/jsonrpc"
	"github.com/sortie-ai/sortie/internal/agent/usage"
	"github.com/sortie-ai/sortie/internal/domain"
)

const (
	backgroundWaitNotice = "the agent ended its answer while work it started in the background still runs; the turn waits for it"

	// backgroundResultPrompt asks for the rest of the turn once every child
	// session ended. The runtime hands the results to the session on its own,
	// and the prompt gives that work an answer the turn can end on.
	backgroundResultPrompt = "The work you started in the background has ended. Read its results, finish what depends on them, and end your turn only when nothing you started is still running. If you already wrote down the outcome of the task, in a status file or a note, check it against those results and correct it when it is no longer true."
)

// backgroundWork is what the runtime reported of the child sessions it runs
// beside the session. It outlives a turn, because a child does too, and is read
// and written only by the pump goroutine.
type backgroundWork struct {
	running []string

	// unread holds the ended children whose result the session may not have
	// read yet.
	unread []string
}

func (b *backgroundWork) pending() bool {
	return len(b.running) > 0 || len(b.unread) > 0
}

func (b *backgroundWork) note(child usagesource.ChildActivity, inTurn bool) {
	switch child.State {
	case usagesource.ChildRunning:
		// A start outside a turn can only be history the runtime replays, whose
		// end may never be reported.
		if inTurn {
			b.running = appendNew(b.running, child.Session)
		}
	case usagesource.ChildCompleted, usagesource.ChildFailed:
		b.running = without(b.running, child.Session)
		if child.Direct {
			b.unread = appendNew(b.unread, child.Session)
		}
	}
}

func without(list []string, value string) []string {
	var kept []string
	for _, member := range list {
		if member != value {
			kept = append(kept, member)
		}
	}
	return kept
}

// observeChildActivity records what a notification shows of a child session,
// shows the turn the activity, so a turn that waits for a working child does
// not look stalled, and ends the wait once no child runs.
func (p *pumpState) observeChildActivity(child usagesource.ChildActivity) {
	turn := p.activeTurn
	p.background.note(child, turn != nil)
	if turn == nil {
		return
	}
	turn.children.noteActivity(child)
	p.publishOrQueue(domain.AgentEvent{Type: domain.EventOtherMessage, Timestamp: time.Now().UTC()})
	if turn.awaitingBackground && turn.pendingEnd == turnEndNone && len(p.background.running) == 0 {
		p.promptForBackgroundResults(turn)
	}
}

// holdForBackground keeps turn open when its prompt was answered as finished
// while a child session still runs, or ended without the session having read
// its result. It reports whether the turn stays open. Any other ending is
// final, and so is one the client already forced.
func (p *pumpState) holdForBackground(turn *activeTurn, msg *jsonrpc.Message) bool {
	if msg.Error != nil || turn.pendingEnd != turnEndNone || turn.refusal != nil || p.streamEnded || !p.background.pending() {
		return false
	}
	var resp promptResponse
	if err := json.Unmarshal(msg.Result, &resp); err != nil || resp.StopReason != stopReasonEndTurn {
		return false
	}
	if p.ledger != nil && p.declaration.PromptSpend != nil {
		turn.addPromptSpend(p.declaration.PromptSpend(msg.Result))
	}

	p.flushAgentMessage()
	if len(p.background.running) == 0 {
		p.promptForBackgroundResults(turn)
		return true
	}
	turn.awaitingBackground = true
	turn.awaitedID = jsonrpc.ID{}
	p.state.logger.Info("turn waits for background work of the agent", slog.Int("child_sessions", len(p.background.running)))
	agentcore.EmitNotification(p.publishOrQueue, backgroundWaitNotice)
	return true
}

func (p *pumpState) promptForBackgroundResults(turn *activeTurn) {
	turn.awaitingBackground = false
	p.background.unread = nil
	id, err := p.state.conn.SendRequest(methodSessionPrompt, promptRequest{
		SessionID: sessionId(p.sessionID),
		Prompt:    []contentBlock{textContentBlock(backgroundResultPrompt)},
	})
	if err != nil {
		p.recoverThenFinalize(agentcore.TurnEvidence{
			Terminal:          agentcore.TerminalFailure,
			TerminalErrorKind: domain.ErrPortExit,
			TerminalMessage:   promptSendFailedMessage,
			Cause:             err,
		})
		return
	}
	turn.awaitedID = id
}

// addPromptSpend adds the live reading of one answered prompt of a turn that
// goes on.
func (t *activeTurn) addPromptSpend(live *usage.SpendReading) {
	if t.extraPrompts == 0 {
		t.promptSpend = live
	} else {
		t.promptSpend = addReadings(t.promptSpend, live)
	}
	t.extraPrompts++
}

// turnSpend returns the live reading a turn of several prompts settles on and
// the one that stands in when the records cannot be read. A reading that counts
// one prompt misses what the session did between two of them, so the records
// settle such a turn, and the sum of the readings is only its lower bound.
func (p *pumpState) turnSpend(turn *activeTurn, live *usage.SpendReading) *usage.SpendReading {
	if turn.extraPrompts == 0 || p.declaration.Live.Spend.Shape != usage.SpendPerTurn {
		return live
	}
	turn.addPromptSpend(live)
	return nil
}

// addReadings sums the counts of two readings. A count either one leaves
// unknown is unknown in the sum.
func addReadings(a, b *usage.SpendReading) *usage.SpendReading {
	if a == nil || b == nil {
		return nil
	}
	sum := usage.SpendReading{
		Input:      addCounts(a.Input, b.Input),
		Output:     addCounts(a.Output, b.Output),
		CacheRead:  addCounts(a.CacheRead, b.CacheRead),
		CacheWrite: addCounts(a.CacheWrite, b.CacheWrite),
		Reasoning:  addCounts(a.Reasoning, b.Reasoning),
	}
	if a.Model == b.Model {
		sum.Model = a.Model
	}
	return &sum
}

func addCounts(a, b *int64) *int64 {
	if a == nil || b == nil {
		return nil
	}
	sum := *a + *b
	return &sum
}
