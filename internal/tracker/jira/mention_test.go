package jira

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
)

func TestFindUser(t *testing.T) {
	t.Parallel()

	const willian = `{"accountId":"w-1","displayName":"Willian Cueva"}`
	tests := []struct {
		name, query, answer string
		want                domain.TrackerUser
		wantKind            domain.TrackerErrorKind
	}{
		{"display name in another case", "willian cueva", `[` + willian + `,{"accountId":"w-2","displayName":"Willian Cueva Mora"}]`, domain.TrackerUser{ID: "w-1", Name: "Willian Cueva"}, ""},
		{"email", "w@example.com", `[` + willian + `]`, domain.TrackerUser{ID: "w-1", Name: "Willian Cueva"}, ""},
		{"only similar names", "Willian", `[` + willian + `]`, domain.TrackerUser{}, domain.ErrTrackerNotFound},
		{"two people", "Willian Cueva", `[` + willian + `,{"accountId":"w-3","displayName":"Willian Cueva"}]`, domain.TrackerUser{}, domain.ErrTrackerPayload},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if q := r.URL.Query(); !strings.HasSuffix(r.URL.Path, "/user/assignable/search") || q.Get("project") != "PROJ" || q.Get("query") != tt.query {
					t.Errorf("request = %s", r.URL)
				}
				io.WriteString(w, tt.answer) //nolint:errcheck // test helper
			}))
			defer srv.Close()

			got, err := mustAdapter(t, validConfig(srv.URL)).FindUser(t.Context(), tt.query)
			var trackerErr *domain.TrackerError
			errors.As(err, &trackerErr)
			if got != tt.want || (tt.wantKind == "") != (err == nil) || (trackerErr != nil && trackerErr.Kind != tt.wantKind) {
				t.Errorf("FindUser = %+v, %v, want %+v and kind %q", got, err, tt.want, tt.wantKind)
			}
		})
	}
}

func TestCommentMentioning(t *testing.T) {
	t.Parallel()

	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var compact any
		if err := json.Unmarshal(body, &compact); err != nil {
			t.Errorf("body: %v", err)
		}
		canonical, _ := json.Marshal(compact)
		sent = string(canonical)
		io.WriteString(w, `{"id":"c-9"}`) //nolint:errcheck // test helper
	}))
	defer srv.Close()

	id, err := mustAdapter(t, validConfig(srv.URL)).CommentMentioning(t.Context(), "10", domain.TrackerUser{ID: "w-1", Name: "Willian Cueva"}, "¿IVA incluido?")
	if err != nil || id != "c-9" {
		t.Fatalf("CommentMentioning = %q, %v", id, err)
	}
	want := `{"body":{"content":[{"content":[{"attrs":{"id":"w-1","text":"@Willian Cueva"},"type":"mention"}],"type":"paragraph"},{"content":[{"text":"¿IVA incluido?","type":"text"}],"type":"paragraph"}],"type":"doc","version":1}}`
	if sent != want {
		t.Errorf("sent = %s\nwant %s", sent, want)
	}
}
