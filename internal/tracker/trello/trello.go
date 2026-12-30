// Package trello implements [domain.TrackerAdapter] for Atlassian
// Trello. A card is an issue: its title is the card name, its state is
// the name of the list it sits in, and its labels are the named board
// labels on the card. Trello has no blocking relation, so candidates
// never carry blockers. Registered under kind "trello" via an init
// function.
package trello

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
	"github.com/sortie-ai/sortie/internal/issuekit"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/trackermetrics"
	"github.com/sortie-ai/sortie/internal/typeutil"
)

func init() {
	registry.Trackers.RegisterWithMeta("trello", NewTrelloAdapter, registry.TrackerMeta{
		RequiresProject:       true,
		RequiresAPIKey:        true,
		ValidateTrackerConfig: validateConfig,
		BlockerSource:         registry.BlockersUnsupported,
		Setup: &registry.TrackerSetup{ //nolint:gosec // G101: names and help texts, no credential
			AgentTools:   []string{"trello"},
			Endpoint:     defaultEndpoint,
			EndpointHelp: "Address of the Trello API. Leave it as it is.",
			ProjectHelp:  "Address of the board, or the code after /b/ in it.",
			TokenHelp:    "Trello API key, a colon, and a token for that key. Both are in your Power-Up, under Trello Auth.",
			TokenURL:     "https://trello.com/apps/admin",
			FilterHelp:   "For example: label=backend",
		},
	})
}

// Compile-time interface satisfaction checks.
var (
	_ domain.TrackerAdapter = (*TrelloAdapter)(nil)
	_ domain.ProjectLinker  = (*TrelloAdapter)(nil)
	_ domain.BoardReader    = (*TrelloAdapter)(nil)
	_ domain.UserMentioner  = (*TrelloAdapter)(nil)
)

// TrelloAdapter implements [domain.TrackerAdapter] against the Trello
// REST API. The board ref, endpoint, and filter are immutable after
// construction; the credential account and the mention usernames are
// resolved once each and cached. Safe for concurrent use.
type TrelloAdapter struct {
	*issuekit.StateSource
	client   *httpkit.Client
	project  string // board id or short link, as configured
	endpoint string
	filter   candidateFilter

	mu        sync.Mutex
	me        *member
	usernames map[string]string // member ID -> username, for members this adapter resolved
	metrics   domain.Metrics
}

// NewTrelloAdapter creates a [TrelloAdapter] from adapter configuration.
// Required config keys: "api_key" in <key>:<token> format and "project"
// (a board id, a board short link, or a board URL). Optional:
// "endpoint" (defaults to https://api.trello.com/1), "active_states",
// "terminal_states", "handoff_state", "in_progress_state" (these set the
// initial state vocabulary until SetTrackerStates installs the live one),
// and "query_filter" (a URL fragment of assignee and repeatable label).
//
// The credential is sent only in the Authorization header, never in a
// URL, query, or body. A malformed api_key, an invalid project, an
// unusable endpoint, or an unsupported query_filter key returns a
// [*domain.TrackerError] and blocks construction; no message carries the
// credential.
func NewTrelloAdapter(config map[string]any) (domain.TrackerAdapter, error) {
	apiKey, fault := typeutil.StringField(config, "api_key")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	if apiKey == "" {
		return nil, &domain.TrackerError{
			Kind:    domain.ErrMissingTrackerAPIKey,
			Message: "missing required config key: api_key",
		}
	}
	key, token, err := splitAPIKey(apiKey)
	if err != nil {
		return nil, err
	}

	projectRaw, fault := typeutil.StringField(config, "project")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	if projectRaw == "" {
		return nil, &domain.TrackerError{
			Kind:    domain.ErrMissingTrackerProject,
			Message: "missing required config key: project",
		}
	}
	project, err := normalizeProject(projectRaw)
	if err != nil {
		return nil, err
	}

	endpointRaw, fault := typeutil.StringField(config, "endpoint")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	// An endpoint carrying userinfo or a query/fragment can smuggle a
	// credential into a URL the adapter would log; reject it outright
	// without repeating its text.
	if endpointRaw != "" && strings.Contains(endpointRaw, "@") && strings.Contains(endpointRaw, "://") {
		parsed, perr := url.Parse(strings.TrimSpace(endpointRaw))
		if perr == nil && parsed.User != nil {
			return nil, &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: "tracker.endpoint must not carry credentials in the URL",
			}
		}
	}
	ep, ok := httpkit.ResolveEndpoint(endpointRaw, defaultEndpoint)
	if !ok {
		return nil, &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: "tracker.endpoint must be a URL with a scheme and host",
		}
	}

	filterRaw, fault := typeutil.StringField(config, "query_filter")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	filter, err := parseQueryFilter(filterRaw)
	if err != nil {
		return nil, err
	}

	states, err := issuekit.TrackerStatesFromConfig(config)
	if err != nil {
		return nil, err
	}

	return &TrelloAdapter{
		StateSource: issuekit.NewStateSource(states),
		client:      newTrelloClient(ep.Base, authorizationHeader(key, token)),
		project:     project,
		endpoint:    ep.Base,
		filter:      filter,
		usernames:   make(map[string]string),
	}, nil
}

