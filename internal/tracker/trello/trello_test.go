package trello

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/adaptertest"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/registry"
)

const (
	testAPIKey    = "testkey:testtoken"
	testBoardID   = "65a1b2c30000000000000001"
	testBoardURL  = "https://trello.com/b/AbCd1234/board"
	secretToken   = "SUPERSECRETTOKENVALUE"
	defaultStates = "To Do,In Progress"
)

func hexID(n int) string {
	return fmt.Sprintf("65a1b2c3000000000000%04x", n)
}

// validTrelloConfig returns a config pointing at the fake server.
func validTrelloConfig(endpoint string) map[string]any {
	return map[string]any{
		"endpoint":        endpoint,
		"api_key":         testAPIKey,
		"project":         testBoardID,
		"active_states":   []any{"To Do", "In Progress"},
		"terminal_states": []any{"Done"},
	}
}

func mustTrelloAdapter(t *testing.T, config map[string]any) *TrelloAdapter {
	t.Helper()
	a, err := NewTrelloAdapter(config)
	if err != nil {
		t.Fatalf("NewTrelloAdapter: %v", err)
	}
	ta, ok := a.(*TrelloAdapter)
	if !ok {
		t.Fatalf("adapter type = %T, want *TrelloAdapter", a)
	}
	return ta
}

func assertKind(t *testing.T, err error, want domain.TrackerErrorKind) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected tracker error kind %q, got nil", want)
	}
	adaptertest.AssertTrackerErrorKind(t, err, want)
}

func issueIDs(issues []domain.Issue) []string {
	ids := make([]string, len(issues))
	for i, iss := range issues {
		ids[i] = iss.ID
	}
	return ids
}

func issueByID(t *testing.T, issues []domain.Issue, id string) domain.Issue {
	t.Helper()
	for _, iss := range issues {
		if iss.ID == id {
			return iss
		}
	}
	t.Fatalf("issues %v do not contain %s", issueIDs(issues), id)
	return domain.Issue{}
}

// ---- fake Trello server ----

type fakeLabel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Color   string `json:"color"`
	IDBoard string `json:"idBoard,omitempty"`
}

type fakeList struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Closed  bool   `json:"closed"`
	IDBoard string `json:"idBoard"`
}

type fakeMember struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	FullName string `json:"fullName"`
	Email    string `json:"email,omitempty"`
}

type fakeCard struct {
	ID               string      `json:"id"`
	ShortLink        string      `json:"shortLink"`
	ShortURL         string      `json:"shortUrl"`
	URL              string      `json:"url"`
	Name             string      `json:"name"`
	Desc             string      `json:"desc"`
	Closed           bool        `json:"closed"`
	IDBoard          string      `json:"idBoard"`
	IDList           string      `json:"idList"`
	IDMembers        []string    `json:"idMembers"`
	Labels           []fakeLabel `json:"labels"`
	DateLastActivity string      `json:"dateLastActivity"`
}

func (c *fakeCard) idLabels() []string {
	ids := make([]string, len(c.Labels))
	for i, l := range c.Labels {
		ids[i] = l.ID
	}
	return ids
}

type fakeAction struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	Date            string `json:"date"`
	IDMemberCreator string `json:"idMemberCreator"`
	Data            struct {
		Text string `json:"text"`
	} `json:"data"`
	MemberCreator fakeMember `json:"memberCreator"`
}

type recordedRequest struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   string
}

type fakeTrello struct {
	mu      sync.Mutex
	lists   []fakeList
	cards   []*fakeCard
	labels  []fakeLabel
	members []fakeMember
	// actions per card ID, newest first.
	actions map[string][]fakeAction

	meID string

	nextLabelID  int
	nextListID   int
	nextActionID int

	failMe            bool
	failCardsStatus   int
	failCardStatus    int
	failCommentStatus int
	omitCommentID     bool

	requests []recordedRequest
}

