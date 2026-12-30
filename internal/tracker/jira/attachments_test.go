package jira

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

func TestIssueAttachments(t *testing.T) {
	t.Parallel()

	for _, version := range []string{"3", "2"} {
		t.Run("version "+version, func(t *testing.T) {
			t.Parallel()

			files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("the credential reached the file host")
				}
				io.WriteString(w, "picture") //nolint:errcheck // test helper
			}))
			defer files.Close()

			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/rest/api/" + version + "/issue/PROJ-1":
					if got := r.URL.Query().Get("fields"); got != "attachment" {
						t.Errorf("fields = %q, want %q", got, "attachment")
					}
					_, _ = fmt.Fprintf(w, `{"id":"1","fields":{"attachment":[
						{"id":"12","filename":"b.png","size":7,"mimeType":"image/png","created":"2026-12-28T13:09:11.707-0500","author":{"accountId":"ana","accountType":"atlassian"},"content":"%[1]s/secure/attachment/12/b.png"},
						{"id":"13","filename":"c.png","size":7,"mimeType":"image/png","created":"2026-12-28T13:10:11.707-0500","author":{"accountId":"eve","accountType":"customer"},"content":"https://elsewhere.example/c.png"}]}}`, srv.URL)
				case "/rest/api/3/attachment/content/12", "/secure/attachment/12/b.png":
					// Another host name, as the media host of Jira Cloud is.
					http.Redirect(w, r, "http://localhost:"+files.URL[len("http://127.0.0.1:"):], http.StatusSeeOther)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer srv.Close()

			config := validConfig(srv.URL)
			if version == "2" {
				config["api_version"], config["api_key"] = "2", "personal-token"
			}
			reader := mustAdapter(t, config)
			got, err := reader.ListAttachments(context.Background(), "PROJ-1")
			if err != nil {
				t.Fatalf("ListAttachments: %v", err)
			}
			if len(got) != 2 || got[0].ID != "12" || got[0].Name != "b.png" || got[0].Size != 7 || got[0].MediaType != "image/png" ||
				got[0].AuthorID != "ana" || got[0].AuthorKind != domain.CommentAuthorPerson || got[1].AuthorKind != domain.CommentAuthorExternal {
				t.Fatalf("ListAttachments = %+v", got)
			}

			var body []byte
			err = reader.ReadAttachment(context.Background(), got[0], func(r io.Reader) error {
				body, err = io.ReadAll(r)
				return err
			})
			if err != nil || string(body) != "picture" {
				t.Errorf("ReadAttachment = %q, %v", body, err)
			}
			if version == "2" {
				if err := reader.ReadAttachment(context.Background(), got[1], func(io.Reader) error { return nil }); err == nil {
					t.Error("read a file whose address is outside of the configured site")
				}
			}
		})
	}
}
