package ui

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/agenttest"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/flow/extension"
	"github.com/unaquatic/flow/extension/tools"
)

// questionInput asks two questions: which database, of two, and which
// checks, of two, which takes several.
const questionInput = `{"questions":[` +
	`{"question":"Which database should the cache use?","header":"Cache DB","options":[{"label":"SQLite","description":"Reuse the app database"},{"label":"In memory"}]},` +
	`{"question":"Which checks should run?","header":"Checks","options":[{"label":"vet"},{"label":"test"}],"multiple":true}]}`

// newQuestionTest returns a queueTest whose model calls the question tool
// with input, and then replies "done", on a new session of mock/test-model.
func newQuestionTest(t *testing.T, input string) *queueTest {
	t.Helper()
	calls := 0
	gw := &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		calls++
		if calls == 1 {
			return agenttest.ToolCallResponse("call_q", "question", input), nil
		}
		return agenttest.TextResponse("done"), nil
	}}
	s, a := newTestServiceWith(t, app.Options{
		Providers:  agenttest.NewProviders(t, gw),
		Extensions: []extension.Load{tools.Selection{Only: []string{"question"}}.Load},
	})
	s.state.Model = "mock/test-model"
	events := a.Subscribe(t.Context())
	s.NewSession()
	return &queueTest{t: t, s: s, a: a, events: events}
}

// ask sends a prompt and applies the run's events until its question
// opens, and returns the events that opened it.
func (q *queueTest) ask() []UIEvent {
	q.t.Helper()
	if err := q.s.SendPrompt("add a cache"); err != nil {
		q.t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-q.events:
			out := q.s.ApplyAgentEvent(ev)
			if ev.EventType() == app.TypeQuestionStarted {
				return out
			}
		case <-deadline:
			q.t.Fatal("timed out waiting for the run to ask")
		}
	}
}

// bannerOf returns the last banner that events show, and fails the test when
// they show none.
func bannerOf(t *testing.T, events []UIEvent) EventBannerShow {
	t.Helper()
	for _, ev := range slices.Backward(events) {
		if show, ok := ev.(EventBannerShow); ok {
			return show
		}
	}
	t.Fatalf("events %v show no banner", events)
	return EventBannerShow{}
}

// TestQuestion_AnsweredInTheBanner checks that a question the model asks
// opens in the banner, the input's draft set aside, one question at a time,
// with its options, and the options of one that takes several checked as
// space checks them, and that the answers go to the run once each question
// has one, which takes the banner down and puts the draft back.
func TestQuestion_AnsweredInTheBanner(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	opened := q.ask()
	if q.s.state.Banner != QuestionBanner || !slices.ContainsFunc(opened, func(ev UIEvent) bool { _, ok := ev.(EventInputStash); return ok }) {
		t.Fatalf("banner %v, events %v; want the question open and the draft set aside", q.s.state.Banner, opened)
	}
	first := bannerOf(t, opened)
	if first.Title != "Cache DB [1/2]" || first.Text != "Which database should the cache use?" ||
		!slices.Equal(bannerNames(first), []string{"SQLite", "In memory", CustomAnswerLabel}) || first.Input {
		t.Fatalf("first banner = %+v, want the first question and its options", first)
	}
	if !slices.Contains(first.Hints(), HintChoose) || !slices.Contains(first.Hints(), HintQuestion) || !slices.Contains(first.Hints(), HintDismiss) {
		t.Errorf("first banner keys = %v, want choose, question and dismiss", first.Hints())
	}

	second := bannerOf(t, q.s.HandleBannerSelect(QuestionRow(0)))
	if second.Title != "Checks [2/2]" || !slices.Equal(bannerNames(second), []string{"[ ] vet", "[ ] test", "[ ] " + CustomAnswerLabel}) {
		t.Fatalf("second banner = %+v, want the second question, unchecked", second)
	}
	toggled := bannerOf(t, q.s.ToggleQuestionRow(QuestionRow(1)))
	if !slices.Equal(bannerNames(toggled), []string{"[ ] vet", "[✓] test", "[ ] " + CustomAnswerLabel}) || toggled.SelectedIdx != 1 {
		t.Errorf("after space on test: %v, selected %d; want test checked and selected", bannerNames(toggled), toggled.SelectedIdx)
	}
	typing := bannerOf(t, q.s.ChooseQuestionRow(CustomRow))
	if !typing.Input || len(typing.Items) != 0 || !q.s.QuestionTyping() {
		t.Fatalf("custom row: %+v, want the input to take a typed answer", typing)
	}
	if got := q.s.InputHint(time.Now()); got != QuestionPlaceholder {
		t.Errorf("input hint = %q, want %q", got, QuestionPlaceholder)
	}
	closed := q.s.SubmitQuestionText("  and lint ")
	if q.s.state.Question != nil || q.s.state.Banner != NoBanner {
		t.Fatalf("after the last answer: question %+v, banner %v; want it closed", q.s.state.Question, q.s.state.Banner)
	}
	if !slices.ContainsFunc(closed, func(ev UIEvent) bool { _, ok := ev.(EventInputRestore); return ok }) {
		t.Errorf("closing events %v, want the draft put back", closed)
	}

	ended := q.until(app.TypeQuestionEnded).(app.EventQuestionEnded)
	want := []agent.Answer{{Options: []string{"SQLite"}}, {Options: []string{"test"}, Text: "and lint"}}
	if ended.Outcome != app.QuestionAnswered || !reflect.DeepEqual(ended.Answers, want) {
		t.Errorf("ended = %+v, want answered with %+v", ended, want)
	}
	q.until(app.TypeAgentEnded)
}

