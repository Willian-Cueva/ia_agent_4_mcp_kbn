package trello

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/adaptertest"
	"github.com/sortie-ai/sortie/internal/domain"
)

func TestFetchIssueByIDAndComments(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()

	issue, err := a.FetchIssueByID(ctx, hexID(0x11))
	if err != nil {
		t.Fatalf("FetchIssueByID: %v", err)
	}
	adaptertest.AssertIssueNormalized(t, issue)
	if len(issue.Comments) != 2 || issue.Comments[0].Body != "First comment" || issue.Comments[1].Body != "Second comment" {
		t.Fatalf("comments = %+v, want oldest first", issue.Comments)
	}
	adaptertest.AssertCommentsAscending(t, issue.Comments)
	if issue.Comments[0].AuthorID != hexID(0x31) || issue.Comments[0].Author != "Me Myself" {
		t.Errorf("comment author = %+v, want author id of the credential member", issue.Comments[0])
	}
	if issue.Comments[1].AuthorID != hexID(0x32) {
		t.Errorf("second comment AuthorID = %q, want hexID(0x32)", issue.Comments[1].AuthorID)
	}

	byShort, err := a.FetchIssueByID(ctx, "aaAA1111")
	if err != nil {
		t.Fatalf("FetchIssueByID by shortLink: %v", err)
	}
	if byShort.ID != hexID(0x11) {
		t.Errorf("byShort ID = %q, want %s", byShort.ID, hexID(0x11))
	}

	comments, err := a.FetchIssueComments(ctx, hexID(0x12))
	if err != nil {
		t.Fatalf("FetchIssueComments: %v", err)
	}
	adaptertest.AssertEmptyNonNil(t, comments, "FetchIssueComments")

	_, err = a.FetchIssueByID(ctx, hexID(0xee))
	assertKind(t, err, domain.ErrTrackerNotFound)
	_, err = a.FetchIssueComments(ctx, hexID(0xee))
	assertKind(t, err, domain.ErrTrackerNotFound)
}

func TestCommentIssue(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()

	id, err := a.CommentIssue(ctx, hexID(0x12), "hello trello")
	if err != nil {
		t.Fatalf("CommentIssue: %v", err)
	}
	if id == "" {
		t.Fatal("CommentIssue returned empty id")
	}
	if got := f.countRequests(http.MethodPost, "/1/cards/"+hexID(0x12)+"/actions/comments"); got != 1 {
		t.Errorf("comment create requests = %d, want exactly 1", got)
	}
	comments, err := a.FetchIssueComments(ctx, hexID(0x12))
	if err != nil {
		t.Fatalf("FetchIssueComments: %v", err)
	}
	adaptertest.AssertPostedCommentListed(t, id, comments)
	if len(comments) != 1 || comments[0].Body != "hello trello" {
		t.Errorf("comments = %+v, want the posted text exactly once", comments)
	}
	assertNoCredentialInRequests(t, f)
}

func TestCommentIssue_FailedWriteNotDuplicated(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	f.setFailCommentStatus(http.StatusInternalServerError)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()

	before := f.actionCount(hexID(0x12))
	id, err := a.CommentIssue(ctx, hexID(0x12), "should not land twice")
	assertKind(t, err, domain.ErrTrackerTransport)
	if id != "" {
		t.Errorf("id = %q, want empty on failure", id)
	}
	if got := f.actionCount(hexID(0x12)); got != before {
		t.Errorf("action count = %d, want %d (no duplicate comment)", got, before)
	}
}

func TestCommentIssue_MissingIDInResponse(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	f.setOmitCommentID(true)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))

	id, err := a.CommentIssue(context.Background(), hexID(0x12), "no id back")
	assertKind(t, err, domain.ErrTrackerPayload)
	if id != "" {
		t.Errorf("id = %q, want empty", id)
	}
}

