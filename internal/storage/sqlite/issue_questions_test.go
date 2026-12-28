package sqlite

import (
	"testing"

	"github.com/sortie-ai/sortie/internal/storage"
)

func TestIssueQuestion_LatestReplacesEarlier(t *testing.T) {
	t.Parallel()

	s := openTestStore(t)
	migrateOrFatal(t, s)
	ctx := t.Context()

	if got, found, err := s.IssueQuestion(ctx, "id-1"); err != nil || found {
		t.Fatalf("IssueQuestion before a record = %+v, %v, %v, want none", got, found, err)
	}
	first := storage.IssueQuestion{IssueID: "id-1", ParkedAt: "2026-02-24T21:00:00Z", Stage: storage.QuestionForExpert, Text: "One?", ExpertID: "u-1", CommentID: "c-1"}
	latest := storage.IssueQuestion{IssueID: "id-1", ParkedAt: "2026-02-24T21:05:00Z", Stage: storage.QuestionForApproval, Text: "Two?"}
	for _, question := range []storage.IssueQuestion{first, latest} {
		if err := s.RecordIssueQuestion(ctx, question); err != nil {
			t.Fatalf("RecordIssueQuestion: %v", err)
		}
	}

	got, found, err := s.IssueQuestion(ctx, "id-1")
	if err != nil || !found || got != latest {
		t.Errorf("IssueQuestion = %+v, %v, %v, want %+v", got, found, err, latest)
	}
}

func TestMoveIssueQuestion_OnlyFromTheExpectedStage(t *testing.T) {
	t.Parallel()

	s := openTestStore(t)
	migrateOrFatal(t, s)
	ctx := t.Context()
	held := storage.IssueQuestion{IssueID: "id-1", ParkedAt: "2026-02-24T21:00:00Z", Stage: storage.QuestionForApproval, Text: "One?"}
	if err := s.RecordIssueQuestion(ctx, held); err != nil {
		t.Fatal(err)
	}
	answer := storage.IssueAnswer{IssueID: "id-1", Body: "Yes", AnsweredAt: "2026-02-24T21:06:00Z"}
	move := func(from, parkedAt string) bool {
		t.Helper()
		to := held
		to.ParkedAt, to.Stage = parkedAt, storage.QuestionAnswered
		moved, err := s.MoveIssueQuestion(ctx, from, to, &answer)
		if err != nil {
			t.Fatal(err)
		}
		return moved
	}

	if move(storage.QuestionForOwner, held.ParkedAt) || move(storage.QuestionForApproval, "2026-02-24T22:00:00Z") {
		t.Error("a question moved from another stage or park")
	}
	if answers, err := s.ListIssueAnswers(ctx, "id-1"); err != nil || len(answers) != 0 {
		t.Errorf("answers of refused moves = %+v, %v, want none", answers, err)
	}
	if !move(storage.QuestionForApproval, held.ParkedAt) || move(storage.QuestionForApproval, held.ParkedAt) {
		t.Error("want the question to move exactly once")
	}
	if err := s.RecordQuestionComment(ctx, "id-1", held.ParkedAt, "u-1", "c-1"); err != nil {
		t.Fatal(err)
	}

	got, _, err := s.IssueQuestion(ctx, "id-1")
	want := storage.IssueQuestion{IssueID: "id-1", ParkedAt: held.ParkedAt, Stage: storage.QuestionAnswered, Text: "One?", ExpertID: "u-1", CommentID: "c-1"}
	if err != nil || got != want {
		t.Errorf("question = %+v, %v, want %+v", got, err, want)
	}
	answers, err := s.ListIssueAnswers(ctx, "id-1")
	if err != nil || len(answers) != 1 || answers[0].Body != "Yes" || answers[0].ID == 0 {
		t.Errorf("answers = %+v, %v, want the one of the move", answers, err)
	}
}

func TestIssueQuestion_FromBeforeStagesIsForTheExpert(t *testing.T) {
	t.Parallel()

	s := openTestStore(t)
	migrateOrFatal(t, s)
	if _, err := s.db.ExecContext(t.Context(), `INSERT INTO issue_questions (issue_id, parked_at, expert_id, comment_id) VALUES ('id-1', 'p', 'u', 'c')`); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.IssueQuestion(t.Context(), "id-1"); err != nil || got.Stage != storage.QuestionForExpert {
		t.Errorf("question = %+v, %v, want the expert stage", got, err)
	}
}
