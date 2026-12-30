package setup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/project"
	"github.com/sortie-ai/sortie/internal/service"
)

type fakeLive struct {
	questions []Question
	state     State
	err       error
	resolved  []string
}

func (f *fakeLive) Questions(context.Context, int) ([]Question, error) { return f.questions, f.err }

func (f *fakeLive) State(context.Context, int) (State, error) { return f.state, f.err }

func (f *fakeLive) Resolve(_ context.Context, port int, q Question, action, text string) error {
	if f.err != nil {
		return f.err
	}
	f.resolved = append(f.resolved, strings.Join([]string{strconv.Itoa(port), q.Issue, action, text}, "|"))
	f.questions = slices.DeleteFunc(slices.Clone(f.questions), func(other Question) bool { return other.Issue == q.Issue })
	return nil
}

func question(issue, waitsFor, text string) Question {
	return Question{Issue: issue, Title: "Title of " + issue, WaitsFor: waitsFor, Text: text, AskedAt: time.Now().Add(-3 * time.Hour)}
}

// opened shows a saved project that is running, with live behind it.
func opened(t *testing.T, live *fakeLive, change func(*project.Settings)) *driver {
	t.Helper()
	repo := savedProject(t)
	if change != nil {
		s, err := project.Load(repo)
		if err != nil {
			t.Fatal(err)
		}
		change(&s)
		if err := project.Save(repo, s, nil); err != nil {
			t.Fatal(err)
		}
	}
	opts := testOptions(t, repo, &fakeServices{status: service.Status{On: true, Running: true}})
	opts.Live = live
	return start(t, opts)
}

// choose goes to a line of the summary and opens it.
func (d *driver) choose(at int) {
	d.t.Helper()
	for d.m.(model).at != at {
		d.press(tea.KeyDown)
	}
	d.press(tea.KeyEnter)
}

func TestQuestionsAreApprovedAnsweredAndRejected(t *testing.T) {
	live := &fakeLive{questions: []Question{
		question("KAN-7", waitsForExpert, "Which prices?"),
		question("KAN-5", waitsForOwner, "Which index?"),
		question("KAN-4", waitsForApproval, "Do prices include VAT?"),
		question("KAN-6", waitsForApproval, "Who can cancel?"),
		question("KAN-8", waitsForApproval, "Is it sold?"),
	}}
	d := opened(t, live, func(s *project.Settings) { s.QuestionMode, s.Expert = config.QuestionsReview, "Willian Cueva" })

	// The counter is in sight from the start.
	d.shows("Questions: 4 for you, 1 waiting for the expert")
	d.choose(atQuestions)
	d.shows("PENDING APPROVAL (3)", "FOR YOU (1)", "WAITING FOR THE EXPERT (1)", "Do prices include VAT?", "asked 3 h ago")

	d.press(tea.KeyEnter)
	d.shows("Approve", "Edit", "Answer myself", "Reject")
	d.press(tea.KeyEnter) // no button is chosen yet
	if len(live.resolved) != 0 {
		t.Fatalf("resolved %q before a choice", live.resolved)
	}
	d.press(tea.KeyRight, tea.KeyEnter)
	d.shows("KAN-4: approved", "PENDING APPROVAL (2)")

	d.press(tea.KeyEnter, tea.KeyRight, tea.KeyRight, tea.KeyEnter)
	d.shows("Edit the question", "Who can cancel?")
	d.enter(" Any customer?")
	d.press(tea.KeyTab, tea.KeyEnter)

	d.press(tea.KeyEnter, tea.KeyLeft, tea.KeyLeft, tea.KeyEnter)
	d.shows("Guidance for the agent")
	d.press(tea.KeyTab, tea.KeyEnter)
	d.shows("Write a text first.")
	d.enter("Look in the README")
	d.press(tea.KeyTab, tea.KeyEnter)
	d.shows("KAN-8: rejected")

	d.press(tea.KeyEnter)
	d.shows("Only you see this question")
	d.hides("Approve", "Reject")
	d.press(tea.KeyRight, tea.KeyEnter)
	d.shows("Your answer", "Which index?")
	d.key("q")
	d.press(tea.KeyEnter)
	d.key("?")
	d.press(tea.KeyTab, tea.KeyEnter)

	want := []string{"7700|KAN-4|approve|", "7700|KAN-6|approve|Who can cancel? Any customer?", "7700|KAN-8|reject|Look in the README", "7700|KAN-5|answer|q\n?"}
	if !slices.Equal(live.resolved, want) {
		t.Errorf("resolved %q, want %q", live.resolved, want)
	}
	d.shows("WAITING FOR THE EXPERT (1)")
	d.hides("for you")
	d.press(tea.KeyEsc)
	d.shows("Summary", "1 waiting for the expert")
}