func newFakeTrello() *fakeTrello {
	me := fakeMember{ID: hexID(0x31), Username: "meuser", FullName: "Me Myself", Email: "me@example.com"}
	other := fakeMember{ID: hexID(0x32), Username: "other", FullName: "Other Person"}
	sam1 := fakeMember{ID: hexID(0x33), Username: "sam1", FullName: "Sam Smith"}
	sam2 := fakeMember{ID: hexID(0x34), Username: "sam2", FullName: "Sam Smith"}

	bug := fakeLabel{ID: hexID(0x21), Name: "Bug", Color: "red", IDBoard: testBoardID}
	bugBlue := fakeLabel{ID: hexID(0x24), Name: "Bug", Color: "blue", IDBoard: testBoardID}
	urgent := fakeLabel{ID: hexID(0x22), Name: "Urgent", Color: "orange", IDBoard: testBoardID}
	colorOnly := fakeLabel{ID: hexID(0x23), Name: "", Color: "sky", IDBoard: testBoardID}

	listTodo := hexID(0x02)
	listDoing := hexID(0x03)
	listDone := hexID(0x04)
	listArchived := hexID(0x05)

	mkCard := func(n int, short, name, listID string, labels []fakeLabel, members []string, closed bool) *fakeCard {
		if labels == nil {
			labels = []fakeLabel{}
		}
		return &fakeCard{
			ID: hexID(n), ShortLink: short, ShortURL: "https://trello.com/c/" + short,
			URL:  "https://trello.com/c/" + short + "/card-slug",
			Name: name, Desc: "Description of " + name, Closed: closed,
			IDBoard: testBoardID, IDList: listID, IDMembers: members,
			Labels: labels, DateLastActivity: "2026-01-02T10:00:00.000Z",
		}
	}

	c1 := mkCard(0x11, "aaAA1111", "Fix login bug", listTodo, []fakeLabel{bug}, []string{me.ID, other.ID}, false)
	c2 := mkCard(0x12, "bbBB2222", "Write docs", listDoing, []fakeLabel{urgent}, []string{other.ID}, false)
	c3 := mkCard(0x13, "ccCC3333", "Archived card", listTodo, []fakeLabel{bug}, []string{me.ID}, true)
	c4 := mkCard(0x14, "ddDD4444", "In archived list", listArchived, []fakeLabel{bug}, []string{me.ID}, false)
	c5 := mkCard(0x15, "eeEE5555", "Finished work", listDone, []fakeLabel{}, []string{me.ID}, false)
	c6 := mkCard(0x16, "ffFF6666", "Both labels", listTodo, []fakeLabel{bug, urgent}, []string{other.ID}, false)
	c7 := mkCard(0x17, "ggGG7777", "Color only label", listTodo, []fakeLabel{colorOnly}, []string{me.ID}, false)
	c8 := mkCard(0x18, "hhHH8888", "Other board card", listTodo, []fakeLabel{}, []string{me.ID}, false)
	c8.IDBoard = hexID(0x99)
	c9 := mkCard(0x19, "iiII9999", "Duplicate bug labels", listDoing, []fakeLabel{bug, bugBlue}, []string{other.ID}, false)

	mkAction := func(n int, date, text string, creator fakeMember) fakeAction {
		var a fakeAction
		a.ID = hexID(n)
		a.Type = "commentCard"
		a.Date = date
		a.IDMemberCreator = creator.ID
		a.Data.Text = text
		a.MemberCreator = creator
		return a
	}

	return &fakeTrello{
		lists: []fakeList{
			{ID: listTodo, Name: "To Do", Closed: false, IDBoard: testBoardID},
			{ID: listDoing, Name: "In Progress", Closed: false, IDBoard: testBoardID},
			{ID: listDone, Name: "Done", Closed: false, IDBoard: testBoardID},
			{ID: listArchived, Name: "Old Stuff", Closed: true, IDBoard: testBoardID},
			{ID: hexID(0x06), Name: "In Progress", Closed: true, IDBoard: testBoardID},
			{ID: hexID(0x07), Name: "Done", Closed: false, IDBoard: testBoardID},
		},
		cards:   []*fakeCard{c1, c2, c3, c4, c5, c6, c7, c8, c9},
		labels:  []fakeLabel{bug, urgent, colorOnly},
		members: []fakeMember{me, other, sam1, sam2},
		actions: map[string][]fakeAction{
			c1.ID: {
				mkAction(0xb2, "2026-01-02T10:00:00.000Z", "Second comment", other),
				mkAction(0xb1, "2026-01-01T09:00:00.000Z", "First comment", me),
			},
			c2.ID: {},
		},
		meID:         me.ID,
		nextLabelID:  0x40,
		nextListID:   0x50,
		nextActionID: 0xf0,
	}
}

func newFakeServer(t *testing.T) (*fakeTrello, string) {
	t.Helper()
	f := newFakeTrello()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL + "/1"
}

// newRejectingServer returns a server that answers every request with the
// plain-text 401 Trello returns for an invalid token.
func newRejectingServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid token"))
	}))
	t.Cleanup(srv.Close)
	return srv, srv.URL + "/1"
}

func (f *fakeTrello) setFailMe(v bool) { f.mu.Lock(); defer f.mu.Unlock(); f.failMe = v }
func (f *fakeTrello) setFailCardsStatus(v int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failCardsStatus = v
}
func (f *fakeTrello) setFailCardStatus(v int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failCardStatus = v
}
func (f *fakeTrello) setFailCommentStatus(v int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failCommentStatus = v
}
func (f *fakeTrello) setOmitCommentID(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.omitCommentID = v
}

func (f *fakeTrello) resetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

func (f *fakeTrello) snapshotRequests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fakeTrello) countRequests(method, pathPrefix string) int {
	n := 0
	for _, r := range f.snapshotRequests() {
		if (method == "" || r.Method == method) && strings.HasPrefix(r.Path, pathPrefix) {
			n++
		}
	}
	return n
}