// TestQuestion_Dismissed checks that dismissing the question tells the run,
// and takes the banner down.
func TestQuestion_Dismissed(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	q.ask()
	q.s.DismissQuestion()
	if q.s.state.Question != nil || q.s.state.Banner != NoBanner {
		t.Fatalf("after esc: question %+v, banner %v; want it closed", q.s.state.Question, q.s.state.Banner)
	}
	if ended := q.until(app.TypeQuestionEnded).(app.EventQuestionEnded); ended.Outcome != app.QuestionDismissed {
		t.Errorf("ended = %+v, want dismissed", ended)
	}
	q.until(app.TypeAgentEnded)
}

// TestQuestion_CtrlC checks that Ctrl+C clears a typed answer first, and
// then dismisses the question.
func TestQuestion_CtrlC(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	q.ask()
	q.s.ChooseQuestionRow(CustomRow)
	if _, out := q.s.HandleCtrlC(true); q.s.state.Question == nil || !slices.ContainsFunc(out, func(ev UIEvent) bool { _, ok := ev.(EventInputClear); return ok }) {
		t.Fatalf("Ctrl+C on a typed answer: %v; want the answer cleared and the question open", out)
	}
	q.s.HandleCtrlC(false)
	if q.s.state.Question != nil {
		t.Fatal("a second Ctrl+C left the question open")
	}
	if ended := q.until(app.TypeQuestionEnded).(app.EventQuestionEnded); ended.Outcome != app.QuestionDismissed {
		t.Errorf("ended = %+v, want dismissed", ended)
	}
}

// TestQuestion_WaitsForOpenBanner checks that a question that comes while
// a menu is open waits for it to close, and then shows.
func TestQuestion_WaitsForOpenBanner(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	q.s.ShowSettingsMenu()
	if out := q.ask(); slices.ContainsFunc(out, func(ev UIEvent) bool { _, ok := ev.(EventBannerShow); return ok }) {
		t.Fatalf("the question showed over the open menu: %v", out)
	}
	if q.s.state.Banner != MenuBanner || q.s.state.Question == nil {
		t.Fatalf("banner %v, question %v; want the menu open and the question waiting", q.s.state.Banner, q.s.state.Question)
	}
	if show := bannerOf(t, q.s.CancelBanner()); show.Title != "Cache DB [1/2]" || q.s.state.Banner != QuestionBanner {
		t.Errorf("closing the menu showed %+v; want the question", show)
	}
	q.s.DismissQuestion()
}