// ProjectURL returns the web address of the configured board. It is a
// pure function of the configured project ref and sends no request.
func (a *TrelloAdapter) ProjectURL() string {
	return "https://trello.com/b/" + a.project
}

// SetMetrics configures the metrics recorder for tracker API call
// instrumentation. Safe to call before any adapter operations, and not
// safe to call concurrently with them.
func (a *TrelloAdapter) SetMetrics(m domain.Metrics) {
	a.metrics = m
}

// boardPath builds the board-scoped path for the configured board.
func (a *TrelloAdapter) boardPath(suffix string) string {
	return "/boards/" + url.PathEscape(a.project) + suffix
}

// cardPath builds the card-scoped path for one card ref (id or short
// link) and an optional suffix below the card.
func cardPath(ref, suffix string) string {
	return "/cards/" + url.PathEscape(ref) + suffix
}

// FetchCandidateIssues returns the board's open cards in the configured
// active lists, with the query_filter applied. An empty active list
// returns no issue and sends no request. Comments are nil on every
// returned issue. A card whose list name is outside the active lists,
// an archived card, a card in an archived list, and a card on another
// board are left alone.
func (a *TrelloAdapter) FetchCandidateIssues(ctx context.Context) ([]domain.Issue, error) {
	active := a.TrackerStates().Active
	if len(active) == 0 {
		return []domain.Issue{}, nil
	}
	issues := make([]domain.Issue, 0)
	err := trackermetrics.Track(a.metrics, "fetch_candidates", func() error {
		var fetchErr error
		issues, fetchErr = a.fetchIssues(ctx, active, true)
		return fetchErr
	})
	return issues, err
}

// FetchIssuesByStates returns the board's open cards in the given
// states, without the query_filter. An empty states slice returns no
// issue and sends no request.
func (a *TrelloAdapter) FetchIssuesByStates(ctx context.Context, states []string) ([]domain.Issue, error) {
	if len(states) == 0 {
		return []domain.Issue{}, nil
	}
	issues := make([]domain.Issue, 0)
	err := trackermetrics.Track(a.metrics, "fetch_by_states", func() error {
		var fetchErr error
		issues, fetchErr = a.fetchIssues(ctx, states, false)
		return fetchErr
	})
	return issues, err
}

// fetchIssues reads the board's lists and open cards and returns the
// cards in one of states. When applyFilter is true the query_filter
// also gates. A mistyped project fails here at the lists read rather
// than reporting an empty candidate set.
func (a *TrelloAdapter) fetchIssues(ctx context.Context, states []string, applyFilter bool) ([]domain.Issue, error) {
	lists, err := a.fetchLists(ctx)
	if err != nil {
		return nil, err
	}
	cards, err := a.fetchBoardCards(ctx)
	if err != nil {
		return nil, err
	}
	var assigneeID string
	if applyFilter && a.filter.hasAssignee() {
		id, err := a.resolveAssignee(ctx, a.filter.assigneeValue)
		if err != nil {
			return nil, err
		}
		assigneeID = id
	}
	want := typeutil.LowerSet(states)
	issues := make([]domain.Issue, 0)
	for _, c := range cards {
		if c.Closed {
			continue
		}
		list, ok := listByID(lists, c.IDList)
		if !ok || list.Closed {
			continue
		}
		if _, ok := want[strings.ToLower(list.Name)]; !ok {
			continue
		}
		if applyFilter {
			if assigneeID != "" && !slices.Contains(c.IDMembers, assigneeID) {
				continue
			}
			if len(a.filter.labels) > 0 && !carriesAllLabels(c, a.filter.labels) {
				continue
			}
			if slices.ContainsFunc(a.filter.excluded, func(name string) bool { return carriesAllLabels(c, []string{name}) }) {
				continue
			}
		}
		issues = append(issues, normalizeIssue(c, list.Name))
	}
	return issues, nil
}

