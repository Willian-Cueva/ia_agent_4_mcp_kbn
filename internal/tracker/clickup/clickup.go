// Package clickup implements [domain.TrackerAdapter] for ClickUp.
// Tasks of one List are read as issues: the List status name is the
// issue state, tags are its labels, and a "waiting on" dependency is a
// blocker. Registered under kind "clickup" via an init function.
package clickup

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
	"github.com/sortie-ai/sortie/internal/issuekit"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/trackermetrics"
	"github.com/sortie-ai/sortie/internal/typeutil"
)

func init() {
	registry.Trackers.RegisterWithMeta("clickup", NewClickUpAdapter, registry.TrackerMeta{
		RequiresProject:       true,
		RequiresAPIKey:        true,
		ValidateTrackerConfig: validateConfig,
		BlockerSource:         registry.BlockersFromCandidates,
		Setup: &registry.TrackerSetup{
			Endpoint:     defaultEndpoint,
			EndpointHelp: "Address of the ClickUp API. Leave it as it is.",
			ProjectHelp:  "List id: the number at the end of the List address, after /li/.",
			TokenHelp:    "ClickUp personal token: Settings, Apps. It starts with pk_.",
			FilterHelp:   "For example: label=backend",
		},
	})
}

// Compile-time interface satisfaction checks.
var (
	_ domain.TrackerAdapter = (*ClickUpAdapter)(nil)
	_ domain.UserMentioner  = (*ClickUpAdapter)(nil)
	_ domain.BoardReader    = (*ClickUpAdapter)(nil)
	_ domain.ProjectLinker  = (*ClickUpAdapter)(nil)
)

const defaultEndpoint = "https://api.clickup.com/api"

// maxTasksPerPage is the Get Tasks page size the API returns.
const maxTasksPerPage = 100

// maxListMembersPages bounds member pagination walks.
const maxListMembersPages = 10

// ClickUpAdapter implements [domain.TrackerAdapter] against the
// ClickUp API v2. Safe for concurrent use.
type ClickUpAdapter struct {
	*issuekit.StateSource
	client      *httpkit.Client
	listID      string
	metrics     domain.Metrics
	filter      clickupFilter
	workspaceID string

	teamMu sync.Mutex
	teamID string // empty until configured or resolved
}

// NewClickUpAdapter creates a [ClickUpAdapter] from adapter
// configuration. Required: "api_key" (the personal token, sent
// unchanged in Authorization) and "project" (the numeric List id).
// Optional: "endpoint" (defaults to https://api.clickup.com/api),
// "workspace_id" (the Workspace id custom-id lookups need),
// "query_filter" (a URL query fragment: assignee=me, assignee=<numeric
// id>, or repeatable label=<name>), "active_states",
// "terminal_states", "handoff_state", "in_progress_state", and
// "user_agent". Config errors name the field and never print the
// credential.
func NewClickUpAdapter(config map[string]any) (domain.TrackerAdapter, error) {
	apiKey, fault := typeutil.StringField(config, "api_key")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, &domain.TrackerError{Kind: domain.ErrMissingTrackerAPIKey, Message: "missing required config key: api_key"}
	}

	project, fault := typeutil.StringField(config, "project")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	if strings.TrimSpace(project) == "" {
		return nil, &domain.TrackerError{Kind: domain.ErrMissingTrackerProject, Message: "missing required config key: project"}
	}
	listID := strings.TrimSpace(project)
	if !isNumericID(listID) {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("project must be the numeric ClickUp List id, got %q", listID)}
	}

	endpointRaw, fault := typeutil.StringField(config, "endpoint")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	// The rejected text is not repeated: it may hold a misplaced token.
	endpoint, ok := httpkit.ResolveEndpoint(endpointRaw, defaultEndpoint)
	if !ok {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "tracker.endpoint must be a URL with a scheme and host"}
	}

	workspaceID, fault := typeutil.StringField(config, "workspace_id")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	workspaceID = strings.TrimSpace(workspaceID)

	rawFilter, fault := typeutil.StringField(config, "query_filter")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	filter, err := parseClickUpFilter(rawFilter)
	if err != nil {
		return nil, err
	}

	states, err := issuekit.TrackerStatesFromConfig(config)
	if err != nil {
		return nil, err
	}

	userAgent, fault := typeutil.StringField(config, "user_agent")
	if fault != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fault.Error()}
	}
	if userAgent == "" {
		userAgent = "sortie/dev"
	}

	return &ClickUpAdapter{
		StateSource: issuekit.NewStateSource(states),
		client:      newClickUpClient(endpoint.Base, apiKey, userAgent),
		listID:      listID,
		filter:      filter,
		workspaceID: workspaceID,
		teamID:      workspaceID,
	}, nil
}

