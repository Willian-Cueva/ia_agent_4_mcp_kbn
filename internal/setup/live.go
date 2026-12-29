package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Question is one an agent left that nobody has answered.
type Question struct {
	Issue    string    `json:"issue_identifier"`
	Display  string    `json:"display_identifier"`
	Title    string    `json:"title"`
	URL      string    `json:"url"`
	WaitsFor string    `json:"waits_for"` // one of the waitsFor constants
	Text     string    `json:"text"`
	AskedAt  time.Time `json:"asked_at"`
}

const (
	waitsForApproval = "approval"
	waitsForOwner    = "owner"
	waitsForExpert   = "expert"
)

// What can be done with a question.
const (
	actionApprove = "approve"
	actionAnswer  = "answer"
	actionReject  = "reject"
)

// Work is an issue as a running Sortie sees it.
type Work struct {
	Issue   string `json:"issue_identifier"`
	Display string `json:"display_identifier"`
	Title   string `json:"issue_title"`
	Status  string `json:"status_text"`
	Reason  string `json:"reason"` // of a parked one
	Label   string `json:"label"`  // of a parked one: a person removes it to go on
	Setup   string `json:"setup_error"`
	Missing string `json:"missing"` // of an incomplete one: what its agent left undone
}

// State holds the issues of a running Sortie by what happens to them.
type State struct {
	Running   []Work `json:"running"`
	Retrying  []Work `json:"retrying"`
	Between   []Work `json:"between_stages"`
	Pending   []Work `json:"pending_reactions"`
	Parked    []Work `json:"parked"`
	Exhausted []Work `json:"budget_exhausted"`
	Held      []Work `json:"held"`
}

// Live talks to the running Sortie of the project whose dashboard has port.
type Live interface {
	Questions(ctx context.Context, port int) ([]Question, error)
	Resolve(ctx context.Context, port int, question Question, action, text string) error
	State(ctx context.Context, port int) (State, error)
}

// LocalAPI is the [Live] of the projects on this computer.
type LocalAPI struct{}

// liveTimeout bounds one request to a Sortie on this computer.
const liveTimeout = 5 * time.Second

// Questions lists the questions nobody has answered, oldest first.
func (LocalAPI) Questions(ctx context.Context, port int) ([]Question, error) {
	var body struct {
		Questions []Question `json:"questions"`
	}
	status, err := request(ctx, http.MethodGet, port, "questions", nil, &body)
	if status == http.StatusNotFound {
		return nil, errors.New("this project still runs an earlier version of Sortie: stop it and start it again")
	}
	return body.Questions, err
}

// Resolve approves, answers, or rejects a question.
func (LocalAPI) Resolve(ctx context.Context, port int, question Question, action, text string) error {
	_, err := request(ctx, http.MethodPost, port, "questions/"+url.PathEscape(question.Issue), map[string]any{
		"asked_at": question.AskedAt, "action": action, "text": text,
	}, &struct{}{})
	return err
}

// State returns the issues Sortie has at hand.
func (LocalAPI) State(ctx context.Context, port int) (State, error) {
	var state State
	_, err := request(ctx, http.MethodGet, port, "state", nil, &state)
	return state, err
}

// request sends body, unless it is nil, and reads the answer into out.
func request(ctx context.Context, method string, port int, path string, body, out any) (status int, err error) {
	ctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	var content bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&content).Encode(body); err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d/api/v1/%s", port, path), &content)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("the project does not answer: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // nothing is left to read
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.NewDecoder(resp.Body).Decode(&failure) != nil || failure.Error.Message == "" {
			return resp.StatusCode, fmt.Errorf("the project answered %s", resp.Status)
		}
		return resp.StatusCode, errors.New(failure.Error.Message)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("the project gave an answer that cannot be read: %w", err)
	}
	return resp.StatusCode, nil
}
