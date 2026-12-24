package trello

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
)

const defaultEndpoint = "https://api.trello.com/1"

// splitAPIKey splits a configured api_key of the form "<key>:<token>".
// Both halves must be non-empty. The error names the field only and never
// carries the credential.
func splitAPIKey(apiKey string) (key, token string, err error) {
	idx := strings.Index(apiKey, ":")
	if idx < 1 || idx == len(apiKey)-1 {
		return "", "", &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: "api_key must be in <key>:<token> format",
		}
	}
	return apiKey[:idx], apiKey[idx+1:], nil
}

// apiKeyFormatOK reports whether apiKey satisfies the same split rule
// the constructor enforces, without carrying the credential in the result.
func apiKeyFormatOK(apiKey string) bool {
	_, _, err := splitAPIKey(apiKey)
	return err == nil
}

// authorizationHeader builds the Trello OAuth Authorization header value.
func authorizationHeader(key, token string) string {
	return fmt.Sprintf(`OAuth oauth_consumer_key="%s", oauth_token="%s"`, key, token)
}

// newTrelloClient constructs the shared Trello transport. The credential
// rides only in the Authorization header this authorizer sets; no request
// URL, query, or body ever carries it.
func newTrelloClient(baseURL, authHeader string) *httpkit.Client {
	return httpkit.NewClient(httpkit.ClientOptions{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Timeout: 30 * time.Second,
		Authorize: func(req *http.Request) {
			req.Header.Set("Authorization", authHeader)
			req.Header.Set("Accept", "application/json")
		},
		ClassifyError:     classifyHTTPError,
		ClassifyTransport: httpkit.ClassifyTransport,
	})
}

// classifyHTTPError maps a non-success HTTP response to a
// [domain.TrackerError]. Trello answers revoked or malformed tokens with
// a plain-text 401 body, so the response body is never copied into the
// message: only the method, path, and status are named. The 429 body
// carries only the limit kind ("API_TOKEN_LIMIT_EXCEEDED" or
// "API_KEY_LIMIT_EXCEEDED"); those two fixed strings are safe to carry
// and keep the exhausted budget distinguishable in diagnostics.
func classifyHTTPError(resp *http.Response, method, path string) error {
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
	_, _ = io.Copy(io.Discard, resp.Body)
	detail := ""
	body := strings.TrimSpace(string(snippet))
	if strings.Contains(body, "API_TOKEN_LIMIT_EXCEEDED") {
		detail = " (API_TOKEN_LIMIT_EXCEEDED)"
	} else if strings.Contains(body, "API_KEY_LIMIT_EXCEEDED") {
		detail = " (API_KEY_LIMIT_EXCEEDED)"
	}

	switch {
	case resp.StatusCode == http.StatusBadRequest:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: fmt.Sprintf("%s %s: bad request", method, path),
			Status:  resp.StatusCode,
		}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerAuth,
			Message: fmt.Sprintf("%s %s: %d", method, path, resp.StatusCode),
			Status:  resp.StatusCode,
		}
	case resp.StatusCode == http.StatusNotFound:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerNotFound,
			Message: fmt.Sprintf("%s %s: not found", method, path),
			Status:  resp.StatusCode,
		}
	case resp.StatusCode == http.StatusTooManyRequests:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerAPI,
			Message: fmt.Sprintf("%s %s: rate limited%s", method, path, detail),
			Status:  resp.StatusCode,
		}
	case resp.StatusCode >= 500:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerTransport,
			Message: fmt.Sprintf("%s %s: server error %d", method, path, resp.StatusCode),
			Status:  resp.StatusCode,
		}
	default:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerAPI,
			Message: fmt.Sprintf("%s %s: unexpected status %d", method, path, resp.StatusCode),
			Status:  resp.StatusCode,
		}
	}
}