func (f *fakeTrello) totalRequests() int { return len(f.snapshotRequests()) }

func (f *fakeTrello) cardLocked(ref string) *fakeCard {
	for _, c := range f.cards {
		if c.ID == ref || c.ShortLink == ref {
			return c
		}
	}
	return nil
}

func (f *fakeTrello) memberByIDLocked(id string) *fakeMember {
	for i := range f.members {
		if f.members[i].ID == id {
			return &f.members[i]
		}
	}
	return nil
}

func pageWindow(query url.Values, ids []string, limitDefault int) (int, int) {
	limit := limitDefault
	if v := query.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	start := 0
	if before := query.Get("before"); before != "" {
		idx := slices.Index(ids, before)
		if idx < 0 {
			return len(ids), len(ids)
		}
		start = idx + 1
	}
	end := min(start+limit, len(ids))
	return start, end
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	body, _ := json.Marshal(v)
	_, _ = w.Write(body)
}

func queryValues(r *http.Request) url.Values { return r.URL.Query() }

func (f *fakeTrello) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, recordedRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
		Auth: r.Header.Get("Authorization"), Body: string(body),
	})
	f.mu.Unlock()

	expectedAuth := `OAuth oauth_consumer_key="testkey", oauth_token="testtoken"`
	if r.Header.Get("Authorization") != expectedAuth {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid token"))
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/1")
	segs := strings.Split(strings.Trim(path, "/"), "/")
	q := r.URL.Query()

	f.mu.Lock()
	defer f.mu.Unlock()

	fail := func(status int, payload string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}

	switch {
	case len(segs) == 2 && segs[0] == "boards":
		if segs[1] != testBoardID && segs[1] != "AbCd1234" {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		writeJSON(w, map[string]any{"id": testBoardID, "shortLink": "AbCd1234", "url": testBoardURL, "name": "Board"})
	case len(segs) == 3 && segs[0] == "boards" && segs[2] == "lists":
		if segs[1] != testBoardID && segs[1] != "AbCd1234" {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		out := []fakeList{}
		for _, l := range f.lists {
			if q.Get("filter") != "all" && l.Closed {
				continue
			}
			out = append(out, l)
		}
		writeJSON(w, out)
	case len(segs) == 3 && segs[0] == "boards" && segs[2] == "cards":
		if f.failCardsStatus != 0 {
			fail(f.failCardsStatus, `{"error":"API_TOKEN_LIMIT_EXCEEDED","message":"Rate limit exceeded"}`)
			return
		}
		var boardCards []*fakeCard
		for _, c := range f.cards {
			if c.IDBoard == testBoardID {
				boardCards = append(boardCards, c)
			}
		}
		if q.Get("sort") == "-id" {
			slices.SortFunc(boardCards, func(x, y *fakeCard) int { return strings.Compare(y.ID, x.ID) })
		}
		if before := q.Get("before"); before != "" {
			boardCards = slices.DeleteFunc(boardCards, func(c *fakeCard) bool { return c.ID >= before })
			q.Del("before")
		}
		ids := make([]string, len(boardCards))
		for i, c := range boardCards {
			ids[i] = c.ID
		}
		start, end := pageWindow(q, ids, 1000)
		out := []map[string]any{}
		for _, c := range boardCards[start:end] {
			out = append(out, cardPayload(c))
		}
		writeJSON(w, out)
	case len(segs) == 3 && segs[0] == "boards" && segs[2] == "labels" && r.Method == http.MethodGet:
		limit := 50
		if n, err := strconv.Atoi(q.Get("limit")); err == nil {
			limit = n
		}
		writeJSON(w, slices.Clone(f.labels[:min(limit, len(f.labels))]))
	case len(segs) == 3 && segs[0] == "boards" && segs[2] == "members":
		writeJSON(w, slices.Clone(f.members))
	case len(segs) == 2 && segs[0] == "members" && segs[1] == "me":
		if f.failMe {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("invalid token"))
			return
		}
		m := f.memberByIDLocked(f.meID)
		writeJSON(w, *m)
	case len(segs) == 2 && segs[0] == "members":
		m := f.memberByIDLocked(segs[1])
		if m == nil {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		writeJSON(w, *m)
	case len(segs) == 2 && segs[0] == "lists":
		for _, l := range f.lists {
			if l.ID == segs[1] {
				writeJSON(w, l)
				return
			}
		}
		fail(http.StatusNotFound, `{"error":"not found"}`)
	case len(segs) == 2 && segs[0] == "cards" && r.Method == http.MethodGet:
		if f.failCardStatus != 0 {
			if f.failCardStatus == http.StatusTooManyRequests {
				fail(http.StatusTooManyRequests, `{"error":"API_TOKEN_LIMIT_EXCEEDED","message":"Rate limit exceeded"}`)
				return
			}
			fail(f.failCardStatus, `{"error":"boom","message":"server exploded"}`)
			return
		}
		c := f.cardLocked(segs[1])
		if c == nil {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		writeJSON(w, cardPayload(c))
	case len(segs) == 3 && segs[0] == "cards" && segs[2] == "actions" && r.Method == http.MethodGet:
		c := f.cardLocked(segs[1])
		if c == nil {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		_ = q.Get("filter") // comments are filtered server-side by type below
		acts := f.actions[c.ID]
		ids := make([]string, len(acts))
		for i, a := range acts {
			ids[i] = a.ID
		}
		start, end := pageWindow(q, ids, 1000)
		out := acts[start:end]
		if out == nil {
			out = []fakeAction{}
		}
		writeJSON(w, out)
	case len(segs) == 4 && segs[0] == "cards" && segs[2] == "actions" && segs[3] == "comments" && r.Method == http.MethodPost:
		if f.failCommentStatus != 0 {
			fail(f.failCommentStatus, `{"error":"boom"}`)
			return
		}
		c := f.cardLocked(segs[1])
		if c == nil {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		var payload struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(body, &payload)
		me := f.memberByIDLocked(f.meID)
		var a fakeAction
		if !f.omitCommentID {
			a.ID = hexID(f.nextActionID)
		}
		f.nextActionID++
		a.Type = "commentCard"
		a.Date = time.Date(2026, 1, 3, 10, 0, 0, 0, time.UTC).Add(time.Duration(f.nextActionID) * time.Minute).Format("2006-01-02T15:04:05.000Z")
		a.IDMemberCreator = me.ID
		a.Data.Text = payload.Text
		a.MemberCreator = *me
		f.actions[c.ID] = append([]fakeAction{a}, f.actions[c.ID]...)
		writeJSON(w, a)
	case len(segs) == 2 && segs[0] == "cards" && r.Method == http.MethodPut:
		c := f.cardLocked(segs[1])
		if c == nil {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		var payload struct {
			IDList string `json:"idList"`
		}
		_ = json.Unmarshal(body, &payload)
		if payload.IDList != "" {
			c.IDList = payload.IDList
		}
		writeJSON(w, cardPayload(c))
	case len(segs) == 3 && segs[0] == "cards" && segs[2] == "idLabels" && r.Method == http.MethodPost:
		c := f.cardLocked(segs[1])
		if c == nil {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(body, &payload)
		var lab *fakeLabel
		for i := range f.labels {
			if f.labels[i].ID == payload.Value {
				lab = &f.labels[i]
				break
			}
		}
		if lab == nil {
			fail(http.StatusBadRequest, `{"error":"bad label"}`)
			return
		}
		c.Labels = append(c.Labels, *lab)
		writeJSON(w, cardPayload(c))
	case len(segs) == 4 && segs[0] == "cards" && segs[2] == "idLabels" && r.Method == http.MethodDelete:
		c := f.cardLocked(segs[1])
		if c == nil {
			fail(http.StatusNotFound, `{"error":"not found"}`)
			return
		}
		kept := c.Labels[:0]
		for _, l := range c.Labels {
			if l.ID != segs[3] {
				kept = append(kept, l)
			}
		}
		c.Labels = kept
		writeJSON(w, map[string]any{})
	case len(segs) == 3 && segs[0] == "boards" && segs[2] == "labels" && r.Method == http.MethodPost:
		var payload struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		_ = json.Unmarshal(body, &payload)
		lab := fakeLabel{ID: hexID(f.nextLabelID), Name: payload.Name, Color: payload.Color, IDBoard: testBoardID}
		f.nextLabelID++
		f.labels = append(f.labels, lab)
		writeJSON(w, lab)
	default:
		fail(http.StatusNotFound, fmt.Sprintf(`{"error":"unhandled %s %s"}`, r.Method, r.URL.Path))
	}
}

func cardPayload(c *fakeCard) map[string]any {
	return map[string]any{
		"id": c.ID, "shortLink": c.ShortLink, "shortUrl": c.ShortURL, "url": c.URL,
		"name": c.Name, "desc": c.Desc, "closed": c.Closed,
		"idBoard": c.IDBoard, "idList": c.IDList, "idMembers": c.IDMembers,
		"idLabels": c.idLabels(), "labels": c.Labels,
		"dateLastActivity": c.DateLastActivity,
	}
}

func (f *fakeTrello) addList(name string, closed bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := hexID(f.nextListID)
	f.nextListID++
	f.lists = append(f.lists, fakeList{ID: id, Name: name, Closed: closed, IDBoard: testBoardID})
	return id
}

func (f *fakeTrello) addCatalogLabel(lab fakeLabel) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labels = append(f.labels, lab)
}

func (f *fakeTrello) catalogLabels() []fakeLabel {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.labels)
}

func (f *fakeTrello) cardListID(ref string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardLocked(ref)
	if c == nil {
		return ""
	}
	return c.IDList
}

func (f *fakeTrello) actionCount(cardRef string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cardLocked(cardRef)
	if c == nil {
		return -1
	}
	return len(f.actions[c.ID])
}

func assertNoCredentialInRequests(t *testing.T, f *fakeTrello) {
	t.Helper()
	for _, r := range f.snapshotRequests() {
		if strings.Contains(r.Path+"?"+r.Query, "testtoken") || strings.Contains(r.Path+"?"+r.Query, "testkey") {
			t.Errorf("credential in request URL %s?%s", r.Path, r.Query)
		}
		if strings.Contains(r.Body, "testtoken") {
			t.Errorf("token in request body for %s %s: %s", r.Method, r.Path, r.Body)
		}
		if r.Auth == "" {
			t.Errorf("request %s %s carried no Authorization header", r.Method, r.Path)
		}
	}
}

// ---- config tests ----

func TestRegistrationAndMeta(t *testing.T) {
	t.Parallel()
	ctor, err := registry.Trackers.Get("trello")
	if err != nil {
		t.Fatalf("registry.Trackers.Get(trello): %v", err)
	}
	if ctor == nil {
		t.Fatal("constructor is nil")
	}
	meta, ok := registry.Trackers.Meta("trello")
	if !ok {
		t.Fatal("no meta for trello")
	}
	if !meta.RequiresProject || !meta.RequiresAPIKey {
		t.Errorf("meta = %+v, want RequiresProject and RequiresAPIKey", meta)
	}
	if meta.BlockerSource != registry.BlockersUnsupported {
		t.Errorf("BlockerSource = %q, want %q", meta.BlockerSource, registry.BlockersUnsupported)
	}
	if meta.ValidateTrackerConfig == nil {
		t.Error("ValidateTrackerConfig is nil")
	}
}

func TestNewTrelloAdapter_Config(t *testing.T) {
	t.Parallel()

	t.Run("valid uses given endpoint trimmed", func(t *testing.T) {
		t.Parallel()
		cfg := validTrelloConfig("https://api.trello.com/1/")
		a := mustTrelloAdapter(t, cfg)
		if a.endpoint != "https://api.trello.com/1" {
			t.Errorf("endpoint = %q, want %q", a.endpoint, "https://api.trello.com/1")
		}
	})

	t.Run("default endpoint", func(t *testing.T) {
		t.Parallel()
		cfg := validTrelloConfig("")
		delete(cfg, "endpoint")
		a := mustTrelloAdapter(t, cfg)
		if a.endpoint != "https://api.trello.com/1" {
			t.Errorf("endpoint = %q, want default %q", a.endpoint, "https://api.trello.com/1")
		}
	})

	t.Run("project URL extracts short link", func(t *testing.T) {
		t.Parallel()
		cfg := validTrelloConfig("https://api.trello.com/1")
		cfg["project"] = "https://trello.com/b/AbCd1234/my-board"
		a := mustTrelloAdapter(t, cfg)
		if a.project != "AbCd1234" {
			t.Errorf("project = %q, want AbCd1234", a.project)
		}
	})

	cases := []struct {
		name     string
		mutate   func(map[string]any)
		wantKind domain.TrackerErrorKind
		secret   string
	}{
		{
			name:     "missing project",
			mutate:   func(c map[string]any) { delete(c, "project") },
			wantKind: domain.ErrMissingTrackerProject,
		},
		{
			name:     "missing api_key",
			mutate:   func(c map[string]any) { delete(c, "api_key") },
			wantKind: domain.ErrMissingTrackerAPIKey,
		},
		{
			name:     "api_key without colon",
			mutate:   func(c map[string]any) { c["api_key"] = secretToken },
			wantKind: domain.ErrTrackerPayload,
			secret:   secretToken,
		},
		{
			name:     "api_key colon only at start",
			mutate:   func(c map[string]any) { c["api_key"] = ":" + secretToken },
			wantKind: domain.ErrTrackerPayload,
			secret:   secretToken,
		},
		{
			name:     "api_key colon only at end",
			mutate:   func(c map[string]any) { c["api_key"] = secretToken + ":" },
			wantKind: domain.ErrTrackerPayload,
			secret:   secretToken,
		},
		{
			name:     "project with whitespace",
			mutate:   func(c map[string]any) { c["project"] = "Ab Cd1234" },
			wantKind: domain.ErrTrackerPayload,
		},
		{
			name:     "project with slash",
			mutate:   func(c map[string]any) { c["project"] = "AbCd1234/extra" },
			wantKind: domain.ErrTrackerPayload,
		},
		{
			name:     "endpoint not a URL",
			mutate:   func(c map[string]any) { c["endpoint"] = "not a url" },
			wantKind: domain.ErrTrackerPayload,
		},
		{
			name:     "endpoint with userinfo",
			mutate:   func(c map[string]any) { c["endpoint"] = "https://user:" + secretToken + "@api.trello.com/1" },
			wantKind: domain.ErrTrackerPayload,
			secret:   secretToken,
		},
		{
			name:     "endpoint with query carries a credential risk",
			mutate:   func(c map[string]any) { c["endpoint"] = "https://api.trello.com/1?token=" + secretToken },
			wantKind: domain.ErrTrackerPayload,
			secret:   secretToken,
		},
		{
			name:     "endpoint wrong type",
			mutate:   func(c map[string]any) { c["endpoint"] = 4242 },
			wantKind: domain.ErrTrackerPayload,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := validTrelloConfig("https://api.trello.com/1")
			tc.mutate(cfg)
			a, err := NewTrelloAdapter(cfg)
			assertKind(t, err, tc.wantKind)
			if a != nil {
				t.Error("adapter should be nil on error")
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Errorf("error leaks credential: %v", err)
			}
		})
	}
}

func TestParseQueryFilter(t *testing.T) {
	t.Parallel()

	okCases := []struct {
		raw      string
		assignee string
		labels   []string
	}{
		{raw: "", assignee: ""},
		{raw: "assignee=me", assignee: "me"},
		{raw: "assignee=someuser", assignee: "someuser"},
		{raw: "label=Bug", labels: []string{"Bug"}},
		{raw: "label=Bug&label=Urgent", labels: []string{"Bug", "Urgent"}},
		{raw: "?assignee=me&label=Bug", assignee: "me", labels: []string{"Bug"}},
	}
	for _, tc := range okCases {
		got, err := parseQueryFilter(tc.raw)
		if err != nil {
			t.Errorf("parseQueryFilter(%q): %v", tc.raw, err)
			continue
		}
		wantAssignee := tc.assignee
		if tc.assignee == "me" {
			wantAssignee = "me"
		}
		if got.assigneeValue != wantAssignee {
			t.Errorf("parseQueryFilter(%q).assignee() = %q, want %q", tc.raw, got.assigneeValue, wantAssignee)
		}
		if !slices.Equal(got.labels, tc.labels) && !(len(got.labels) == 0 && len(tc.labels) == 0) {
			t.Errorf("parseQueryFilter(%q).labels = %v, want %v", tc.raw, got.labels, tc.labels)
		}
	}

	badCases := []struct {
		raw      string
		contains string
	}{
		{raw: "foo=bar", contains: "foo"},
		{raw: "assignee=", contains: "assignee"},
		{raw: "label=", contains: "label"},
		{raw: "exclude_label=", contains: "exclude_label"},
		{raw: "assignee=a&assignee=b", contains: "assignee"},
		{raw: "Assignee=me", contains: "Assignee"},
		{raw: "%zz", contains: "query_filter"},
	}
	for _, tc := range badCases {
		_, err := parseQueryFilter(tc.raw)
		if err == nil {
			t.Errorf("parseQueryFilter(%q): expected error, got nil", tc.raw)
			continue
		}
		if !strings.Contains(err.Error(), tc.contains) {
			t.Errorf("parseQueryFilter(%q) error %q does not contain %q", tc.raw, err, tc.contains)
		}
	}

	_, err := parseQueryFilter("foo=" + secretToken)
	if err == nil || strings.Contains(err.Error(), secretToken) {
		t.Errorf("unknown key error must name the key only, got %v", err)
	}
}

func TestValidateConfig(t *testing.T) {
	t.Parallel()

	fields := registry.TrackerConfigFields{
		Kind: "trello", Project: testBoardID, Endpoint: "https://api.trello.com/1",
		APIKey: "badformat" + secretToken, QueryFilter: "bogus=x",
		ActiveStates: []string{"To Do"},
	}
	diags := validateConfig(fields)
	var hasFilterErr, hasKeyErr bool
	for _, d := range diags {
		if strings.Contains(d.Message, secretToken) {
			t.Errorf("diag leaks credential: %+v", d)
		}
		if d.Check == "tracker.query_filter.invalid" && d.Severity == string(registry.SeverityError) {
			hasFilterErr = true
		}
		if d.Check == "tracker.api_key.trello_format" && d.Severity == string(registry.SeverityError) {
			hasKeyErr = true
		}
	}
	if !hasFilterErr || !hasKeyErr {
		t.Errorf("diags = %+v, want query_filter and api_key errors", diags)
	}

	good := registry.TrackerConfigFields{
		Kind: "trello", Project: testBoardID, Endpoint: "",
		APIKey: testAPIKey, QueryFilter: "assignee=me&label=Bug",
		ActiveStates: []string{"To Do"}, TerminalStates: []string{"Done"},
	}
	for _, d := range validateConfig(good) {
		if d.Severity == string(registry.SeverityError) {
			t.Errorf("unexpected error diag for valid config: %+v", d)
		}
	}
}

// ---- candidate reads ----

func TestFetchCandidateIssues(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))

	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	want := map[string]bool{
		hexID(0x11): true, hexID(0x12): true, hexID(0x16): true, hexID(0x17): true, hexID(0x19): true,
	}
	if len(issues) != len(want) {
		t.Fatalf("len = %d (%v), want %d", len(issues), issueIDs(issues), len(want))
	}
	for _, iss := range issues {
		if !want[iss.ID] {
			t.Errorf("unexpected candidate %s", iss.ID)
		}
		adaptertest.AssertIssueNormalized(t, iss)
		adaptertest.AssertCandidateBlockerSource(t, registry.BlockersUnsupported, iss, 0)
		if iss.Comments != nil {
			t.Errorf("candidate %s Comments = %v, want nil", iss.ID, iss.Comments)
		}
		if iss.BlockedBy == nil {
			t.Errorf("candidate %s BlockedBy is nil, want empty non-nil", iss.ID)
		}
	}
	c1 := issueByID(t, issues, hexID(0x11))
	if c1.Identifier != "aaAA1111" || c1.State != "To Do" || c1.Title != "Fix login bug" {
		t.Errorf("c1 = %+v", c1)
	}
	if !slices.Equal(c1.Labels, []string{"bug"}) {
		t.Errorf("c1 labels = %v, want [bug]", c1.Labels)
	}
	c7 := issueByID(t, issues, hexID(0x17))
	if len(c7.Labels) != 0 {
		t.Errorf("color-only label card labels = %v, want empty", c7.Labels)
	}
	assertNoCredentialInRequests(t, f)
}

func TestFetchCandidateIssues_EmptyActiveNoRequest(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	cfg := validTrelloConfig(endpoint)
	delete(cfg, "active_states")
	a := mustTrelloAdapter(t, cfg)

	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	adaptertest.AssertEmptyNonNil(t, issues, "FetchCandidateIssues")
	adaptertest.AssertNoRequestOnEmptyInput(t, f.totalRequests(), "FetchCandidateIssues")
}

func TestFetchCandidateIssues_LiveStatesReload(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	a.SetTrackerStates(func() domain.TrackerStates {
		return domain.TrackerStates{Active: []string{"done"}}
	})
	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) != 1 || issues[0].ID != hexID(0x15) {
		t.Errorf("issues = %v, want only the Done card", issueIDs(issues))
	}
}

func TestCandidateFilterAssigneeMe(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	cfg := validTrelloConfig(endpoint)
	cfg["query_filter"] = "assignee=me"
	a := mustTrelloAdapter(t, cfg)

	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	ids := issueIDs(issues)
	if !slices.Contains(ids, hexID(0x11)) || !slices.Contains(ids, hexID(0x17)) || len(ids) != 2 {
		t.Errorf("assignee=me ids = %v, want c1 and c7 only", ids)
	}

	if _, err := a.FetchCandidateIssues(context.Background()); err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if got := f.countRequests(http.MethodGet, "/1/members/me"); got != 1 {
		t.Errorf("/members/me requested %d times, want exactly 1 (resolved once)", got)
	}
}

func TestCandidateFilterAssigneeMeUnresolvable(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	f.setFailMe(true)
	cfg := validTrelloConfig(endpoint)
	cfg["query_filter"] = "assignee=me"
	a := mustTrelloAdapter(t, cfg)

	issues, err := a.FetchCandidateIssues(context.Background())
	assertKind(t, err, domain.ErrTrackerAuth)
	if len(issues) != 0 {
		t.Errorf("issues = %v, want none when the account cannot be resolved", issueIDs(issues))
	}
}

func TestCandidateFilterAssigneeUsername(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	cfg := validTrelloConfig(endpoint)
	cfg["query_filter"] = "assignee=other"
	a := mustTrelloAdapter(t, cfg)

	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) != 4 {
		t.Errorf("assignee=other len = %d (%v), want 4 (c2, c6, c9 and c1 carry the other member)", len(issues), issueIDs(issues))
	}

	cfg["query_filter"] = "assignee=ghost"
	a2 := mustTrelloAdapter(t, cfg)
	issues, err = a2.FetchCandidateIssues(context.Background())
	assertKind(t, err, domain.ErrTrackerPayload)
	if len(issues) != 0 {
		t.Errorf("issues = %v, want none for unknown assignee", issueIDs(issues))
	}
}

