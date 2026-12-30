package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
	"github.com/sortie-ai/sortie/internal/trackermetrics"
)

type attachmentsResponse struct {
	Fields struct {
		Attachment []jiraAttachment `json:"attachment"`
	} `json:"fields"`
}

type jiraAttachment struct {
	ID       string    `json:"id"`
	Filename string    `json:"filename"`
	Size     int64     `json:"size"`
	MimeType string    `json:"mimeType"`
	Created  string    `json:"created"`
	Author   *jiraUser `json:"author"`
	Content  string    `json:"content"`
}

// ListAttachments returns the files attached to an issue and to its comments,
// which Jira keeps in one list.
func (a *JiraAdapter) ListAttachments(ctx context.Context, issueID string) ([]domain.Attachment, error) {
	files := []domain.Attachment{}
	err := trackermetrics.Track(a.metrics, "fetch_attachments", func() error {
		body, _, err := a.client.Get(ctx, a.basePath+"/issue/"+url.PathEscape(issueID), url.Values{"fields": {"attachment"}})
		if err != nil {
			return err
		}
		var response attachmentsResponse
		if err := json.Unmarshal(body, &response); err != nil {
			return &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse attachment response", Err: err}
		}
		for _, f := range response.Fields.Attachment {
			file := domain.Attachment{ID: f.ID, Name: f.Filename, MediaType: f.MimeType, Size: f.Size, CreatedAt: f.Created, URL: f.Content}
			file.AuthorID, file.AuthorKind = jiraCommentAuthor(f.Author)
			files = append(files, file)
		}
		slices.SortStableFunc(files, func(x, y domain.Attachment) int { return compareCommentIDs(x.ID, y.ID) })
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// ReadAttachment reads the content of a file. Jira Cloud redirects to its
// media host, and GetStream leaves the credential out of a request to
// another origin. Data Center has no content resource, so its file address is
// used, only when it is under the configured endpoint.
func (a *JiraAdapter) ReadAttachment(ctx context.Context, file domain.Attachment, read func(io.Reader) error) error {
	return trackermetrics.Track(a.metrics, "fetch_attachments", func() error {
		path := a.basePath + "/attachment/content/" + url.PathEscape(file.ID)
		if a.apiVersion == "2" {
			rest, ok := strings.CutPrefix(file.URL, strings.TrimRight(httpkit.RedactURLUserinfo(a.endpoint), "/")+"/")
			if !ok {
				return &domain.TrackerError{
					Kind:    domain.ErrTrackerPayload,
					Message: fmt.Sprintf("the address of attachment %s is not under tracker.endpoint", file.ID),
				}
			}
			path = "/" + rest
		}
		return a.client.GetStream(ctx, path, read)
	})
}