// TestQuestion_EndedElsewhere checks that a question another client answers
// or dismisses, or whose run stops, closes in the banner.
func TestQuestion_EndedElsewhere(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	q.ask()
	id := q.s.state.Question.Request.ID
	if err := q.a.Session(q.s.SessionID()).Dismiss(id); err != nil {
		t.Fatal(err)
	}
	q.until(app.TypeQuestionEnded)
	if q.s.state.Question != nil || q.s.state.Banner != NoBanner {
		t.Errorf("after another client dismissed it: question %+v, banner %v; want it closed", q.s.state.Question, q.s.state.Banner)
	}
}

// TestQuestionForm_Moves checks that ←/→ move between questions and stop at
// either end, that a question with no options takes a typed answer at once,
// esc on which dismisses, and that answering moves on to the first question
// left with no answer.
func TestQuestionForm_Moves(t *testing.T) {
	s, _ := newTestService(t)
	s.NewSession()
	req := app.QuestionRequest{ID: "que_1", Questions: []agent.Question{
		{Question: "Which?", Header: "Which", Options: []agent.QuestionOption{{Label: "A"}, {Label: "B"}}},
		{Question: "Name?", Header: "Name"},
		{Question: "Where?", Header: "Where", Options: []agent.QuestionOption{{Label: "Here"}}},
	}}
	s.OpenQuestion(s.SessionID(), req)
	if out := s.MoveQuestion(-1, ""); out != nil {
		t.Errorf("← on the first question: %v, want nothing", out)
	}
	name := bannerOf(t, s.MoveQuestion(1, ""))
	if name.Title != "Name [2/3]" || !name.Input || !s.QuestionTyping() {
		t.Fatalf("second question: %+v, want it to take a typed answer", name)
	}
	if !slices.Contains(name.Hints(), HintNext) || !slices.Contains(name.Hints(), HintDismiss) {
		t.Errorf("free text keys = %v, want tab and dismiss", name.Hints())
	}
	if out := s.SubmitQuestionText(" "); out != nil || s.state.Question.Answers[1].Choices() != 0 {
		t.Errorf("a blank answer: %v, want nothing answered", out)
	}
	where := bannerOf(t, s.SubmitQuestionText("calc"))
	if where.Title != "Where [3/3]" {
		t.Fatalf("after the second answer: %+v, want the third question", where)
	}
	which := bannerOf(t, s.ChooseQuestionRow(QuestionRow(0)))
	if which.Title != "Which [1/3]" {
		t.Fatalf("after the third answer: %+v, want the first, left unanswered", which)
	}
	back := bannerOf(t, s.MoveQuestion(1, ""))
	if back.Query != "calc" {
		t.Errorf("back on the second question, the input holds %q, want its answer", back.Query)
	}
	// The input holds the answer the banner put back in it.
	if again := bannerOf(t, s.MoveQuestion(1, "calc")); again.Title != "Where [3/3]" || s.state.Question.Texts[1] != "calc" {
		t.Errorf("tab on the second question: %+v, typed %q; want the third, and the answer kept", again, s.state.Question.Texts[1])
	}
	s.MoveQuestion(-1, "")
	s.QuestionBack("")
	if s.state.Question != nil {
		t.Error("esc on a question with no options left the form open")
	}
}

// TestQuestion_OtherSession checks that a question of a session the UI does
// not show asks nothing, and that switching sessions drops one that waits.
func TestQuestion_OtherSession(t *testing.T) {
	s, _ := newTestService(t)
	s.NewSession()
	req := app.QuestionRequest{ID: "que_1", Questions: []agent.Question{{Question: "Name?"}}}
	if out := s.OpenQuestion("ses_other", req); out != nil || s.state.Question != nil {
		t.Errorf("a question of another session: %v, want nothing", out)
	}
	s.OpenBanner(MenuBanner)
	s.OpenQuestion(s.SessionID(), req)
	s.NewSession()
	if s.state.Question != nil {
		t.Error("switching sessions kept the question of the session left")
	}
}