func TestCandidateFilterLabels(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	cfg := validTrelloConfig(endpoint)
	cfg["query_filter"] = "label=Bug&label=URGENT"
	a := mustTrelloAdapter(t, cfg)

	issues, err := a.FetchCandidateIssues(context.Background())
	if err != nil {
		t.Fatalf("FetchCandidateIssues: %v", err)
	}
	if len(issues) != 1 || issues[0].ID != hexID(0x16) {
		t.Errorf("label filter ids = %v, want only both-labels card", issueIDs(issues))
	}

	cfg["query_filter"] = "label=Bug&exclude_label=URGENT"
	issues, err = mustTrelloAdapter(t, cfg).FetchCandidateIssues(context.Background())
	if err != nil || slices.ContainsFunc(issues, func(issue domain.Issue) bool { return slices.Contains(issue.Labels, "urgent") }) {
		t.Errorf("exclude filter ids = %v, %v, want no urgent card", issueIDs(issues), err)
	}
}

func TestFilterAppliesToCandidatesOnly(t *testing.T) {
	t.Parallel()
	_, endpoint := newFakeServer(t)
	cfg := validTrelloConfig(endpoint)
	cfg["query_filter"] = "label=Bug&label=Urgent"
	a := mustTrelloAdapter(t, cfg)

	byStates, err := a.FetchIssuesByStates(context.Background(), []string{"To Do"})
	if err != nil {
		t.Fatalf("FetchIssuesByStates: %v", err)
	}
	if len(byStates) != 3 {
		t.Errorf("FetchIssuesByStates len = %d (%v), want 3 unfiltered To Do cards", len(byStates), issueIDs(byStates))
	}
	// The state batch read is also outside the filter.
	states, err := a.FetchIssueStatesByIDs(context.Background(), []string{hexID(0x12)})
	if err != nil {
		t.Fatalf("FetchIssueStatesByIDs: %v", err)
	}
	if states[hexID(0x12)] != "In Progress" {
		t.Errorf("states = %v, want In Progress for c2", states)
	}
}