// listByID finds a list by id in a board's lists.
func listByID(lists []list, id string) (list, bool) {
	for _, l := range lists {
		if l.ID == id {
			return l, true
		}
	}
	return list{}, false
}

// carriesAllLabels reports whether the card carries every named label,
// ignoring letter case.
func carriesAllLabels(c card, names []string) bool {
	for _, name := range names {
		found := false
		for _, lab := range c.Labels {
			if strings.EqualFold(lab.Name, name) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// FetchIssueByID returns one card fully populated, comments included,
// oldest first. The issueID may be the card id or its short link.
func (a *TrelloAdapter) FetchIssueByID(ctx context.Context, issueID string) (domain.Issue, error) {
	var issue domain.Issue
	err := trackermetrics.Track(a.metrics, "fetch_issue", func() error {
		fetched, fetchErr := a.fetchIssue(ctx, issueID)
		if fetchErr != nil {
			if domain.IsNotFound(fetchErr) {
				return &domain.TrackerError{
					Kind:    domain.ErrTrackerNotFound,
					Message: fmt.Sprintf("issue not found: %s", issueID),
				}
			}
			return fetchErr
		}
		issue = fetched
		return nil
	})
	return issue, err
}

func (a *TrelloAdapter) fetchIssue(ctx context.Context, ref string) (domain.Issue, error) {
	c, err := a.fetchCard(ctx, ref)
	if err != nil {
		return domain.Issue{}, err
	}
	lists, err := a.fetchLists(ctx)
	if err != nil {
		return domain.Issue{}, err
	}
	issue := normalizeIssue(c, a.cardState(lists, c))
	comments, err := a.fetchComments(ctx, ref)
	if err != nil {
		return domain.Issue{}, err
	}
	issue.Comments = comments
	return issue, nil
}

// FetchIssueComments returns the card's comments, oldest first, and an
// empty non-nil slice when there are none.
func (a *TrelloAdapter) FetchIssueComments(ctx context.Context, issueID string) ([]domain.Comment, error) {
	comments := make([]domain.Comment, 0)
	err := trackermetrics.Track(a.metrics, "fetch_comments", func() error {
		var fetchErr error
		comments, fetchErr = a.fetchComments(ctx, issueID)
		if fetchErr != nil && domain.IsNotFound(fetchErr) {
			return &domain.TrackerError{
				Kind:    domain.ErrTrackerNotFound,
				Message: fmt.Sprintf("issue not found: %s", issueID),
			}
		}
		return fetchErr
	})
	return comments, err
}

// FetchIssueStatesByIDs returns each requested card's current list name.
// An archived card has a state only when it is terminal. Unknown ids are
// omitted.
func (a *TrelloAdapter) FetchIssueStatesByIDs(ctx context.Context, issueIDs []string) (map[string]string, error) {
	if len(issueIDs) == 0 {
		return map[string]string{}, nil
	}
	var states map[string]string
	err := trackermetrics.Track(a.metrics, "fetch_states_by_ids", func() error {
		reads, fetchErr := a.readStates(ctx, issueIDs)
		if fetchErr != nil {
			return fetchErr
		}
		states = issuekit.StatesOf(reads)
		return nil
	})
	return states, err
}

// FetchIssueStatesAndLabelsByIDs returns each requested card's list name
// and complete label set. The query_filter is not applied. An empty
// input returns an empty map and sends no request.
func (a *TrelloAdapter) FetchIssueStatesAndLabelsByIDs(ctx context.Context, issueIDs []string) (map[string]domain.IssueStateAndLabels, error) {
	if len(issueIDs) == 0 {
		return map[string]domain.IssueStateAndLabels{}, nil
	}
	var reads map[string]domain.IssueStateAndLabels
	err := trackermetrics.Track(a.metrics, "fetch_states_by_ids", func() error {
		var fetchErr error
		reads, fetchErr = a.readStates(ctx, issueIDs)
		return fetchErr
	})
	if err != nil {
		return nil, err
	}
	return reads, nil
}

// FetchIssueStatesByIdentifiers returns each requested short link's
// current list name. Unknown identifiers are omitted.
func (a *TrelloAdapter) FetchIssueStatesByIdentifiers(ctx context.Context, identifiers []string) (map[string]string, error) {
	if len(identifiers) == 0 {
		return map[string]string{}, nil
	}
	var states map[string]string
	err := trackermetrics.Track(a.metrics, "fetch_states_by_identifiers", func() error {
		reads, fetchErr := a.readStates(ctx, identifiers)
		if fetchErr != nil {
			return fetchErr
		}
		states = issuekit.StatesOf(reads)
		return nil
	})
	return states, err
}

// readStates reads each ref concurrently through issuekit.ReadStates,
// keyed as given. A not-found ref is left out; any other error fails.
func (a *TrelloAdapter) readStates(ctx context.Context, refs []string) (map[string]domain.IssueStateAndLabels, error) {
	lists, err := a.fetchLists(ctx)
	if err != nil {
		return nil, err
	}
	return issuekit.ReadStates(ctx, refs, func(ctx context.Context, ref string) (domain.IssueStateAndLabels, bool, error) {
		c, err := a.fetchCard(ctx, ref)
		if err != nil {
			if domain.IsNotFound(err) {
				return domain.IssueStateAndLabels{}, false, nil
			}
			return domain.IssueStateAndLabels{}, false, err
		}
		iss := normalizeIssue(c, a.cardState(lists, c))
		return domain.IssueStateAndLabels{State: iss.State, Labels: iss.Labels}, true, nil
	})
}

// cardState returns the name of the card's list. A card out of view, which
// is one that is archived, in an archived list, or on another board, keeps
// its state only when it is terminal; otherwise it has none, so work on it
// stops.
func (a *TrelloAdapter) cardState(lists []list, c card) string {
	l, ok := listByID(lists, c.IDList)
	if !ok {
		return ""
	}
	if c.Closed || l.Closed {
		if _, terminal := typeutil.LowerSet(a.TrackerStates().Terminal)[strings.ToLower(l.Name)]; !terminal {
			return ""
		}
	}
	return l.Name
}

// TransitionIssue moves the card to the open list named targetState,
// matched ignoring letter case. Two open lists with the same name make
// the transition fail with a payload error naming the state. An
// archived card, a card in an archived list or on another board, or a
// target with no open list also fails with a payload error.
func (a *TrelloAdapter) TransitionIssue(ctx context.Context, issueID string, targetState string) error {
	return trackermetrics.Track(a.metrics, "transition", func() error {
		c, err := a.fetchCard(ctx, issueID)
		if err != nil {
			if domain.IsNotFound(err) {
				return &domain.TrackerError{
					Kind:    domain.ErrTrackerNotFound,
					Message: fmt.Sprintf("issue not found: %s", issueID),
				}
			}
			return err
		}
		lists, err := a.fetchLists(ctx)
		if err != nil {
			return err
		}
		if c.Closed {
			return &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: fmt.Sprintf("issue %s is archived and cannot be transitioned", issueID),
			}
		}
		cur, ok := listByID(lists, c.IDList)
		if !ok {
			return &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: fmt.Sprintf("issue %s is not on the configured board and cannot be transitioned", issueID),
			}
		}
		if cur.Closed {
			return &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: fmt.Sprintf("issue %s is in an archived list and cannot be transitioned", issueID),
			}
		}
		var targets []list
		for _, l := range lists {
			if l.Closed {
				continue
			}
			if strings.EqualFold(l.Name, targetState) {
				targets = append(targets, l)
			}
		}
		if len(targets) == 0 {
			return &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: fmt.Sprintf("no open list named %q on the configured board", targetState),
			}
		}
		if len(targets) > 1 {
			return &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: fmt.Sprintf("more than one open list is named %q on the configured board; rename one list before transitioning to it", targetState),
			}
		}
		target := targets[0]
		if c.IDList == target.ID {
			return nil
		}
		payload, err := json.Marshal(map[string]any{"idList": target.ID})
		if err != nil {
			return payloadError("failed to marshal transition request", err)
		}
		_, err = a.client.Send(ctx, http.MethodPut, cardPath(issueID, ""), bytes.NewReader(payload))
		return err
	})
}