// SetMetrics configures the metrics recorder. Safe to call before any
// adapter operations; not safe concurrently with them.
func (a *ClickUpAdapter) SetMetrics(m domain.Metrics) { a.metrics = m }

// ProjectURL returns the web address of the configured List, or "" when
// the configuration names no workspace, which the address needs.
func (a *ClickUpAdapter) ProjectURL() string {
	if a.workspaceID == "" {
		return ""
	}
	return "https://app.clickup.com/" + a.workspaceID + "/v/li/" + a.listID
}

func isNumericID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

type clickupFilter struct {
	assigneeID string
	assigneeMe bool
	labels     []string
	excluded   []string
}

// parseClickUpFilter parses tracker.query_filter, a URL query fragment
// over assignee, label, and exclude_label. It rejects anything else loudly:
// a dropped filter would dispatch other people's work.
func parseClickUpFilter(raw string) (clickupFilter, error) {
	var out clickupFilter
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	if strings.Contains(raw, "#") {
		return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "tracker.query_filter must not contain a fragment"}
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("tracker.query_filter is not a valid url query: %v", err)}
	}
	for segment := range strings.SplitSeq(raw, "&") {
		if segment == "" {
			return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "tracker.query_filter has an empty segment"}
		}
		if !strings.Contains(segment, "=") {
			return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("tracker.query_filter segment %q is not a key=value pair", segment)}
		}
	}
	for key := range values {
		switch key {
		case "assignee", "label", "exclude_label":
		default:
			return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("tracker.query_filter key %q is not supported; use assignee, label, or exclude_label", key)}
		}
	}
	assignees := values["assignee"]
	if len(assignees) > 1 {
		return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "tracker.query_filter accepts at most one assignee"}
	}
	if len(assignees) == 1 {
		switch {
		case assignees[0] == "":
			return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "tracker.query_filter assignee must not be empty"}
		case assignees[0] == "me":
			out.assigneeMe = true
		case isNumericID(assignees[0]):
			out.assigneeID = assignees[0]
		default:
			return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("tracker.query_filter assignee %q must be me or a numeric user id", assignees[0])}
		}
	}
	for _, label := range values["label"] {
		if strings.TrimSpace(label) == "" {
			return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "tracker.query_filter label must not be empty"}
		}
		out.labels = append(out.labels, label)
	}
	for _, label := range values["exclude_label"] {
		if strings.TrimSpace(label) == "" {
			return out, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "tracker.query_filter exclude_label must not be empty"}
		}
		out.excluded = append(out.excluded, label)
	}
	return out, nil
}

// FetchCandidateIssues returns the tasks in configured active states.
// An empty active list returns no issue and sends no request.
func (a *ClickUpAdapter) FetchCandidateIssues(ctx context.Context) ([]domain.Issue, error) {
	active := a.TrackerStates().Active
	if len(active) == 0 {
		return []domain.Issue{}, nil
	}
	var issues []domain.Issue
	err := trackermetrics.Track(a.metrics, "fetch_candidates", func() error {
		var fetchErr error
		issues, fetchErr = a.fetchListIssues(ctx, active, true)
		return fetchErr
	})
	if err != nil {
		return nil, err
	}
	return issues, nil
}

// FetchIssuesByStates returns issues in the specified states.
func (a *ClickUpAdapter) FetchIssuesByStates(ctx context.Context, states []string) ([]domain.Issue, error) {
	if len(states) == 0 {
		return []domain.Issue{}, nil
	}
	var issues []domain.Issue
	err := trackermetrics.Track(a.metrics, "fetch_by_states", func() error {
		var fetchErr error
		issues, fetchErr = a.fetchListIssues(ctx, states, false)
		return fetchErr
	})
	if err != nil {
		return nil, err
	}
	return issues, nil
}