func TestTransitionIssue(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()

	if err := a.TransitionIssue(ctx, hexID(0x11), "in progress"); err != nil {
		t.Fatalf("TransitionIssue: %v", err)
	}
	if got := f.cardListID(hexID(0x11)); got != hexID(0x03) {
		t.Errorf("card list = %s, want In Progress list %s", got, hexID(0x03))
	}
	var putFound bool
	for _, r := range f.snapshotRequests() {
		if r.Method == http.MethodPut && strings.HasPrefix(r.Path, "/1/cards/") && strings.Contains(r.Body, hexID(0x03)) {
			putFound = true
		}
	}
	if !putFound {
		t.Errorf("no PUT /cards request moved the card to the In Progress list; requests = %+v", f.snapshotRequests())
	}

	// Already there: a second transition to the same state is a no-op success.
	if err := a.TransitionIssue(ctx, hexID(0x11), "In Progress"); err != nil {
		t.Fatalf("TransitionIssue same state: %v", err)
	}

	// Archived list display name is not a target.
	err := a.TransitionIssue(ctx, hexID(0x11), "Old Stuff")
	assertKind(t, err, domain.ErrTrackerPayload)

	// Unknown state names no list.
	err = a.TransitionIssue(ctx, hexID(0x11), "Nowhere")
	assertKind(t, err, domain.ErrTrackerPayload)

	// Archived card cannot be transitioned.
	err = a.TransitionIssue(ctx, hexID(0x13), "In Progress")
	assertKind(t, err, domain.ErrTrackerPayload)

	// Unknown card.
	err = a.TransitionIssue(ctx, hexID(0xee), "In Progress")
	assertKind(t, err, domain.ErrTrackerNotFound)
}

func TestTransitionIssue_DuplicateOpenListNames(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	// The fixture already carries two open lists named "Done" (0x04 and 0x07).
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))

	err := a.TransitionIssue(context.Background(), hexID(0x11), "Done")
	assertKind(t, err, domain.ErrTrackerPayload)
	if err != nil && !strings.Contains(err.Error(), "Done") {
		t.Errorf("error should name the ambiguous state: %v", err)
	}
	if got := f.cardListID(hexID(0x11)); got != hexID(0x02) {
		t.Errorf("card list = %s, want unchanged %s", got, hexID(0x02))
	}
}

func TestLabelWrites(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()
	card := hexID(0x11) // carries Bug (red, 0x21)

	before, err := a.FetchIssueByID(ctx, card)
	if err != nil {
		t.Fatalf("FetchIssueByID: %v", err)
	}
	if err := a.AddLabel(ctx, card, "Urgent"); err != nil {
		t.Fatalf("AddLabel existing board label: %v", err)
	}
	after, err := a.FetchIssueByID(ctx, card)
	if err != nil {
		t.Fatalf("FetchIssueByID after add: %v", err)
	}
	adaptertest.AssertLabelAddIsAdditive(t, before.Labels, after.Labels, "urgent")

	// Adding again is idempotent success.
	if err := a.AddLabel(ctx, card, "Urgent"); err != nil {
		t.Fatalf("AddLabel idempotent: %v", err)
	}

	// A brand-new label name is created on the board (color default), then attached.
	if err := a.AddLabel(ctx, card, "Stage:Plan"); err != nil {
		t.Fatalf("AddLabel new label: %v", err)
	}
	found := false
	for _, lab := range f.catalogLabels() {
		if lab.Name == "Stage:Plan" && lab.IDBoard == testBoardID && lab.Color != "" {
			found = true
		}
	}
	if !found {
		t.Errorf("board labels = %+v, want a created Stage:Plan label with a color", f.catalogLabels())
	}
	planCard, err := a.FetchIssueByID(ctx, card)
	if err != nil {
		t.Fatalf("FetchIssueByID: %v", err)
	}
	if !slices.Contains(planCard.Labels, "stage:plan") {
		t.Errorf("labels = %v, want stage:plan present", planCard.Labels)
	}

	// Blank labels are payload errors with no write.
	assertKind(t, a.AddLabel(ctx, card, "   "), domain.ErrTrackerPayload)
	assertKind(t, a.RemoveLabel(ctx, card, "   "), domain.ErrTrackerPayload)

	// Removing a label the card does not carry sends no write request.
	f.resetRequests()
	if err := a.RemoveLabel(ctx, card, "nope"); err != nil {
		t.Fatalf("RemoveLabel absent: %v", err)
	}
	if got := f.countRequests(http.MethodDelete, "/1/cards/"); got != 0 {
		t.Errorf("DELETE requests = %d, want 0 for an absent label", got)
	}

	// Removing a present label removes every variant naming it.
	if err := a.RemoveLabel(ctx, card, "BUG"); err != nil {
		t.Fatalf("RemoveLabel: %v", err)
	}
	removed, err := a.FetchIssueByID(ctx, card)
	if err != nil {
		t.Fatalf("FetchIssueByID: %v", err)
	}
	if slices.Contains(removed.Labels, "bug") {
		t.Errorf("labels = %v, want bug removed", removed.Labels)
	}

	// Unknown issue is not found for both writes.
	assertKind(t, a.AddLabel(ctx, hexID(0xee), "Urgent"), domain.ErrTrackerNotFound)
	assertKind(t, a.RemoveLabel(ctx, hexID(0xee), "Urgent"), domain.ErrTrackerNotFound)
	_ = errors.As // parity with the retry-classification checks below
}

