package sqlite

import (
	"slices"
	"testing"

	"github.com/sortie-ai/sortie/internal/storage"
)

func TestIssuePublishes(t *testing.T) {
	t.Parallel()

	s := openTestStore(t)
	migrateOrFatal(t, s)
	ctx := t.Context()

	first := storage.IssuePublish{IssueID: "id-1", ParkedAt: "2026-02-24T21:00:00Z", Merge: "abc", PushedAt: "2026-02-24T21:01:00Z"}
	latest := first
	latest.Failures, latest.Reason, latest.Stopped = 2, "CI failed", true
	other := storage.IssuePublish{IssueID: "id-2", Failures: 1}
	for _, publish := range []storage.IssuePublish{other, first, latest} {
		if err := s.RecordIssuePublish(ctx, publish); err != nil {
			t.Fatalf("RecordIssuePublish: %v", err)
		}
	}
	got, err := s.ListIssuePublishes(ctx)
	if want := []storage.IssuePublish{latest, other}; err != nil || !slices.Equal(got, want) {
		t.Errorf("ListIssuePublishes = %+v, %v, want %+v", got, err, want)
	}
	if err := s.DeleteIssuePublish(ctx, "id-1"); err != nil {
		t.Fatalf("DeleteIssuePublish: %v", err)
	}
	if got, err := s.ListIssuePublishes(ctx); err != nil || !slices.Equal(got, []storage.IssuePublish{other}) {
		t.Errorf("after the delete = %+v, %v", got, err)
	}
}