func TestAnAnswerThatFailsKeepsItsText(t *testing.T) {
	live := &fakeLive{questions: []Question{question("KAN-5", waitsForOwner, "Which index?")}}
	d := opened(t, live, nil)
	d.choose(atQuestions)
	d.press(tea.KeyEnter, tea.KeyRight, tea.KeyEnter)
	d.enter("The first")
	live.err = errors.New("it does not answer")
	d.press(tea.KeyTab, tea.KeyEnter)
	d.shows("it does not answer", "The first")
}

func TestTheOwnerAnswersEverything(t *testing.T) {
	live := &fakeLive{questions: []Question{question("KAN-7", waitsForExpert, "Which prices?")}}
	d := opened(t, live, func(s *project.Settings) { s.QuestionMode = config.QuestionsOwner })
	d.shows("Questions: 1 for you")
	d.choose(atQuestions)
	d.shows("FOR YOU (1)")
}

func TestQuestionsOfAProjectThatCannotBeAsked(t *testing.T) {
	d := opened(t, &fakeLive{err: errors.New("an earlier version")}, nil)
	d.choose(atQuestions)
	d.shows("an earlier version")

	d = start(t, testOptions(t, savedProject(t), &fakeServices{}))
	d.choose(atQuestions)
	d.shows("The project is off")
}

func TestIssuesByWhatHappensToThem(t *testing.T) {
	live := &fakeLive{
		questions: []Question{question("KAN-4", waitsForApproval, "Do prices include VAT?")},
		state: State{
			Running: []Work{{Issue: "KAN-1", Title: "One", Status: "Running"}},
			Parked: []Work{
				{Issue: "KAN-2", Title: "Two", Status: "Publishing", Reason: "publishing"},
				{Issue: "KAN-3", Title: "Three", Status: "Parked: not published", Reason: "publish_failed"},
				{Issue: "KAN-6", Title: "Six", Status: "Parked: the workspace needs a person", Reason: "setup_blocked", Label: "needs-human", Setup: "the branch is taken"},
				{Issue: "KAN-7", Title: "Seven", Status: "Parked: the work is incomplete", Reason: "agent_incomplete", Label: "needs-human", Missing: "the export is missing"},
				{Issue: "KAN-4", Title: "Four", Status: "Parked: the agent needs a person", Reason: "agent_blocked"},
			},
			Held: []Work{{Issue: "KAN-5", Title: "Five", Status: "Waits for KAN-1"}},
		},
	}
	d := opened(t, live, nil)
	d.choose(atIssues)
	d.shows("WORKING (1)", "WAITING FOR AN ANSWER (1)", "waits for your approval", "PUBLISHING (1)", "STOPPED (3)", "the export is missing", "Parked: not published", "the branch is taken", "Then remove the label needs-human", "NOT STARTED YET (1)", "Waits for KAN-1", "KAN-9", "In En revisión")
	d.hides("the agent needs a person")

	// It follows what happens.
	live.state.Running[0].Status = "Reviewing"
	d.send(tickMsg{})
	d.shows("Reviewing")
	d.press(tea.KeyEsc)
	d.shows("Summary")

	d = start(t, testOptions(t, savedProject(t), &fakeServices{}))
	d.choose(atIssues)
	d.shows("The project is off", "KAN-9")
}