func TestLabelWrites_DuplicateBoardLabelNames(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	// Two board labels named "Bug" (red 0x21, blue 0x24); the catalog read
	// returns both. Adding "Bug" attaches the first match; removing deletes
	// every matching label the card carries.
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()
	blue := fakeLabel{ID: hexID(0x24), Name: "Bug", Color: "blue", IDBoard: testBoardID}
	f.addCatalogLabel(blue)
	card := hexID(0x16) // carries Bug + Urgent

	if err := a.AddLabel(ctx, card, "Bug"); err != nil {
		t.Fatalf("AddLabel duplicate-name board label: %v", err)
	}
	if err := a.RemoveLabel(ctx, card, "bug"); err != nil {
		t.Fatalf("RemoveLabel duplicate-name board label: %v", err)
	}
	after, err := a.FetchIssueByID(ctx, card)
	if err != nil {
		t.Fatalf("FetchIssueByID: %v", err)
	}
	if slices.Contains(after.Labels, "bug") {
		t.Errorf("labels = %v, want no bug label after remove", after.Labels)
	}
	if !slices.Contains(after.Labels, "urgent") {
		t.Errorf("labels = %v, want urgent kept", after.Labels)
	}
}

func TestBoardAndMentions(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()

	states, err := a.FetchBoardStates(ctx)
	if err != nil {
		t.Fatalf("FetchBoardStates: %v", err)
	}
	names := make([]string, len(states))
	for i, s := range states {
		names[i] = s.Name
		if s.Category != "" {
			t.Errorf("state %q category = %q, want empty (Trello lists report no category)", s.Name, s.Category)
		}
	}
	if !slices.Equal(names, []string{"To Do", "In Progress", "Done"}) {
		t.Errorf("board state names = %v, want each open list name once, in board order", names)
	}
	if got := a.IssueFilter(domain.IssueFilter{OwnOnly: true, ExcludeLabel: "a&b", Extra: "label=x"}); got != "assignee=me&exclude_label=a%26b&label=x" {
		t.Errorf("IssueFilter = %q", got)
	}

	// FindUser matches full name or username, ignoring case.
	for _, name := range []string{"Other Person", "other person", "other", "OTHER"} {
		u, err := a.FindUser(ctx, name)
		if err != nil {
			t.Fatalf("FindUser(%q): %v", name, err)
		}
		if u.ID != hexID(0x32) || u.Name != "Other Person" {
			t.Errorf("FindUser(%q) = %+v, want the other member", name, u)
		}
	}
	// Both Sam Smith members match one display name: ambiguous.
	_, err = a.FindUser(ctx, "Sam Smith")
	assertKind(t, err, domain.ErrTrackerPayload)
	// Nobody matches.
	_, err = a.FindUser(ctx, "ghost")
	assertKind(t, err, domain.ErrTrackerNotFound)

	// CommentMentioning prefixes the @username mention.
	user, err := a.FindUser(ctx, "other")
	if err != nil {
		t.Fatalf("FindUser: %v", err)
	}
	id, err := a.CommentMentioning(ctx, hexID(0x12), user, "please look")
	if err != nil {
		t.Fatalf("CommentMentioning: %v", err)
	}
	comments, err := a.FetchIssueComments(ctx, hexID(0x12))
	if err != nil {
		t.Fatalf("FetchIssueComments: %v", err)
	}
	adaptertest.AssertPostedCommentListed(t, id, comments)
	found := false
	for _, c := range comments {
		if c.Body == "@other please look" {
			found = true
		}
	}
	if !found {
		t.Errorf("comments = %+v, want the @username-prefixed body", comments)
	}

	// A user ID no board member carries cannot be mentioned: there is no
	// username to render, so the call fails rather than posting a dead
	// mention.
	bare := domain.TrackerUser{ID: hexID(0x32), Name: "Other Person"}
	// A fresh adapter resolves the known member id from the board list.
	fresh := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	if _, err := fresh.CommentMentioning(ctx, hexID(0x12), bare, "hi"); err != nil {
		t.Errorf("CommentMentioning resolving a member id: %v", err)
	}
	ghost := domain.TrackerUser{ID: hexID(0x7e), Name: "Ghost"}
	if _, err := a.CommentMentioning(ctx, hexID(0x12), ghost, "hi"); err == nil {
		t.Error("CommentMentioning with an unknown member id: expected error, got nil")
	}
}

