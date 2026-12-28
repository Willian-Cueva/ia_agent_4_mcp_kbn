package orchestrator

import (
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
)

// The comment that reports the end of a session is another way to the issue,
// which must not carry a question somebody has to see first.
func TestStopCommentLeavesOutARoutedQuestion(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		questions config.QuestionsConfig
		statement string
		want      int // comments that carry the question
	}{
		{"review business", reviewFirst, "business\nSECRET", 0},
		{"review technical", reviewFirst, "technical\nSECRET", 0},
		{"review unclassified", reviewFirst, "SECRET", 0},
		{"direct technical", sendDirect, "technical\nSECRET", 0},
		{"direct unclassified", sendDirect, "SECRET", 0},
		{"direct business", sendDirect, "business\nSECRET", 1},
		{"no mode", askWillian, "SECRET", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := newQuestionScene(t, tt.questions)
			s.wm.config.Tracker.Comments.OnCompletion = true
			s.wm.config.Notifications.Backends = []config.NotificationBackend{{
				Kind:   domain.TrackerCommentKind,
				Events: []domain.EventType{domain.EventSessionStopped},
			}}
			s.exitBlocked(tt.statement)

			stops, questions := 0, 0
			for _, comment := range s.board.comments {
				if strings.Contains(comment.Body, "agent signaled: blocked") {
					stops++
				}
				if strings.Contains(comment.Body, "SECRET") {
					questions++
				}
			}
			if stops != 1 || questions != tt.want {
				t.Errorf("%d stop comments and %d with the question, want 1 and %d: %+v", stops, questions, tt.want, s.board.comments)
			}
		})
	}
}