func TestLocalAPI(t *testing.T) {
	t.Parallel()

	var got map[string]any
	var path string
	missing := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.EscapedPath()
		switch {
		case missing:
			http.NotFound(w, r)
		case r.Method == http.MethodPost:
			got = nil
			_ = json.NewDecoder(r.Body).Decode(&got)
			if got["action"] == "reject" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"question_not_waiting","message":"nothing changed"}}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/state"):
			_, _ = w.Write([]byte(`{"parked":[{"issue_identifier":"o/r#1","issue_title":"T","status_text":"Publishing","reason":"publishing"}]}`))
		default:
			_, _ = w.Write([]byte(`{"questions":[{"issue_identifier":"o/r#1","display_identifier":"#1","title":"T","url":"u","waits_for":"owner","text":"Q","asked_at":"2026-02-24T20:00:00Z"}]}`))
		}
	}))
	defer server.Close()
	address, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(address.Port())

	want := Question{Issue: "o/r#1", Display: "#1", Title: "T", URL: "u", WaitsFor: waitsForOwner, Text: "Q", AskedAt: time.Date(2026, 2, 24, 20, 0, 0, 0, time.UTC)}
	questions, err := LocalAPI{}.Questions(t.Context(), port)
	if err != nil || !reflect.DeepEqual(questions, []Question{want}) {
		t.Fatalf("Questions() = %+v, %v", questions, err)
	}
	if state, err := (LocalAPI{}).State(t.Context(), port); err != nil || !reflect.DeepEqual(state.Parked, []Work{{Issue: "o/r#1", Title: "T", Status: "Publishing", Reason: "publishing"}}) {
		t.Errorf("State() = %+v, %v", state, err)
	}
	if err := (LocalAPI{}).Resolve(t.Context(), port, want, actionAnswer, "A"); err != nil {
		t.Errorf("Resolve() = %v", err)
	}
	if path != "POST /api/v1/questions/o%2Fr%231" || !reflect.DeepEqual(got, map[string]any{"asked_at": "2026-02-24T20:00:00Z", "action": "answer", "text": "A"}) {
		t.Errorf("request %s %v", path, got)
	}
	if err := (LocalAPI{}).Resolve(t.Context(), port, want, actionReject, "A"); err == nil || err.Error() != "nothing changed" {
		t.Errorf("refused Resolve() = %v", err)
	}
	missing = true
	if _, err := (LocalAPI{}).Questions(t.Context(), port); err == nil || !strings.Contains(err.Error(), "earlier version") {
		t.Errorf("Questions() of an earlier version = %v", err)
	}
	server.Close()
	if _, err := (LocalAPI{}).Questions(t.Context(), port); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("Questions() of nobody = %v", err)
	}
}