func TestRateLimitAndAuthClassification(t *testing.T) {
	t.Parallel()

	t.Run("429 is ErrTrackerAPI and retryable", func(t *testing.T) {
		t.Parallel()
		f, endpoint := newFakeServer(t)
		f.setFailCardsStatus(http.StatusTooManyRequests)
		a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
		_, err := a.FetchCandidateIssues(context.Background())
		assertKind(t, err, domain.ErrTrackerAPI)
		var te *domain.TrackerError
		if !errors.As(err, &te) || !te.Kind.RetryClassification().Retryable {
			t.Errorf("429 error %v is not retryable-marked", err)
		}
	})

	t.Run("401 plain text is auth and never echoes the token", func(t *testing.T) {
		t.Parallel()
		_, badEndpoint := newRejectingServer(t)
		bad := mustTrelloAdapter(t, validTrelloConfig(badEndpoint))
		_, err := bad.FetchCandidateIssues(context.Background())
		assertKind(t, err, domain.ErrTrackerAuth)
		if strings.Contains(err.Error(), "testtoken") || strings.Contains(err.Error(), secretToken) {
			t.Errorf("error leaks credential: %v", err)
		}
	})

	t.Run("404 board is missing project kind", func(t *testing.T) {
		t.Parallel()
		_, endpoint := newFakeServer(t)
		cfg := validTrelloConfig(endpoint)
		cfg["project"] = hexID(0x7e)
		a := mustTrelloAdapter(t, cfg)
		_, err := a.FetchCandidateIssues(context.Background())
		assertKind(t, err, domain.ErrTrackerNotFound)
	})
}

func TestProjectURL(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	if got := a.ProjectURL(); got != "https://trello.com/b/"+testBoardID {
		t.Errorf("ProjectURL = %q, want https://trello.com/b/<board id>", got)
	}
	cfg := validTrelloConfig("https://api.trello.com/1")
	cfg["project"] = "AbCd1234"
	a2 := mustTrelloAdapter(t, cfg)
	if got := a2.ProjectURL(); got != "https://trello.com/b/AbCd1234" {
		t.Errorf("ProjectURL with short link = %q, want https://trello.com/b/AbCd1234", got)
	}
	cfg["project"] = "https://trello.com/b/AbCd1234/my-board"
	a3 := mustTrelloAdapter(t, cfg)
	if got := a3.ProjectURL(); got != "https://trello.com/b/AbCd1234" {
		t.Errorf("ProjectURL from a board URL = %q, want https://trello.com/b/AbCd1234", got)
	}
}

func TestCommentMentions(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	ctx := context.Background()
	id, err := mustTrelloAdapter(t, validTrelloConfig(endpoint)).CommentIssue(ctx, hexID(0x12), "(@Other), not a@other.com nor @nobody")
	if err != nil {
		t.Fatalf("CommentIssue: %v", err)
	}
	// A new adapter knows no username yet.
	comments, err := mustTrelloAdapter(t, validTrelloConfig(endpoint)).FetchIssueComments(ctx, hexID(0x12))
	if err != nil || len(comments) != 1 || comments[0].ID != id {
		t.Fatalf("comments = %+v, %v, want the one posted", comments, err)
	}
	if want := []string{hexID(0x32)}; !slices.Equal(comments[0].Mentions, want) {
		t.Errorf("mentions = %q, want %q", comments[0].Mentions, want)
	}
}