// fetchListIssues reads the whole List and keeps the tasks whose
// status name matches states ignoring case. Archived tasks are never
// candidates. applyFilter adds the configured query filter.
func (a *ClickUpAdapter) fetchListIssues(ctx context.Context, states []string, applyFilter bool) ([]domain.Issue, error) {
	params := url.Values{
		"include_closed": {"true"},
		"include_timl":   {"true"},
		"subtasks":       {"true"},
	}
	var assignee string
	if applyFilter {
		var err error
		if assignee, err = a.filterAssignee(ctx); err != nil {
			return nil, err
		}
		if assignee != "" {
			params["assignees[]"] = []string{assignee}
		}
	}
	tasks, err := a.fetchAllTasks(ctx, params)
	if err != nil {
		return nil, err
	}
	want := typeutil.LowerSet(states)
	byID := make(map[string]clickupTask, len(tasks))
	for _, task := range tasks {
		byID[task.ID] = task
	}
	issues := make([]domain.Issue, 0, len(tasks))
	for _, task := range tasks {
		if task.Archived {
			continue
		}
		if _, ok := want[strings.ToLower(task.Status.Status)]; !ok {
			continue
		}
		if applyFilter && (!assignedTo(task, assignee) || !a.matchesLabels(task)) {
			continue
		}
		issue := normalizeTask(task)
		issue.Comments = nil
		issue.BlockedBy = a.resolveBlockers(ctx, task, byID)
		issues = append(issues, issue)
	}
	return issues, nil
}

// assignedTo repeats the assignee filter on the task itself, so a request
// parameter the API ignores never yields somebody else's work.
func assignedTo(task clickupTask, userID string) bool {
	return userID == "" || slices.ContainsFunc(task.Assignees, func(u clickupUser) bool {
		return strconv.FormatInt(u.ID, 10) == userID
	})
}

func (a *ClickUpAdapter) matchesLabels(task clickupTask) bool {
	if len(a.filter.labels) == 0 && len(a.filter.excluded) == 0 {
		return true
	}
	have := make(map[string]struct{}, len(task.Tags))
	for _, tag := range task.Tags {
		have[strings.ToLower(tagName(tag))] = struct{}{}
	}
	for _, want := range a.filter.labels {
		if _, ok := have[strings.ToLower(want)]; !ok {
			return false
		}
	}
	for _, unwanted := range a.filter.excluded {
		if _, ok := have[strings.ToLower(unwanted)]; ok {
			return false
		}
	}
	return true
}

// filterAssignee resolves the configured assignee filter to a user id.
// assignee=me resolves the credential's account; a failure fails the
// read so no issue is returned under a dropped filter.
func (a *ClickUpAdapter) filterAssignee(ctx context.Context) (string, error) {
	if a.filter.assigneeID != "" {
		return a.filter.assigneeID, nil
	}
	if !a.filter.assigneeMe {
		return "", nil
	}
	user, err := a.authorizedUser(ctx)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(user.ID, 10), nil
}

type authorizedUserResponse struct {
	User clickupUser `json:"user"`
}

func (a *ClickUpAdapter) authorizedUser(ctx context.Context) (clickupUser, error) {
	body, _, err := a.client.Get(ctx, "/v2/user", nil)
	if err != nil {
		return clickupUser{}, err
	}
	var resp authorizedUserResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return clickupUser{}, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse authorized user response", Err: err}
	}
	if resp.User.ID == 0 {
		return clickupUser{}, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "authorized user response carries no user id"}
	}
	return resp.User, nil
}

type tasksResponse struct {
	Tasks    []clickupTask `json:"tasks"`
	LastPage bool          `json:"last_page"`
}

// fetchAllTasks walks every page of Get Tasks (100 per page, page
// zero-based, last_page marks the end).
func (a *ClickUpAdapter) fetchAllTasks(ctx context.Context, base url.Values) ([]clickupTask, error) {
	tasks := make([]clickupTask, 0)
	for page := 0; ; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		params := cloneValues(base)
		params.Set("page", strconv.Itoa(page))
		body, _, err := a.client.Get(ctx, "/v2/list/"+a.listID+"/task", params)
		if err != nil {
			return nil, err
		}
		var resp tasksResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse tasks response", Err: err}
		}
		tasks = append(tasks, resp.Tasks...)
		if resp.LastPage || len(resp.Tasks) == 0 {
			return tasks, nil
		}
	}
}