func TestEditor(t *testing.T) {
	t.Parallel()

	press := func(e *editor, codes ...rune) {
		for _, code := range codes {
			e.key(tea.KeyPressMsg{Code: code})
		}
	}
	e := newEditor("one two three")
	e.width = 8
	if lines, at := e.view(); len(lines) != 2 || at != 1 || lines[0] != "one two " {
		t.Errorf("view() = %q, %d", lines, at)
	}
	press(&e, tea.KeyUp, tea.KeyHome)
	e.insert("A\x1b\r\n")
	press(&e, tea.KeyDown, tea.KeyEnd, tea.KeyBackspace, tea.KeyLeft, tea.KeyDelete)
	if got := e.value(); got != "A\none two thr" && got != "A\none two" {
		t.Errorf("value() = %q", got)
	}
	e.key(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	press(&e, tea.KeyBackspace, tea.KeyDelete, tea.KeyLeft, tea.KeyRight, tea.KeyUp, tea.KeyDown)
	if lines, at := e.view(); len(lines) != 1 || at != 0 || e.value() != "" {
		t.Errorf("empty view() = %q, %d", lines, at)
	}
}

// A project from before there was a choice keeps asking the expert everything
// until a person chooses.
func TestAProjectChoosesWhoAnswers(t *testing.T) {
	d := opened(t, &fakeLive{}, func(s *project.Settings) { s.QuestionMode, s.Expert = "", "Willian Cueva" })
	work := int(screenWork - screenBoard)
	d.choose(work)
	d.shows("not chosen", "Willian Cueva")
	if s := d.saved(); s.QuestionMode != "" || s.Expert != "Willian Cueva" || s.MinorDoubts || s.AskOnlyStuck {
		t.Errorf("saved without a choice: %+v", s)
	}

	d.choose(work)
	d.pick(keyQuestions, "Send directly")
	d.shows("When to ask", askMatters)
	d.pick(keyWhenToAsk, askStuck)
	d.pick(keyMinor, minorSettle)
	if s := d.saved(); s.QuestionMode != config.QuestionsDirect || s.Expert != "Willian Cueva" || !s.MinorDoubts || !s.AskOnlyStuck {
		t.Errorf("saved %+v", s)
	}
	d.shows("business questions to Willian Cueva, directly")

	d.choose(work)
	d.pick(keyQuestions, "I answer everything")
	if s := d.saved(); s.QuestionMode != config.QuestionsOwner || s.Expert != "" {
		t.Errorf("saved %+v", s)
	}
	d.shows("you answer every question")
}

// saved saves the open section and returns what the file then has.
func (d *driver) saved() project.Settings {
	d.t.Helper()
	d.button("Save")
	d.shows("Saved")
	s, err := project.Load(d.m.(model).repo)
	if err != nil {
		d.t.Fatal(err)
	}
	return s
}

func TestSuggestTheQuestionGuide(t *testing.T) {
	d := opened(t, &fakeLive{}, func(s *project.Settings) {
		s.QuestionMode, s.Expert, s.Checks = config.QuestionsReview, "Willian Cueva", "make test"
	})
	repo := d.m.(model).repo
	commitFiles(t, repo, map[string]string{"commands/ask.md": "One message, with usted."})
	seen := filepath.Join(t.TempDir(), "seen")
	t.Setenv("SEEN", seen)
	fakeOpenCode(t, `printf '%s\n' "$@" > "$SEEN"
printf '%s\n' '{"guide":"Un solo mensaje,\ncon usted.","reason":"From commands/ask.md."}'`)

	d.choose(int(screenWork - screenBoard))
	d.fill(keyQuestionGuide, "Be brief")
	d.button("Suggest a question guide with AI")
	d.shows("From commands/ask.md.", "QUESTION GUIDE", "Be brief", "Un solo mensaje, con usted.")
	d.hides("DELIVERY GUIDE", "SHARED BRANCH", "CHECKS")
	d.press(tea.KeyEscape)
	if got := d.m.(model).form.value(keyQuestionGuide); got != "Be brief" {
		t.Errorf("guide after keeping it = %q", got)
	}
	d.button("Suggest a question guide with AI")
	d.press(tea.KeyEnter)
	if stored, _ := project.Load(repo); stored.QuestionGuide != "" {
		t.Error("accepting the suggestion saved it")
	}
	if s := d.saved(); s.QuestionGuide != "Un solo mensaje, con usted." || s.DeliveryGuide != "" || s.Checks != "make test" {
		t.Errorf("saved %+v", s)
	}
	text, _ := os.ReadFile(seen)
	for _, want := range []string{"One message, with usted.", "Be brief", "leaves a question"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the agent did not get %q", want)
		}
	}
	if strings.Contains(string(text), "When an issue is done") {
		t.Error("the agent was asked for a delivery guide")
	}
}
