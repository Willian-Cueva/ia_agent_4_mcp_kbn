package sqlite

import (
	"testing"

	"github.com/sortie-ai/sortie/internal/storage"
)

func TestIssueSession_LatestReplacesEarlier(t *testing.T) {
	t.Parallel()

	s := openTestStore(t)
	migrateOrFatal(t, s)
	ctx := t.Context()

	if got, found, err := s.IssueSession(ctx, "id-1"); err != nil || found {
		t.Fatalf("IssueSession before a record = %+v, %v, %v, want none", got, found, err)
	}
	first := storage.IssueSession{IssueID: "id-1", SessionID: "sess-1", AgentKind: "mock", UpdatedAt: "2026-02-24T21:00:00Z"}
	latest := storage.IssueSession{IssueID: "id-1", SessionID: "sess-2", AgentKind: "other", TemplateID: "fix.md", UpdatedAt: "2026-02-24T21:05:00Z"}
	for _, session := range []storage.IssueSession{first, latest} {
		if err := s.RecordIssueSession(ctx, session); err != nil {
			t.Fatalf("RecordIssueSession(%s): %v", session.SessionID, err)
		}
	}

	got, found, err := s.IssueSession(ctx, "id-1")
	if err != nil || !found || got != latest {
		t.Errorf("IssueSession = %+v, %v, %v, want %+v", got, found, err, latest)
	}
}