func TestFetchIssuesByStates_EmptyStatesNoRequest(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	issues, err := a.FetchIssuesByStates(context.Background(), nil)
	if err != nil {
		t.Fatalf("FetchIssuesByStates: %v", err)
	}
	adaptertest.AssertEmptyNonNil(t, issues, "FetchIssuesByStates")
	adaptertest.AssertNoRequestOnEmptyInput(t, f.totalRequests(), "FetchIssuesByStates")
}

func TestStateReads(t *testing.T) {
	t.Parallel()
	f, endpoint := newFakeServer(t)
	a := mustTrelloAdapter(t, validTrelloConfig(endpoint))
	ctx := context.Background()

	states, err := a.FetchIssueStatesByIDs(ctx, []string{hexID(0x11), hexID(0x15), hexID(0xee)})
	if err != nil {
		t.Fatalf("FetchIssueStatesByIDs: %v", err)
	}
	adaptertest.AssertStateMapOmitsMissing(t, []string{hexID(0x11), hexID(0x15), hexID(0xee)}, states)
	if states[hexID(0x11)] != "To Do" || states[hexID(0x15)] != "Done" {
		t.Errorf("states = %v", states)
	}
	if _, ok := states[hexID(0xee)]; ok {
		t.Errorf("unknown id present in states %v", states)
	}

	byIdent, err := a.FetchIssueStatesByIdentifiers(ctx, []string{"bbBB2222", "zzZZ9999"})
	if err != nil {
		t.Fatalf("FetchIssueStatesByIdentifiers: %v", err)
	}
	if byIdent["bbBB2222"] != "In Progress" {
		t.Errorf("byIdent = %v, want bbBB2222 -> In Progress", byIdent)
	}
	if _, ok := byIdent["zzZZ9999"]; ok {
		t.Errorf("unknown identifier present %v", byIdent)
	}

	reads, err := a.FetchIssueStatesAndLabelsByIDs(ctx, []string{hexID(0x16), hexID(0xee)})
	if err != nil {
		t.Fatalf("FetchIssueStatesAndLabelsByIDs: %v", err)
	}
	if len(reads) != 1 {
		t.Fatalf("reads = %v, want 1 entry", reads)
	}
	got := reads[hexID(0x16)]
	if got.State != "To Do" || !slices.Equal(got.Labels, []string{"bug", "urgent"}) {
		t.Errorf("c6 read = %+v, want To Do [bug urgent]", got)
	}

	f.resetRequests()
	for name, call := range map[string]func() error{
		"states": func() error { _, e := a.FetchIssueStatesByIDs(ctx, nil); return e },
		"statesAndLabels": func() error {
			_, e := a.FetchIssueStatesAndLabelsByIDs(ctx, nil)
			return e
		},
		"identifiers": func() error { _, e := a.FetchIssueStatesByIdentifiers(ctx, nil); return e },
	} {
		if err := call(); err != nil {
			t.Errorf("%s empty input: %v", name, err)
		}
	}
	adaptertest.AssertNoRequestOnEmptyInput(t, f.totalRequests(), "state reads")
}

func (f *fakeTrello) addCard(c *fakeCard) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cards = append(f.cards, c)
}
