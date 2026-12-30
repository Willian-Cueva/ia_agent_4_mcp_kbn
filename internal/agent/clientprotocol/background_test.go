package clientprotocol

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/agent/clientprotocol/usagesource"
	"github.com/sortie-ai/sortie/internal/agent/usage"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/waittest"
)

const childToolCallLine = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-test","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"write status","kind":"execute","status":"pending"}}}`

func childStatusLine(status string) string {
	return `{"jsonrpc":"2.0","method":"vendor/child","params":{"status":"` + status + `"}}`
}

// childStatusDeclaration reads vendor/child notifications as the status of one
// child session.
func childStatusDeclaration() usagesource.Declaration {
	return usagesource.Declaration{
		TurnNotification: func(_, method string, params json.RawMessage) usagesource.TurnSignal {
			var fields struct {
				Status string `json:"status"`
			}
			if method != "vendor/child" || json.Unmarshal(params, &fields) != nil {
				return usagesource.TurnSignal{}
			}
			child := &usagesource.ChildActivity{Session: "child-1", Direct: true}
			switch fields.Status {
			case "running":
				child.State = usagesource.ChildRunning
			case "completed":
				child.State = usagesource.ChildCompleted
			case "failed":
				child.State = usagesource.ChildFailed
			}
			return usagesource.TurnSignal{Child: child}
		},
	}
}

type backgroundTurn struct {
	state     *sessionState
	out       *outboundReader
	in        io.Writer
	events    chan domain.AgentEvent
	outcomeCh <-chan turnOutcome
}

func startBackgroundTurn(ctx context.Context, t *testing.T) (*backgroundTurn, json.RawMessage) {
	t.Helper()
	state, out, in := newDeclaredSession(t, childStatusDeclaration(), nil)
	b := &backgroundTurn{state: state, out: out, in: in, events: make(chan domain.AgentEvent, 256)}
	b.outcomeCh = runTurnAsyncCtx(ctx, state, domain.RunTurnParams{Prompt: "go", OnEvent: func(e domain.AgentEvent) { b.events <- e }})
	return b, out.awaitMethod(t, methodSessionPrompt)
}

func (b *backgroundTurn) awaitHold(t *testing.T) {
	t.Helper()
	for {
		if e := waittest.Receive(t, b.events, "the notice that the turn waits"); strings.Contains(e.Message, "background") {
			return
		}
	}
}

func (b *backgroundTurn) assertRunning(t *testing.T) {
	t.Helper()
	select {
	case got := <-b.outcomeCh:
		t.Fatalf("turn ended with %+v, %v, want it held", got.result, got.err)
	default:
	}
}

func (b *backgroundTurn) assertCompleted(t *testing.T) {
	t.Helper()
	got := waittest.Receive(t, b.outcomeCh, "turn outcome")
	if got.err != nil || got.result.ExitReason != domain.EventTurnCompleted {
		t.Fatalf("RunTurn() = %q, %v, want %q", got.result.ExitReason, got.err, domain.EventTurnCompleted)
	}
}

func TestTurnWaitsForBackgroundChild(t *testing.T) {
	t.Parallel()

	for _, ended := range []string{"completed", "failed"} {
		t.Run(ended, func(t *testing.T) {
			t.Parallel()

			b, first := startBackgroundTurn(t.Context(), t)
			sendLine(t, b.in, childStatusLine("running"))
			respondLine(t, b.in, first, promptResponse{StopReason: stopReasonEndTurn})
			b.awaitHold(t)
			b.assertRunning(t)

			sendLine(t, b.in, childStatusLine(ended))
			second := b.out.awaitMethod(t, methodSessionPrompt)
			b.assertRunning(t)
			respondLine(t, b.in, second, promptResponse{StopReason: stopReasonEndTurn})
			b.assertCompleted(t)
		})
	}
}

func TestTurnWaitsAgainForChildStartedByFollowUp(t *testing.T) {
	t.Parallel()

	b, id := startBackgroundTurn(t.Context(), t)
	for range 2 {
		sendLine(t, b.in, childStatusLine("running"))
		respondLine(t, b.in, id, promptResponse{StopReason: stopReasonEndTurn})
		b.awaitHold(t)
		sendLine(t, b.in, childStatusLine("completed"))
		id = b.out.awaitMethod(t, methodSessionPrompt)
	}
	respondLine(t, b.in, id, promptResponse{StopReason: stopReasonEndTurn})
	b.assertCompleted(t)
}

// A child that ends while the agent still works is only settled by a later step
// of the agent: without one, its result may still be waiting to be read.
func TestChildEndedDuringThePrompt(t *testing.T) {
	t.Parallel()

	t.Run("followed by a tool call ends the turn", func(t *testing.T) {
		t.Parallel()

		b, id := startBackgroundTurn(t.Context(), t)
		sendLine(t, b.in, childStatusLine("running"))
		sendLine(t, b.in, childStatusLine("completed"))
		sendLine(t, b.in, childToolCallLine)
		respondLine(t, b.in, id, promptResponse{StopReason: stopReasonEndTurn})
		b.assertCompleted(t)
	})

	t.Run("followed by nothing prompts once more", func(t *testing.T) {
		t.Parallel()

		b, id := startBackgroundTurn(t.Context(), t)
		sendLine(t, b.in, childStatusLine("running"))
		sendLine(t, b.in, childStatusLine("completed"))
		respondLine(t, b.in, id, promptResponse{StopReason: stopReasonEndTurn})
		respondLine(t, b.in, b.out.awaitMethod(t, methodSessionPrompt), promptResponse{StopReason: stopReasonEndTurn})
		b.assertCompleted(t)
	})
}

func TestTurnThatDidNotCompleteWaitsForNoChild(t *testing.T) {
	t.Parallel()

	b, id := startBackgroundTurn(t.Context(), t)
	sendLine(t, b.in, childStatusLine("running"))
	respondLine(t, b.in, id, promptResponse{StopReason: stopReasonMaxTokens})
	if got := waittest.Receive(t, b.outcomeCh, "turn outcome"); got.result.ExitReason == domain.EventTurnCompleted {
		t.Errorf("ExitReason = %q, want a failure", got.result.ExitReason)
	}
}

func TestCancelEndsTurnWaitingForBackgroundChild(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b, id := startBackgroundTurn(ctx, t)
	sendLine(t, b.in, childStatusLine("running"))
	respondLine(t, b.in, id, promptResponse{StopReason: stopReasonEndTurn})
	b.awaitHold(t)

	cancel()
	b.out.awaitMethod(t, methodSessionCancel)
	if got := waittest.Receive(t, b.outcomeCh, "turn outcome"); got.result.ExitReason != domain.EventTurnCancelled {
		t.Errorf("ExitReason = %q, want %q", got.result.ExitReason, domain.EventTurnCancelled)
	}
}

func TestChildActivityReachesTheTurnAsEvents(t *testing.T) {
	t.Parallel()

	b, id := startBackgroundTurn(t.Context(), t)
	sendLine(t, b.in, childStatusLine("running"))
	respondLine(t, b.in, id, promptResponse{StopReason: stopReasonEndTurn})
	for {
		if e := waittest.Receive(t, b.events, "an event for the child's activity"); e.Type == domain.EventOtherMessage {
			return
		}
	}
}

// A live reading that counts one prompt misses what the session did between
// two prompts of a turn, which only the records hold.
func TestTurnOfSeveralPromptsSettlesOnRecords(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		readErr         error
		wantInput       int64
		wantUnaccounted bool
	}{
		{"records read", nil, 600, false},
		{"records unreadable", errors.New("export failed"), 200, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			live := spendReading(100, 10, 0, "", "")
			declaration := scriptedSpendDeclaration(&live, nil, nil)
			declaration.ReadRecords = func(_ context.Context, rt usagesource.PullRuntime) (usagesource.Records, error) {
				if tt.readErr != nil || rt.SessionID() != "sess-test" {
					return usagesource.Records{}, tt.readErr
				}
				return usagesource.Records{Spend: []usage.SpendReading{
					spendReading(100, 10, 0, "m", "a"), spendReading(400, 40, 0, "m", "between"), spendReading(100, 10, 0, "m", "b"),
				}}, nil
			}
			declaration.Live.Spend.Shape = usage.SpendPerTurn
			declaration.TurnNotification = childStatusDeclaration().TurnNotification
			state, out, in := newDeclaredSession(t, declaration, mustLedger(t, declaration, usage.RecordsRead{OK: true, ChildrenOK: true}))

			outcomeCh := runTurnAsync(state, domain.RunTurnParams{Prompt: "go", OnEvent: func(domain.AgentEvent) {}})
			first := out.awaitMethod(t, methodSessionPrompt)
			sendLine(t, in, childStatusLine("running"))
			respondLine(t, in, first, promptResponse{StopReason: stopReasonEndTurn})
			sendLine(t, in, childStatusLine("completed"))
			respondLine(t, in, out.awaitMethod(t, methodSessionPrompt), promptResponse{StopReason: stopReasonEndTurn})

			got := waittest.Receive(t, outcomeCh, "turn outcome")
			if got.err != nil {
				t.Fatalf("RunTurn() error = %v, want nil", got.err)
			}
			if got.result.Usage.InputTokens != tt.wantInput {
				t.Errorf("Usage.InputTokens = %d, want %d", got.result.Usage.InputTokens, tt.wantInput)
			}
			if got.result.SpendUnaccounted != tt.wantUnaccounted {
				t.Errorf("SpendUnaccounted = %t, want %t", got.result.SpendUnaccounted, tt.wantUnaccounted)
			}
		})
	}
}

// The caller bounds a turn with the deadline of its context, which is what ends
// the wait for a child that never reports its end.
func TestDeadlineEndsHeldTurn(t *testing.T) {
	t.Parallel()

	for _, stage := range []string{"child still runs", "follow-up unanswered"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()

			ctx, expire := context.WithCancelCause(t.Context())
			defer expire(nil)
			b, id := startBackgroundTurn(ctx, t)
			sendLine(t, b.in, childStatusLine("running"))
			respondLine(t, b.in, id, promptResponse{StopReason: stopReasonEndTurn})
			b.awaitHold(t)
			if stage == "follow-up unanswered" {
				sendLine(t, b.in, childStatusLine("completed"))
				id = b.out.awaitMethod(t, methodSessionPrompt)
			}

			expire(context.DeadlineExceeded)
			b.out.awaitMethod(t, methodSessionCancel)
			if stage == "follow-up unanswered" {
				respondLine(t, b.in, id, promptResponse{StopReason: "cancelled"})
			}
			if got := waittest.Receive(t, b.outcomeCh, "turn outcome"); got.result.ExitReason == domain.EventTurnCompleted {
				t.Errorf("ExitReason = %q, want the turn cut short", got.result.ExitReason)
			}
		})
	}
}