func cloneValues(values url.Values) url.Values {
	out := make(url.Values, len(values))
	for key, src := range values {
		out[key] = append([]string(nil), src...)
	}
	return out
}

// resolveBlockers returns the tasks the task waits on with their current
// state. Both ends of a relation carry the same entry, where task_id waits
// on depends_on, so an entry whose task_id is another task blocks that one.
// Blockers missing from known are read by id and added to it. An unreadable
// blocker keeps an empty state, which the dispatch gate reads as not
// finished.
func (a *ClickUpAdapter) resolveBlockers(ctx context.Context, task clickupTask, known map[string]clickupTask) []domain.BlockerRef {
	refs := make([]domain.BlockerRef, 0)
	for _, dep := range task.Dependencies {
		if dep.TaskID != task.ID || dep.DependsOn == "" {
			continue
		}
		other, ok := known[dep.DependsOn]
		if !ok {
			var err error
			if other, err = a.fetchTask(ctx, dep.DependsOn, false); err != nil {
				refs = append(refs, domain.BlockerRef{ID: dep.DependsOn, Identifier: dep.DependsOn})
				continue
			}
			known[dep.DependsOn] = other
		}
		refs = append(refs, blockerRef(other, dep.DependsOn))
	}
	return refs
}

// blockerRef builds the ref for one blocker. The id argument is the
// id the dependency named, so the ref stays keyed by it even when the
// read-back task reports a different stable id.
func blockerRef(task clickupTask, id string) domain.BlockerRef {
	if id == "" {
		id = task.ID
	}
	return domain.BlockerRef{
		ID:         id,
		Identifier: identifierOf(task),
		State:      task.Status.Status,
	}
}

func identifierOf(task clickupTask) string {
	if task.CustomID != nil && *task.CustomID != "" {
		return *task.CustomID
	}
	return task.ID
}

// FetchIssueByID returns one fully populated issue including comments
// oldest first.
func (a *ClickUpAdapter) FetchIssueByID(ctx context.Context, issueID string) (domain.Issue, error) {
	var issue domain.Issue
	err := trackermetrics.Track(a.metrics, "fetch_issue", func() error {
		task, err := a.fetchTask(ctx, issueID, false)
		if err != nil {
			return err
		}
		issue = normalizeTask(task)
		issue.BlockedBy = a.resolveBlockers(ctx, task, map[string]clickupTask{})
		comments, err := a.fetchComments(ctx, task.ID)
		if err != nil {
			return err
		}
		issue.Comments = comments
		return nil
	})
	if err != nil {
		return domain.Issue{}, err
	}
	return issue, nil
}

// FetchIssueComments returns the issue's comments oldest first.
func (a *ClickUpAdapter) FetchIssueComments(ctx context.Context, issueID string) ([]domain.Comment, error) {
	comments := make([]domain.Comment, 0)
	err := trackermetrics.Track(a.metrics, "fetch_comments", func() error {
		var fetchErr error
		comments, fetchErr = a.fetchComments(ctx, issueID)
		return fetchErr
	})
	if err != nil {
		return nil, err
	}
	return comments, nil
}

type commentsResponse struct {
	Comments []clickupComment `json:"comments"`
}

