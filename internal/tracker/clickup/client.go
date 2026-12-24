package clickup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
)

// newClickUpClient constructs the shared ClickUp transport. The
// personal token is sent unchanged in the Authorization header.
func newClickUpClient(baseURL, apiKey, userAgent string) *httpkit.Client {
	return httpkit.NewClient(httpkit.ClientOptions{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Timeout: 30 * time.Second,
		Authorize: func(req *http.Request) {
			req.Header.Set("Authorization", apiKey)
			req.Header.Set("Accept", "application/json")
			req.Header.Set("User-Agent", userAgent)
		},
		ClassifyError:     classifyHTTPError,
		ClassifyTransport: httpkit.ClassifyTransport,
	})
}

const maxErrorBody = 512

var errorCode = regexp.MustCompile(`^[A-Z]+_[0-9]+$`)

// classifyHTTPError maps a non-success HTTP response to a
// [domain.TrackerError]. A 429 carries the rate-limit reset the API
// reports. Of the body only the ClickUp error code is kept, because the
// rest is free text that could repeat the token.
func classifyHTTPError(resp *http.Response, method, path string) error {
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_, _ = io.Copy(io.Discard, resp.Body)
	var reply struct {
		Code string `json:"ECODE"`
	}
	detail := "no error code"
	if json.Unmarshal(snippet, &reply) == nil && errorCode.MatchString(reply.Code) {
		detail = reply.Code
	}

	switch {
	case resp.StatusCode == http.StatusBadRequest:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: fmt.Sprintf("%s %s: bad request: %s", method, path, detail),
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
		msg := fmt.Sprintf("%s %s: rate limited", method, path)
		if reset := resp.Header.Get("X-RateLimit-Reset"); reset != "" {
			msg += fmt.Sprintf(" (rate limit resets at unix %s)", reset)
		}
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerAPI,
			Message: msg,
			Status:  resp.StatusCode,
		}
	case resp.StatusCode >= 500:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerTransport,
			Message: fmt.Sprintf("%s %s: server error %d: %s", method, path, resp.StatusCode, detail),
			Status:  resp.StatusCode,
		}
	default:
		return &domain.TrackerError{
			Kind:    domain.ErrTrackerAPI,
			Message: fmt.Sprintf("%s %s: unexpected status %d: %s", method, path, resp.StatusCode, detail),
			Status:  resp.StatusCode,
		}
	}
}
