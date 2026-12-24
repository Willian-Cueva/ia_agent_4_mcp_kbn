package trello

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
	"github.com/sortie-ai/sortie/internal/issuekit"
)

// list is one column of a board. Closed lists are archived: a card in one
// is never a candidate. Two open lists may share a name; a transition to
// such a name fails with a payload error.
type list struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Closed  bool   `json:"closed"`
	IDBoard string `json:"idBoard"`
}

// label is one board label. Name may be empty (a color-only label); such
// labels never surface in Issue.Labels, which names labels. Two board
// labels may share a name, distinguished by id and color.
type label struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Color   string `json:"color"`
	IDBoard string `json:"idBoard,omitempty"`
}

// member is a Trello account. ID is the stable identity comments report
// as AuthorID; Username is the @mention handle.
type member struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	FullName string `json:"fullName"`
}

// card is one Trello card as the board and card routes report it. ID is
// the stable 24-hex identity; ShortLink is the human handle.
type card struct {
	ID               string   `json:"id"`
	ShortLink        string   `json:"shortLink"`
	ShortURL         string   `json:"shortUrl"`
	URL              string   `json:"url"`
	Name             string   `json:"name"`
	Desc             string   `json:"desc"`
	Closed           bool     `json:"closed"`
	IDBoard          string   `json:"idBoard"`
	IDList           string   `json:"idList"`
	IDMembers        []string `json:"idMembers"`
	Labels           []label  `json:"labels"`
	DateLastActivity string   `json:"dateLastActivity"`
}

// action is one entry of a card's audit log. A comment is an action of
// type commentCard whose data.text carries the body and whose
// memberCreator carries the author. Actions read newest first.
type action struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	Date            string `json:"date"`
	IDMemberCreator string `json:"idMemberCreator"`
	Data            struct {
		Text string `json:"text"`
	} `json:"data"`
	MemberCreator member `json:"memberCreator"`
}

// commentPageLimit bounds one actions read. The route caps results at
// 1000; the adapter reads in pages of this size using the before cursor.
const commentPageLimit = 100

// cardPageLimit bounds one board-cards read the same way.
const cardPageLimit = 1000

// normalizeIssue maps a card and its list name to a [domain.Issue].
// Labels are the card's named board labels, lowercased, in card order.
// BlockedBy is empty and authoritative: Trello has no blocking relation.
// A card with an empty short link reports the stable id as its
// Identifier so the normalized-fields clause never sees an empty handle.
func normalizeIssue(c card, state string) domain.Issue {
	identifier := c.ShortLink
	if identifier == "" {
		identifier = c.ID
	}
	labels := make([]string, 0, len(c.Labels))
	for _, lab := range c.Labels {
		if lab.Name == "" {
			continue
		}
		labels = append(labels, strings.ToLower(lab.Name))
	}
	iss := domain.Issue{
		ID:          c.ID,
		Identifier:  identifier,
		Title:       c.Name,
		Description: c.Desc,
		State:       state,
		URL:         httpkit.RedactURLUserinfo(c.URL),
		Labels:      issuekit.NormalizeLabels(labels),
		BlockedBy:   []domain.BlockerRef{},
		CreatedAt:   createdAt(c.ID),
		UpdatedAt:   c.DateLastActivity,
	}
	return iss
}

// createdAt reads the creation time a Trello id starts with: eight hex
// digits of Unix seconds. It is empty for any other id.
func createdAt(id string) string {
	if len(id) != 24 {
		return ""
	}
	seconds, err := strconv.ParseInt(id[:8], 16, 64)
	if err != nil {
		return ""
	}
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339)
}

// normalizeComments maps commentCard actions to [domain.Comment]
// values, oldest first, each ID once. The author identity is the
// member's stable id; the display author is the full name, falling back
// to the username.
func normalizeComments(actions []action) ([]domain.Comment, error) {
	source := make([]issuekit.SourceComment, 0, len(actions))
	for _, a := range actions {
		if a.Type != "commentCard" {
			continue
		}
		author := a.MemberCreator.FullName
		if author == "" {
			author = a.MemberCreator.Username
		}
		authorID := a.MemberCreator.ID
		if authorID == "" {
			authorID = a.IDMemberCreator
		}
		source = append(source, issuekit.SourceComment{
			ID:         a.ID,
			Author:     author,
			AuthorID:   authorID,
			AuthorKind: domain.CommentAuthorUnknown,
			Body:       a.Data.Text,
			CreatedAt:  a.Date,
		})
	}
	comments := issuekit.NormalizeComments(source)
	ordered, err := orderComments(comments)
	if err != nil {
		return nil, err
	}
	return ordered, nil
}

// orderComments keeps the first occurrence of each ID and sorts oldest
// created first, ties by ID. A comment created between two page requests
// can arrive on both pages, so duplicates are dropped.
func orderComments(comments []domain.Comment) ([]domain.Comment, error) {
	type datedComment struct {
		domain.Comment
		created time.Time
	}
	seen := make(map[string]struct{}, len(comments))
	dated := make([]datedComment, 0, len(comments))
	for _, c := range comments {
		if _, dup := seen[c.ID]; dup {
			continue
		}
		seen[c.ID] = struct{}{}
		created, err := c.CreatedTime()
		if err != nil {
			return nil, &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: "failed to parse comment created time",
				Err:     err,
			}
		}
		dated = append(dated, datedComment{Comment: c, created: created})
	}
	slices.SortFunc(dated, func(x, y datedComment) int {
		return cmp.Or(x.created.Compare(y.created), strings.Compare(x.ID, y.ID))
	})
	out := make([]domain.Comment, len(dated))
	for i, d := range dated {
		out[i] = d.Comment
	}
	if out == nil {
		out = []domain.Comment{}
	}
	return out, nil
}

// payloadError builds the shared malformed-response error.
func payloadError(message string, err error) error {
	return &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: message, Err: err}
}