// fetchComments pages newest first with start/start_id cursor pairs, adds
// the replies in each comment's thread, and returns all oldest first. A page that repeats the cursor
// comment ends the walk, as does a page with no new comments.
func (a *ClickUpAdapter) fetchComments(ctx context.Context, issueID string) ([]domain.Comment, error) {
	var held []clickupComment
	var start, startID string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		params := url.Values{}
		if startID != "" {
			params.Set("start", start)
			params.Set("start_id", startID)
		}
		body, _, err := a.client.Get(ctx, "/v2/task/"+url.PathEscape(issueID)+"/comment", params)
		if err != nil {
			if domain.IsNotFound(err) {
				return nil, &domain.TrackerError{Kind: domain.ErrTrackerNotFound, Message: fmt.Sprintf("issue not found: %s", issueID)}
			}
			return nil, err
		}
		var resp commentsResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse comments response", Err: err}
		}
		if len(resp.Comments) == 0 {
			break
		}
		fresh := 0
		for _, c := range resp.Comments {
			if startID != "" && c.ID.String() == startID {
				continue
			}
			held = append(held, c)
			fresh++
		}
		if fresh == 0 {
			break
		}
		last := resp.Comments[len(resp.Comments)-1]
		if last.ID.String() == startID {
			break
		}
		start, startID = last.Date.String(), last.ID.String()
	}
	for _, c := range slices.Clone(held) {
		if count := c.ReplyCount.String(); count == "" || count == "0" {
			continue
		}
		body, _, err := a.client.Get(ctx, "/v2/comment/"+url.PathEscape(c.ID.String())+"/reply", nil)
		if err != nil {
			return nil, err
		}
		var resp commentsResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse comment replies response", Err: err}
		}
		held = append(held, resp.Comments...)
	}
	comments := normalizeComments(held)
	slices.SortFunc(comments, func(x, y domain.Comment) int {
		return cmp.Or(strings.Compare(x.CreatedAt, y.CreatedAt), strings.Compare(x.ID, y.ID))
	})
	return slices.CompactFunc(comments, func(x, y domain.Comment) bool { return x.ID == y.ID }), nil
}

// FetchIssueStatesByIDs returns the current state of each requested
// task id. Missing tasks are omitted.
func (a *ClickUpAdapter) FetchIssueStatesByIDs(ctx context.Context, issueIDs []string) (map[string]string, error) {
	if len(issueIDs) == 0 {
		return map[string]string{}, nil
	}
	var reads map[string]domain.IssueStateAndLabels
	err := trackermetrics.Track(a.metrics, "fetch_states_by_ids", func() error {
		var fetchErr error
		reads, fetchErr = a.fetchStatesAndLabels(ctx, issueIDs)
		return fetchErr
	})
	if err != nil {
		return nil, err
	}
	return issuekit.StatesOf(reads), nil
}

// FetchIssueStatesAndLabelsByIDs returns each task's state and
// complete label set.
func (a *ClickUpAdapter) FetchIssueStatesAndLabelsByIDs(ctx context.Context, issueIDs []string) (map[string]domain.IssueStateAndLabels, error) {
	if len(issueIDs) == 0 {
		return map[string]domain.IssueStateAndLabels{}, nil
	}
	var reads map[string]domain.IssueStateAndLabels
	err := trackermetrics.Track(a.metrics, "fetch_states_by_ids", func() error {
		var fetchErr error
		reads, fetchErr = a.fetchStatesAndLabels(ctx, issueIDs)
		return fetchErr
	})
	if err != nil {
		return nil, err
	}
	return reads, nil
}

func (a *ClickUpAdapter) fetchStatesAndLabels(ctx context.Context, issueIDs []string) (map[string]domain.IssueStateAndLabels, error) {
	return issuekit.ReadStates(ctx, issueIDs, func(ctx context.Context, id string) (domain.IssueStateAndLabels, bool, error) {
		return a.readState(ctx, id, false)
	})
}

func (a *ClickUpAdapter) readState(ctx context.Context, id string, custom bool) (domain.IssueStateAndLabels, bool, error) {
	task, err := a.fetchTask(ctx, id, custom)
	if err != nil {
		if domain.IsNotFound(err) {
			err = nil
		}
		return domain.IssueStateAndLabels{}, false, err
	}
	return domain.IssueStateAndLabels{
		State:  task.Status.Status,
		Labels: issuekit.NormalizeLabels(tagNames(task.Tags)),
	}, true, nil
}