// CommentIssue posts one comment and returns the created action's id
// from that single create response. It sends no other request.
func (a *TrelloAdapter) CommentIssue(ctx context.Context, issueID string, text string) (string, error) {
	var commentID string
	err := trackermetrics.Track(a.metrics, "comment", func() error {
		id, err := a.postComment(ctx, issueID, text)
		commentID = id
		return err
	})
	if err != nil {
		return "", err
	}
	return commentID, nil
}

func (a *TrelloAdapter) postComment(ctx context.Context, ref, text string) (string, error) {
	payload, err := json.Marshal(map[string]any{"text": text})
	if err != nil {
		return "", payloadError("failed to marshal comment request", err)
	}
	resp, err := a.client.Send(ctx, http.MethodPost, cardPath(ref, "/actions/comments"), bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	var created action
	if err := json.Unmarshal(resp, &created); err != nil {
		return "", payloadError("failed to parse comment create response", err)
	}
	if created.ID == "" {
		return "", &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: "comment create response carries no comment id",
		}
	}
	return created.ID, nil
}

// AddLabel adds the named board label to the card, creating the board
// label with a default color first when no label of that name exists.
// Two board labels may share a name; the first in board order is used.
func (a *TrelloAdapter) AddLabel(ctx context.Context, issueID string, label string) error {
	return trackermetrics.Track(a.metrics, "add_label", func() error {
		return issuekit.AddIssueLabel(ctx, label, a.labelOps(issueID))
	})
}

