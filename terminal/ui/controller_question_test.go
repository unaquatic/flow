package ui

import (
	"reflect"
	"slices"
	"strings"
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

// descriptions returns what each row of show reads at its right.
func descriptions(show EventBannerShow) []string {
	var out []string
	for _, item := range show.Items {
		out = append(out, item.Description)
	}
	return out
}

// TestQuestion_AnsweredInTheBanner checks that a question the model asks
// opens in the banner, the input's draft set aside, a page a question: the
// options of one that takes one numbered, those of one that takes several
// checked as enter or space checks them, the typed answer one of them, at
// the right of the custom row, which is last, with no Next under it; that →
// on the last question shows the review page, which lists each question
// whole with its answer, with no text above them, and Submit last;
// and that Submit sends the answers to the run, which takes the banner down
// and puts the draft back.
func TestQuestion_AnsweredInTheBanner(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	opened := q.ask()
	if q.s.state.Banner != QuestionBanner || !slices.ContainsFunc(opened, func(ev UIEvent) bool { _, ok := ev.(EventInputStash); return ok }) {
		t.Fatalf("banner %v, events %v; want the question open and the draft set aside", q.s.state.Banner, opened)
	}
	first := bannerOf(t, opened)
	if first.Title != "Cache DB [1/2]" || first.Text != "Which database should the cache use?" || first.Input ||
		!slices.Equal(bannerNames(first), []string{"[1] SQLite", "[2] In memory", "[3] " + CustomAnswerLabel}) ||
		!slices.Equal(descriptions(first), []string{"Reuse the app database", "", ""}) {
		t.Fatalf("first banner = %v %v, want the first question and its options, numbered, each with what it means at its right, the custom row last", bannerNames(first), descriptions(first))
	}
	if !slices.Contains(first.Hints(), HintChoose) || !slices.Contains(first.Hints(), HintQuestion) || !slices.Contains(first.Hints(), HintDismiss) {
		t.Errorf("first banner keys = %v, want choose, page and dismiss", first.Hints())
	}

	second := bannerOf(t, q.s.HandleBannerSelect(QuestionRow(0)))
	if second.Title != "Checks [2/2]" || !slices.Equal(bannerNames(second), []string{"[ ] vet", "[ ] test", "[ ] " + CustomAnswerLabel}) {
		t.Fatalf("second banner = %+v, want the second question, unchecked, the custom row last", second)
	}
	toggled := bannerOf(t, q.s.ChooseQuestionRow(QuestionRow(1)))
	if !slices.Equal(bannerNames(toggled)[:2], []string{"[ ] vet", "[✓] test"}) || toggled.SelectedIdx != 1 {
		t.Errorf("after enter on test: %v, selected %d; want test checked and selected", bannerNames(toggled), toggled.SelectedIdx)
	}
	typing := bannerOf(t, q.s.ChooseQuestionRow(CustomRow))
	if !typing.Input || len(typing.Items) != 3 || typing.SelectedIdx != 2 || !q.s.QuestionTyping() {
		t.Fatalf("custom row: %+v, want the input focused under the rows, the custom row selected", typing)
	}
	if got := q.s.InputHint(time.Now()); got != QuestionPlaceholder {
		t.Errorf("input hint = %q, want %q", got, QuestionPlaceholder)
	}
	typed := bannerOf(t, q.s.SubmitQuestionText("  and lint "))
	if q.s.QuestionTyping() || bannerNames(typed)[2] != "[✓] "+CustomAnswerLabel || typed.Items[2].Description != "and lint" || typed.SelectedIdx != 2 {
		t.Fatalf("after the typed answer: %v %v, selected %d; want it checked among the options, the text at its right", bannerNames(typed), descriptions(typed), typed.SelectedIdx)
	}

	review := bannerOf(t, q.s.MoveQuestion(1))
	if review.Title != ReviewTitle || review.Text != "" || !slices.Equal(bannerNames(review), []string{"[1] Which database should the cache use?", "[2] Which checks should run?", "", ActionMark + " " + SubmitLabel}) ||
		!slices.Equal(descriptions(review), []string{"SQLite", "test, and lint", "", ""}) || review.SelectedIdx != 3 {
		t.Fatalf("review page = %+v, want each answer, then Submit selected", review)
	}
	// Submit alone takes the selection.
	if !review.Items[0].Disabled || !review.Items[1].Disabled || !review.Items[2].Disabled || review.Items[3].Disabled ||
		!slices.Equal(review.Hints(), []KeyHint{HintDismiss, HintSubmit, HintQuestion}) {
		t.Errorf("review rows %+v, keys %v; want the questions' rows and the gap disabled, Submit not, and no key to move", review.Items, review.Hints())
	}
	closed := q.s.HandleBannerSelect(SubmitRow)
	if q.s.state.Question != nil || q.s.state.Banner != NoBanner {
		t.Fatalf("after Submit: question %+v, banner %v; want it closed", q.s.state.Question, q.s.state.Banner)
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

// picks returns whether each row of show is picked, as CheckMark marks it,
// in its box or in place of its number.
func picks(show EventBannerShow) []bool {
	var out []bool
	for _, item := range show.Items {
		out = append(out, strings.Contains(item.Name, CheckMark(true)))
	}
	return out
}

// TestQuestion_TypedBesidePicked checks that on a question that takes one,
// a typed answer stays beside the option picked, both showing "[✓]" in place
// of their numbers, whose column of descriptions holds still as rows are
// picked;
// that a second option picked takes the first's place, and enter on the
// option picked unpicks it, leaving the text; and that the run gets both
// the option and the text.
func TestQuestion_TypedBesidePicked(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	first := bannerOf(t, q.ask())
	if !slices.Equal(picks(first), []bool{false, false, false}) || first.NameWidth == 0 {
		t.Fatalf("first page picks %v, name width %d; want none picked, and a column for the descriptions", picks(first), first.NameWidth)
	}
	q.s.ChooseQuestionRow(CustomRow)
	typed := bannerOf(t, q.s.SubmitQuestionText("Redis"))
	if !slices.Equal(picks(typed), []bool{false, false, true}) || typed.NameWidth != first.NameWidth {
		t.Errorf("after typing: picks %v, name width %d; want the custom row checked, the column where it was", picks(typed), typed.NameWidth)
	}
	if next := bannerOf(t, q.s.ChooseQuestionRow(QuestionRow(0))); next.Title != "Checks [2/2]" {
		t.Fatalf("picking SQLite: %+v, want the next question", next)
	}
	back := bannerOf(t, q.s.MoveQuestion(-1))
	if !slices.Equal(picks(back), []bool{true, false, true}) || back.SelectedIdx != 0 ||
		!reflect.DeepEqual(q.s.state.Question.Answers[0], agent.Answer{Options: []string{"SQLite"}, Text: "Redis"}) {
		t.Fatalf("back on the first question: picks %v, selected %d, answer %+v; want SQLite and the text both picked", picks(back), back.SelectedIdx, q.s.state.Question.Answers[0])
	}
	unpicked := bannerOf(t, q.s.ChooseQuestionRow(QuestionRow(0)))
	if unpicked.Title != "Cache DB [1/2]" || !slices.Equal(picks(unpicked), []bool{false, false, true}) ||
		!reflect.DeepEqual(q.s.state.Question.Answers[0], agent.Answer{Text: "Redis"}) {
		t.Fatalf("enter on SQLite, picked: %v, answer %+v; want it unpicked, the text left, and the page kept", picks(unpicked), q.s.state.Question.Answers[0])
	}
	q.s.ChooseQuestionRow(QuestionRow(1))
	if got := picks(bannerOf(t, q.s.MoveQuestion(-1))); !slices.Equal(got, []bool{false, true, true}) {
		t.Errorf("after picking In memory: picks %v, want it alone picked, beside the text", got)
	}
	q.s.MoveQuestion(1)
	q.s.ToggleQuestionRow(QuestionRow(0))
	if review := bannerOf(t, q.s.MoveQuestion(1)); descriptions(review)[0] != "In memory, Redis" {
		t.Errorf("review page answers %q, want the option and the text", descriptions(review))
	}
	q.s.HandleBannerSelect(SubmitRow)
	ended := q.until(app.TypeQuestionEnded).(app.EventQuestionEnded)
	want := []agent.Answer{{Options: []string{"In memory"}, Text: "Redis"}, {Options: []string{"vet"}}}
	if ended.Outcome != app.QuestionAnswered || !reflect.DeepEqual(ended.Answers, want) {
		t.Errorf("ended = %+v, want answered with %+v", ended, want)
	}
	q.until(app.TypeAgentEnded)
}

// TestQuestion_SubmitLeavesUnanswered checks that → on the last question
// shows the review page with Submit selected, though a question has no
// answer, and that Submit sends the answers as they stand, an empty one for
// the question left unanswered.
func TestQuestion_SubmitLeavesUnanswered(t *testing.T) {
	q := newQuestionTest(t, questionInput)
	q.ask()
	q.s.MoveQuestion(1)
	q.s.ToggleQuestionRow(QuestionRow(0))
	review := bannerOf(t, q.s.MoveQuestion(1))
	if review.Title != ReviewTitle || review.SelectedIdx != 3 || review.Items[0].Description != NotAnswered {
		t.Fatalf("→ on the last question: %v %v, selected %d; want the review page, Submit selected", bannerNames(review), descriptions(review), review.SelectedIdx)
	}
	q.s.HandleBannerSelect(SubmitRow)
	if q.s.state.Question != nil {
		t.Fatal("Submit with a question unanswered left the form open")
	}
	ended := q.until(app.TypeQuestionEnded).(app.EventQuestionEnded)
	want := []agent.Answer{{}, {Options: []string{"vet"}}}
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

// TestQuestionForm_Moves checks that ←/→ move between the pages and stop at
// the first question and at the review page; that a question with no
// options leaves the focus to its rows, so that the arrows work there too,
// until enter on its custom row gives it to the input; that enter in the
// input gives it back with the answer typed, and esc without the edit; that
// an option picked moves on to the next question with no answer, or to the
// review page, which opens with Submit selected, its questions numbered.
func TestQuestionForm_Moves(t *testing.T) {
	s, _ := newTestService(t)
	s.NewSession()
	req := app.QuestionRequest{ID: "que_1", Questions: []agent.Question{
		{Question: "Which?", Header: "Which", Options: []agent.QuestionOption{{Label: "A"}, {Label: "B"}}},
		{Question: "Name?", Header: "Name"},
		{Question: "Where?", Header: "Where", Options: []agent.QuestionOption{{Label: "Here"}}},
	}}
	s.OpenQuestion(s.SessionID(), req)
	if out := s.MoveQuestion(-1); out != nil {
		t.Errorf("← on the first question: %v, want nothing", out)
	}
	name := bannerOf(t, s.MoveQuestion(1))
	if name.Title != "Name [2/3]" || name.Input || s.QuestionTyping() ||
		!slices.Equal(bannerNames(name), []string{"[1] " + CustomAnswerLabel}) {
		t.Fatalf("question with no options: %+v, want its rows holding the focus", name)
	}
	focused := bannerOf(t, s.ChooseQuestionRow(CustomRow))
	if !focused.Input || !s.QuestionTyping() || len(focused.Items) != 1 ||
		!slices.Equal(focused.Hints(), []KeyHint{HintCancel, HintDone}) {
		t.Fatalf("enter on the custom row: %+v, want the input focused under the rows, with its keys", focused)
	}
	if blank := bannerOf(t, s.SubmitQuestionText(" ")); blank.Input || s.state.Question.Answers[1].Choices() != 0 {
		t.Errorf("enter on a blank answer: %+v, want the focus back and nothing answered", blank)
	}
	s.ChooseQuestionRow(CustomRow)
	typed := bannerOf(t, s.SubmitQuestionText("calc"))
	if typed.Input || typed.Title != "Name [2/3]" || typed.SelectedIdx != 0 || typed.Items[0].Description != "calc" ||
		s.state.Question.Answers[1].Text != "calc" {
		t.Fatalf("enter on calc: %+v, want the focus back on the custom row, calc its answer", typed)
	}
	s.ChooseQuestionRow(CustomRow)
	s.QuestionBack()
	if f := s.state.Question; f.Typing || f.Texts[1] != "calc" || f.Answers[1].Text != "calc" {
		t.Errorf("esc in the input: typing %v, text %q, answer %+v; want the focus back and calc kept", f.Typing, f.Texts[1], f.Answers[1])
	}
	if where := bannerOf(t, s.MoveQuestion(1)); where.Title != "Where [3/3]" {
		t.Fatalf("→ on the second question: %+v, want the third", where)
	}
	if which := bannerOf(t, s.ChooseQuestionRow(QuestionRow(0))); which.Title != "Which [1/3]" {
		t.Fatalf("after the third answer: %+v, want the first, left unanswered", which)
	}
	s.MoveQuestion(1)
	s.MoveQuestion(1)
	review := bannerOf(t, s.MoveQuestion(1))
	if review.Title != ReviewTitle || !slices.Equal(descriptions(review), []string{NotAnswered, "calc", "Here", "", ""}) || review.SelectedIdx != 4 {
		t.Fatalf("review page = %v %v, selected %d; want the first question unanswered, and Submit selected", bannerNames(review), descriptions(review), review.SelectedIdx)
	}
	if out := s.MoveQuestion(1); out != nil {
		t.Errorf("→ on the review page: %v, want nothing", out)
	}
	if which := bannerOf(t, s.PickQuestionNumber(1)); which.Title != "Which [1/3]" {
		t.Fatalf("1 on the review page: %+v, want the first question", which)
	}
	if done := bannerOf(t, s.PickQuestionNumber(2)); done.Title != ReviewTitle || done.SelectedIdx != 4 || done.Items[0].Description != "B" {
		t.Errorf("2 on the first question: %+v, want B picked and the review page, Submit selected", done)
	}
	if again := bannerOf(t, s.PickQuestionNumber(2)); again.Title != "Name [2/3]" || again.SelectedIdx != 0 {
		t.Errorf("2 on the review page: %+v, want the second question, its custom row selected", again)
	}
	// A blank text takes back the answer it typed.
	s.ChooseQuestionRow(CustomRow)
	s.SubmitQuestionText("")
	if a := s.state.Question.Answers[1]; a.Choices() != 0 {
		t.Errorf("enter on a blank answer that was typed: %+v, want no answer", a)
	}
}

// TestQuestionForm_Numbers checks that a digit picks the option it numbers
// on the page of a question that takes one, and CustomRow after the last,
// and nothing past it, nor on the page of a question that takes several,
// whose rows are check boxes.
func TestQuestionForm_Numbers(t *testing.T) {
	s, _ := newTestService(t)
	s.NewSession()
	s.OpenQuestion(s.SessionID(), app.QuestionRequest{ID: "que_1", Questions: []agent.Question{
		{Question: "Which?", Options: []agent.QuestionOption{{Label: "A"}, {Label: "B"}}},
		{Question: "Checks?", Options: []agent.QuestionOption{{Label: "vet"}}, Multiple: true},
	}})
	if out := s.PickQuestionNumber(4); out != nil {
		t.Errorf("4 past the custom row: %v, want nothing", out)
	}
	if s.PickQuestionNumber(3); !s.QuestionTyping() {
		t.Error("3, the custom row, left the focus to the rows")
	}
	s.QuestionBack()
	if checks := bannerOf(t, s.PickQuestionNumber(1)); checks.Title != "Question [2/2]" {
		t.Fatalf("1 on the first question: %+v, want A picked and the second question", checks)
	}
	if out := s.PickQuestionNumber(1); out != nil {
		t.Errorf("1 on a question that takes several: %v, want nothing", out)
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
