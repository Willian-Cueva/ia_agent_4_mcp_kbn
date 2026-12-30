package clickup

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/issuekit"
)

// clickupFlexibleID decodes a JSON string or number into its decimal
// text, because the API reports ids in either shape.
type clickupFlexibleID string

func (f *clickupFlexibleID) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*f = ""
		return nil
	}
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*f = clickupFlexibleID(s)
		return nil
	}
	*f = clickupFlexibleID(strings.TrimSpace(string(data)))
	return nil
}

func (f clickupFlexibleID) String() string { return string(f) }

type clickupUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Color    string `json:"color"`
	Initials string `json:"initials"`
}

type clickupTag struct {
	Name string `json:"name"`
}

// tagName reads a tag name from either the documented object shape or
// a bare string.
func tagName(tag clickupTag) string { return tag.Name }

func tagNames(tags []clickupTag) []string {
	names := make([]string, len(tags))
	for i, tag := range tags {
		names[i] = tagName(tag)
	}
	return names
}

type clickupStatus struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Color      string `json:"color"`
	OrderIndex int    `json:"orderindex"`
	Type       string `json:"type"`
}

type clickupPriority struct {
	ID       string `json:"id"`
	Priority string `json:"priority"`
}

type clickupDependency struct {
	TaskID    string `json:"task_id"`
	DependsOn string `json:"depends_on"`
	Type      int    `json:"type"`
}

// clickupTask is the documented task shape. Dates arrive as
// milliseconds in strings (or numbers); the flexible decoders keep
// either shape readable.
type clickupTask struct {
	ID           string              `json:"id"`
	CustomID     *string             `json:"custom_id"`
	Name         string              `json:"name"`
	Description  string              `json:"description"`
	Status       clickupStatus       `json:"status"`
	DateCreated  clickupFlexibleID   `json:"date_created"`
	DateUpdated  clickupFlexibleID   `json:"date_updated"`
	Archived     bool                `json:"archived"`
	Creator      *clickupUser        `json:"creator"`
	Assignees    []clickupUser       `json:"assignees"`
	Tags         []clickupTag        `json:"tags"`
	Parent       *string             `json:"parent"`
	Priority     *clickupPriority    `json:"priority"`
	Dependencies []clickupDependency `json:"dependencies"`
	TeamID       string              `json:"team_id"`
	URL          string              `json:"url"`
}

type clickupCommentSegment struct {
	Text string       `json:"text"`
	Type string       `json:"type"`
	User *clickupUser `json:"user"` // the person a "tag" segment mentions
}

type clickupComment struct {
	ID          clickupFlexibleID       `json:"id"`
	Comment     []clickupCommentSegment `json:"comment"`
	CommentText string                  `json:"comment_text"`
	User        *clickupUser            `json:"user"`
	Date        clickupFlexibleID       `json:"date"`
	ReplyCount  clickupFlexibleID       `json:"reply_count"`
}

// normalizeTask maps a ClickUp task to a domain issue. The stable id
// is the task id; the identifier is the custom id when set, else the
// task id. Tags become lowercased labels and the documented priority
// id becomes the numeric priority.
func normalizeTask(task clickupTask) domain.Issue {
	issue := domain.Issue{
		ID:          task.ID,
		Identifier:  identifierOf(task),
		Title:       task.Name,
		Description: task.Description,
		State:       task.Status.Status,
		URL:         task.URL,
		Labels:      issuekit.NormalizeLabels(tagNames(task.Tags)),
		BlockedBy:   []domain.BlockerRef{},
		CreatedAt:   millisToRFC3339(task.DateCreated.String()),
		UpdatedAt:   millisToRFC3339(task.DateUpdated.String()),
	}
	if task.Priority != nil {
		issue.Priority = issuekit.ParsePriorityIntFromString(task.Priority.ID)
	}
	if task.Parent != nil && *task.Parent != "" {
		issue.Parent = &domain.ParentRef{ID: *task.Parent, Identifier: *task.Parent}
	}
	if len(task.Assignees) > 0 {
		issue.Assignee = task.Assignees[0].Username
	}
	return issue
}

func normalizeComments(comments []clickupComment) []domain.Comment {
	if len(comments) == 0 {
		return []domain.Comment{}
	}
	source := make([]issuekit.SourceComment, len(comments))
	for i, c := range comments {
		body := c.CommentText
		if body == "" {
			var b strings.Builder
			for _, seg := range c.Comment {
				b.WriteString(seg.Text)
			}
			body = b.String()
		}
		source[i] = issuekit.SourceComment{
			ID:        c.ID.String(),
			Body:      body,
			CreatedAt: millisToRFC3339(c.Date.String()),
		}
		for _, seg := range c.Comment {
			if seg.Type == "tag" && seg.User != nil && seg.User.ID > 0 {
				source[i].Mentions = append(source[i].Mentions, strconv.FormatInt(seg.User.ID, 10))
			}
		}
		if c.User != nil {
			source[i].Author = c.User.Username
			source[i].AuthorID = strconv.FormatInt(c.User.ID, 10)
			if c.User.ID > 0 {
				source[i].AuthorKind = domain.CommentAuthorPerson
			}
		}
	}
	return issuekit.NormalizeComments(source)
}