// FetchIssueStatesByIdentifiers resolves each identifier with one read. A
// custom id has a dash, such as PROJ-7, and a native id never has one; the
// custom lookup needs the workspace id.
func (a *ClickUpAdapter) FetchIssueStatesByIdentifiers(ctx context.Context, identifiers []string) (map[string]string, error) {
	if len(identifiers) == 0 {
		return map[string]string{}, nil
	}
	var reads map[string]domain.IssueStateAndLabels
	err := trackermetrics.Track(a.metrics, "fetch_states_by_identifiers", func() error {
		var fetchErr error
		reads, fetchErr = issuekit.ReadStates(ctx, identifiers, func(ctx context.Context, identifier string) (domain.IssueStateAndLabels, bool, error) {
			return a.readState(ctx, identifier, strings.Contains(identifier, "-"))
		})
		return fetchErr
	})
	if err != nil {
		return nil, err
	}
	return issuekit.StatesOf(reads), nil
}

// workspaceTeamID returns the configured workspace id, or the only one the
// credential can see, which is resolved once. A failure is not remembered.
func (a *ClickUpAdapter) workspaceTeamID(ctx context.Context) (string, error) {
	a.teamMu.Lock()
	defer a.teamMu.Unlock()
	if a.teamID != "" {
		return a.teamID, nil
	}
	teams, err := a.fetchTeams(ctx)
	if err != nil {
		return "", err
	}
	if len(teams) != 1 {
		return "", &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("the token can see %d workspaces; set clickup.workspace_id to look up custom task ids", len(teams))}
	}
	a.teamID = teams[0].ID
	return a.teamID, nil
}