// RemoveLabel removes every label of the card naming label, ignoring
// letter case, and sends no write when the card carries none.
func (a *TrelloAdapter) RemoveLabel(ctx context.Context, issueID string, label string) error {
	return trackermetrics.Track(a.metrics, "remove_label", func() error {
		return issuekit.RemoveIssueLabel(ctx, label, a.labelOps(issueID))
	})
}

func (a *TrelloAdapter) labelOps(issueID string) issuekit.IssueLabelOps {
	return issuekit.IssueLabelOps{
		Read: func(ctx context.Context) ([]issuekit.IssueLabel, error) {
			c, err := a.fetchCard(ctx, issueID)
			if err != nil {
				return nil, err
			}
			out := make([]issuekit.IssueLabel, len(c.Labels))
			for i, lab := range c.Labels {
				out[i] = issuekit.IssueLabel{Name: lab.Name, ID: lab.ID}
			}
			return out, nil
		},
		Add: func(ctx context.Context, name string) (issuekit.LabelWrite, error) {
			return issuekit.LabelWrite{}, a.addLabel(ctx, issueID, name)
		},
		Remove: func(ctx context.Context, labels []issuekit.IssueLabel) (issuekit.LabelWrite, error) {
			for _, lab := range labels {
				path := cardPath(issueID, "/idLabels/"+url.PathEscape(lab.ID))
				if err := a.client.SendNoBody(ctx, http.MethodDelete, path); err != nil {
					return issuekit.LabelWrite{}, err
				}
			}
			return issuekit.LabelWrite{}, nil
		},
	}
}

