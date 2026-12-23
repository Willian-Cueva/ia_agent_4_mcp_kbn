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
	first := storage.IssueQuestion{IssueID: "id-1", ParkedAt: "2026-02-24T21:00:00Z", ExpertID: "u-1", CommentID: "c-1"}
	latest := storage.IssueQuestion{IssueID: "id-1", ParkedAt: "2026-02-24T21:05:00Z", ExpertID: "u-2"}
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