func (a *ClickUpAdapter) fetchTeams(ctx context.Context) ([]clickupTeam, error) {
	body, _, err := a.client.Get(ctx, "/v2/team", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Teams []clickupTeam `json:"teams"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse teams response", Err: err}
	}
	return resp.Teams, nil
}

type clickupTeam struct {
	ID      string `json:"id"`
	Members []struct {
		User clickupUser `json:"user"`
	} `json:"members"`
}

func (a *ClickUpAdapter) fetchTask(ctx context.Context, issueID string, custom bool) (clickupTask, error) {
	params := url.Values{}
	if custom {
		teamID, err := a.workspaceTeamID(ctx)
		if err != nil {
			return clickupTask{}, err
		}
		params.Set("custom_task_ids", "true")
		params.Set("team_id", teamID)
	}
	body, _, err := a.client.Get(ctx, "/v2/task/"+url.PathEscape(issueID), params)
	if err != nil {
		if domain.IsNotFound(err) {
			return clickupTask{}, &domain.TrackerError{Kind: domain.ErrTrackerNotFound, Message: fmt.Sprintf("issue not found: %s", issueID)}
		}
		return clickupTask{}, err
	}
	var task clickupTask
	if err := json.Unmarshal(body, &task); err != nil {
		return clickupTask{}, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse task response", Err: err}
	}
	return task, nil
}

// TransitionIssue moves a task to the target status. ClickUp accepts
// the status name directly, so the adapter first checks the List's
// statuses and fails with a payload error (no write) when the target
// is not one of them.
func (a *ClickUpAdapter) TransitionIssue(ctx context.Context, issueID string, targetState string) error {
	return trackermetrics.Track(a.metrics, "transition", func() error {
		states, err := a.fetchListStatuses(ctx)
		if err != nil {
			return err
		}
		found := false
		var canonical string
		for _, s := range states {
			if strings.EqualFold(s.Status, targetState) {
				found = true
				canonical = s.Status
				break
			}
		}
		if !found {
			return &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("no status %q on list %s for issue %s", targetState, a.listID, issueID)}
		}
		payload, err := json.Marshal(map[string]any{"status": canonical})
		if err != nil {
			return &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to marshal transition request", Err: err}
		}
		_, err = a.client.Send(ctx, http.MethodPut, "/v2/task/"+url.PathEscape(issueID), bytes.NewReader(payload))
		return err
	})
}

type listResponse struct {
	Statuses []clickupStatus `json:"statuses"`
}

func (a *ClickUpAdapter) fetchListStatuses(ctx context.Context) ([]clickupStatus, error) {
	body, _, err := a.client.Get(ctx, "/v2/list/"+a.listID, nil)
	if err != nil {
		return nil, err
	}
	var resp listResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse list response", Err: err}
	}
	return resp.Statuses, nil
}

// CommentIssue posts one plain-text comment and returns its identity
// from the create response. Exactly one create request is sent; there
// is no read-back.
func (a *ClickUpAdapter) CommentIssue(ctx context.Context, issueID string, text string) (string, error) {
	var commentID string
	err := trackermetrics.Track(a.metrics, "comment", func() error {
		id, err := a.postCommentText(ctx, issueID, text)
		commentID = id
		return err
	})
	if err != nil {
		return "", err
	}
	return commentID, nil
}

func (a *ClickUpAdapter) postCommentText(ctx context.Context, issueID, text string) (string, error) {
	payload, err := json.Marshal(map[string]any{
		"comment_text": text,
		"notify_all":   false,
	})
	if err != nil {
		return "", &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to marshal comment request", Err: err}
	}
	return a.sendComment(ctx, issueID, payload)
}

func (a *ClickUpAdapter) sendComment(ctx context.Context, issueID string, payload []byte) (string, error) {
	resp, err := a.client.Send(ctx, http.MethodPost, "/v2/task/"+url.PathEscape(issueID)+"/comment", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	var created struct {
		ID clickupFlexibleID `json:"id"`
	}
	if err := json.Unmarshal(resp, &created); err != nil {
		return "", &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse comment create response", Err: err}
	}
	if created.ID == "" {
		return "", &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "comment create response carries no comment id"}
	}
	return created.ID.String(), nil
}

// AddLabel adds one tag to the task and confirms it through the
// shared label driver.
func (a *ClickUpAdapter) AddLabel(ctx context.Context, issueID string, label string) error {
	return trackermetrics.Track(a.metrics, "add_label", func() error {
		return issuekit.AddIssueLabel(ctx, label, a.labelOps(issueID))
	})
}

// RemoveLabel removes every tag naming label, ignoring case.
func (a *ClickUpAdapter) RemoveLabel(ctx context.Context, issueID string, label string) error {
	return trackermetrics.Track(a.metrics, "remove_label", func() error {
		return issuekit.RemoveIssueLabel(ctx, label, a.labelOps(issueID))
	})
}

func (a *ClickUpAdapter) labelOps(issueID string) issuekit.IssueLabelOps {
	return issuekit.IssueLabelOps{
		Read: func(ctx context.Context) ([]issuekit.IssueLabel, error) {
			task, err := a.fetchTask(ctx, issueID, false)
			if err != nil {
				return nil, err
			}
			out := make([]issuekit.IssueLabel, len(task.Tags))
			for i, tag := range task.Tags {
				out[i] = issuekit.IssueLabel{Name: tagName(tag)}
			}
			return out, nil
		},
		Add: func(ctx context.Context, label string) (issuekit.LabelWrite, error) {
			err := a.client.SendNoBody(ctx, http.MethodPost, "/v2/task/"+url.PathEscape(issueID)+"/tag/"+url.PathEscape(label))
			return issuekit.LabelWrite{}, err
		},
		Remove: func(ctx context.Context, labels []issuekit.IssueLabel) (issuekit.LabelWrite, error) {
			for _, label := range labels {
				if err := a.client.SendNoBody(ctx, http.MethodDelete, "/v2/task/"+url.PathEscape(issueID)+"/tag/"+url.PathEscape(label.Name)); err != nil {
					return issuekit.LabelWrite{}, err
				}
			}
			return issuekit.LabelWrite{}, nil
		},
	}
}

// FetchBoardStates returns the List's statuses with their categories:
// open and unstarted wait, custom and active have started, closed is
// done. A status type the adapter does not know keeps an empty
// category.
func (a *ClickUpAdapter) FetchBoardStates(ctx context.Context) ([]domain.BoardState, error) {
	statuses, err := a.fetchListStatuses(ctx)
	if err != nil {
		return nil, err
	}
	states := make([]domain.BoardState, 0, len(statuses))
	seen := make(map[string]struct{}, len(statuses))
	for _, s := range statuses {
		if _, dup := seen[s.Status]; dup {
			continue
		}
		seen[s.Status] = struct{}{}
		states = append(states, domain.BoardState{Name: s.Status, Category: boardCategory(s.Type)})
	}
	return states, nil
}

func boardCategory(statusType string) domain.BoardCategory {
	switch strings.ToLower(statusType) {
	case "open", "unstarted":
		return domain.BoardWaiting
	case "custom", "active":
		return domain.BoardStarted
	case "done", "closed":
		return domain.BoardDone
	default:
		return ""
	}
}

// IssueFilter returns the tracker.query_filter for the wanted issues.
func (a *ClickUpAdapter) IssueFilter(want domain.IssueFilter) string {
	var parts []string
	if want.OwnOnly {
		parts = append(parts, "assignee=me")
	}
	if want.ExcludeLabel != "" {
		parts = append(parts, "exclude_label="+url.QueryEscape(want.ExcludeLabel))
	}
	if want.Extra != "" {
		parts = append(parts, want.Extra)
	}
	return strings.Join(parts, "&")
}

// FindUser returns the one person matching name by display name or
// email, ignoring case. Members are read from the List's explicit
// members plus the workspace roster, because a person with inherited
// access is absent from the former.
func (a *ClickUpAdapter) FindUser(ctx context.Context, name string) (domain.TrackerUser, error) {
	var found domain.TrackerUser
	err := trackermetrics.Track(a.metrics, "find_user", func() error {
		users, err := a.listMembers(ctx)
		if err != nil {
			return err
		}
		var matches []clickupUser
		for _, user := range users {
			if strings.EqualFold(user.Username, name) || strings.EqualFold(user.Email, name) {
				matches = append(matches, user)
			}
		}
		switch len(matches) {
		case 0:
			return &domain.TrackerError{Kind: domain.ErrTrackerNotFound, Message: fmt.Sprintf("nobody named %q is a member of list %s", name, a.listID)}
		case 1:
			found = domain.TrackerUser{ID: strconv.FormatInt(matches[0].ID, 10), Name: matches[0].Username}
			return nil
		default:
			return &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("%d people match %q; use an email address", len(matches), name)}
		}
	})
	if err != nil {
		return domain.TrackerUser{}, err
	}
	return found, nil
}

type membersResponse struct {
	Members []clickupUser `json:"members"`
}

// listMembers merges the List's explicit members with the members of the
// configured workspace, or of every visible one when none is configured.
// If the workspaces cannot be read, the explicit members are returned.
func (a *ClickUpAdapter) listMembers(ctx context.Context) ([]clickupUser, error) {
	body, _, err := a.client.Get(ctx, "/v2/list/"+a.listID+"/member", nil)
	if err != nil {
		return nil, err
	}
	var resp membersResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to parse list members response", Err: err}
	}
	merged := resp.Members
	teams, err := a.fetchTeams(ctx)
	if err != nil {
		return merged, nil
	}
	for _, team := range teams {
		if a.workspaceID != "" && team.ID != a.workspaceID {
			continue
		}
		for _, member := range team.Members {
			if !slices.ContainsFunc(merged, func(u clickupUser) bool { return u.ID == member.User.ID }) {
				merged = append(merged, member.User)
			}
		}
	}
	return merged, nil
}

// CommentMentioning posts text after a mention tag for user.
func (a *ClickUpAdapter) CommentMentioning(ctx context.Context, issueID string, user domain.TrackerUser, text string) (string, error) {
	var commentID string
	err := trackermetrics.Track(a.metrics, "comment", func() error {
		id, err := a.postMentionComment(ctx, issueID, user, text)
		commentID = id
		return err
	})
	if err != nil {
		return "", err
	}
	return commentID, nil
}

func (a *ClickUpAdapter) postMentionComment(ctx context.Context, issueID string, user domain.TrackerUser, text string) (string, error) {
	userID, err := strconv.ParseInt(strings.TrimSpace(user.ID), 10, 64)
	if err != nil {
		return "", &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: fmt.Sprintf("user id %q is not a numeric ClickUp user id", user.ID)}
	}
	payload, err := json.Marshal(map[string]any{
		"comment": []any{
			map[string]any{"type": "tag", "user": map[string]any{"id": userID}},
			map[string]any{"text": " " + text},
		},
		"notify_all": false,
	})
	if err != nil {
		return "", &domain.TrackerError{Kind: domain.ErrTrackerPayload, Message: "failed to marshal comment request", Err: err}
	}
	return a.sendComment(ctx, issueID, payload)
}

// millisToRFC3339 converts a millisecond-since-epoch string to
// RFC3339 with millisecond precision. An unparseable value returns
// empty.
func millisToRFC3339(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}