func (a *TrelloAdapter) addLabel(ctx context.Context, ref, name string) error {
	catalog, err := a.fetchBoardLabels(ctx)
	if err != nil {
		return err
	}
	var match *label
	for i := range catalog {
		if strings.EqualFold(catalog[i].Name, name) {
			match = &catalog[i]
			break
		}
	}
	if match == nil {
		created, err := a.createBoardLabel(ctx, name)
		if err != nil {
			return err
		}
		match = &created
	}
	// The card may already carry this label id; the attach is still sent
	// because issuekit verifies by read, and Trello treats a repeat
	// attach as success. Avoid a duplicate when the card already carries
	// the matched id so a second variant is not stacked.
	if c, err := a.fetchCard(ctx, ref); err == nil {
		for _, lab := range c.Labels {
			if lab.ID == match.ID {
				return nil
			}
		}
	}
	payload, err := json.Marshal(map[string]any{"value": match.ID})
	if err != nil {
		return payloadError("failed to marshal label request", err)
	}
	_, err = a.client.Send(ctx, http.MethodPost, cardPath(ref, "/idLabels"), bytes.NewReader(payload))
	return err
}

// createBoardLabel creates a board label with a default color. The
// operator's configured label name is carried as written.
func (a *TrelloAdapter) createBoardLabel(ctx context.Context, name string) (label, error) {
	payload, err := json.Marshal(map[string]any{
		"name": name, "color": "blue",
	})
	if err != nil {
		return label{}, payloadError("failed to marshal label create request", err)
	}
	resp, err := a.client.Send(ctx, http.MethodPost, a.boardPath("/labels"), bytes.NewReader(payload))
	if err != nil {
		return label{}, err
	}
	var created label
	if err := json.Unmarshal(resp, &created); err != nil {
		return label{}, payloadError("failed to parse label create response", err)
	}
	if created.ID == "" {
		return label{}, &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: "label create response carries no label id",
		}
	}
	return created, nil
}

// resolveAssignee resolves an assignee filter value to a member id:
// "me" is the credential's account (resolved once and cached), anything
// else is a username read from the board's members. An unknown username
// fails the read with a payload error; an unresolvable credential
// account fails with the underlying auth/transport error. The caller
// returns no issue in either case.
func (a *TrelloAdapter) resolveAssignee(ctx context.Context, value string) (string, error) {
	if value == "me" {
		m, err := a.meMember(ctx)
		if err != nil {
			return "", err
		}
		return m.ID, nil
	}
	members, err := a.fetchBoardMembers(ctx)
	if err != nil {
		return "", err
	}
	for _, m := range members {
		if strings.EqualFold(m.Username, value) {
			a.rememberUsername(m)
			return m.ID, nil
		}
	}
	return "", &domain.TrackerError{
		Kind:    domain.ErrTrackerPayload,
		Message: fmt.Sprintf("query_filter assignee %q matches no member of the configured board", value),
	}
}

// rememberUsername records a member's username for CommentMentioning.
func (a *TrelloAdapter) rememberUsername(m member) {
	if m.ID == "" || m.Username == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.usernames == nil {
		a.usernames = make(map[string]string)
	}
	a.usernames[m.ID] = m.Username
}

// rememberUsernames records every member's username from a board read.
func (a *TrelloAdapter) rememberUsernames(members []member) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.usernames == nil {
		a.usernames = make(map[string]string)
	}
	for _, m := range members {
		if m.ID != "" && m.Username != "" {
			a.usernames[m.ID] = m.Username
		}
	}
}

// usernameOf returns the remembered username for a member id.
func (a *TrelloAdapter) usernameOf(id string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	u, ok := a.usernames[id]
	return u, ok
}

// fetchLists reads every list of the configured board, archived ones
// included, so callers can tell an archived list from an unknown one.
func (a *TrelloAdapter) fetchLists(ctx context.Context) ([]list, error) {
	body, _, err := a.client.Get(ctx, a.boardPath("/lists"), url.Values{"filter": {"all"}})
	if err != nil {
		return nil, err
	}
	var lists []list
	if err := json.Unmarshal(body, &lists); err != nil {
		return nil, payloadError("failed to parse board lists response", err)
	}
	return lists, nil
}

// fetchBoardCards reads every open card on the board, newest first, because
// the before cursor works on creation time. Cards on other boards never appear here
// because the route is board-scoped.
func (a *TrelloAdapter) fetchBoardCards(ctx context.Context) ([]card, error) {
	var cards []card
	before := ""
	for {
		params := url.Values{
			"fields": {"id,shortLink,shortUrl,url,name,desc,closed,idBoard,idList,idMembers,labels,dateLastActivity"},
			"filter": {"open"},
			"sort":   {"-id"},
			"limit":  {strconv.Itoa(cardPageLimit)},
		}
		if before != "" {
			params.Set("before", before)
		}
		body, _, err := a.client.Get(ctx, a.boardPath("/cards"), params)
		if err != nil {
			return nil, err
		}
		var page []card
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, payloadError("failed to parse board cards response", err)
		}
		cards = append(cards, page...)
		if len(page) < cardPageLimit || page[len(page)-1].ID == before {
			break
		}
		before = page[len(page)-1].ID
	}
	return cards, nil
}

// fetchCard reads one card by id or short link.
func (a *TrelloAdapter) fetchCard(ctx context.Context, ref string) (card, error) {
	params := url.Values{
		"fields": {"id,shortLink,shortUrl,url,name,desc,closed,idBoard,idList,idMembers,labels,dateLastActivity"},
	}
	body, _, err := a.client.Get(ctx, cardPath(ref, ""), params)
	if err != nil {
		return card{}, err
	}
	var c card
	if err := json.Unmarshal(body, &c); err != nil {
		return card{}, payloadError("failed to parse card response", err)
	}
	return c, nil
}

// fetchComments reads a card's comment actions, newest first from the
// route, and returns them oldest first.
func (a *TrelloAdapter) fetchComments(ctx context.Context, ref string) ([]domain.Comment, error) {
	var all []action
	before := ""
	for {
		params := url.Values{
			"filter":        {"commentCard"},
			"memberCreator": {"true"},
			"limit":         {strconv.Itoa(commentPageLimit)},
		}
		if before != "" {
			params.Set("before", before)
		}
		body, _, err := a.client.Get(ctx, cardPath(ref, "/actions"), params)
		if err != nil {
			return nil, err
		}
		var page []action
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, payloadError("failed to parse card actions response", err)
		}
		all = append(all, page...)
		if len(page) == 0 {
			break
		}
		before = page[len(page)-1].ID
		if len(page) < commentPageLimit {
			break
		}
	}
	comments, err := normalizeComments(all)
	if err != nil {
		return nil, err
	}
	return comments, a.readMentions(ctx, comments)
}

// fetchBoardLabels reads the board's label catalog.
func (a *TrelloAdapter) fetchBoardLabels(ctx context.Context) ([]label, error) {
	body, _, err := a.client.Get(ctx, a.boardPath("/labels"), url.Values{"limit": {"1000"}})
	if err != nil {
		return nil, err
	}
	var labels []label
	if err := json.Unmarshal(body, &labels); err != nil {
		return nil, payloadError("failed to parse board labels response", err)
	}
	return labels, nil
}

// fetchBoardMembers reads the board's members and remembers their
// usernames for mentions.
func (a *TrelloAdapter) fetchBoardMembers(ctx context.Context) ([]member, error) {
	body, _, err := a.client.Get(ctx, a.boardPath("/members"), nil)
	if err != nil {
		return nil, err
	}
	var members []member
	if err := json.Unmarshal(body, &members); err != nil {
		return nil, payloadError("failed to parse board members response", err)
	}
	a.rememberUsernames(members)
	return members, nil
}

// meMember resolves the credential's account and caches it. A failure is
// not remembered, so the next read tries again.
func (a *TrelloAdapter) meMember(ctx context.Context) (member, error) {
	a.mu.Lock()
	me := a.me
	a.mu.Unlock()
	if me != nil {
		return *me, nil
	}
	body, _, err := a.client.Get(ctx, "/members/me", nil)
	if err != nil {
		return member{}, err
	}
	var m member
	if err := json.Unmarshal(body, &m); err != nil {
		return member{}, payloadError("failed to parse current member response", err)
	}
	if m.ID == "" {
		return member{}, payloadError("current member response carries no id", nil)
	}
	a.mu.Lock()
	a.me = &m
	a.mu.Unlock()
	a.rememberUsername(m)
	return m, nil
}
