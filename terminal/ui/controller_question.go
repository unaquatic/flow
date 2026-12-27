package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/fluid/textbuf"
	"github.com/unaquatic/fluid/widget"
)

// QuestionRow identifies a row of the page of a question: the index of one
// of its options, or CustomRow.
type QuestionRow int

// CustomRow is the row that types an answer of the user's own, the last of
// a question's page, after its options.
const CustomRow QuestionRow = -1

// ReviewRow identifies a row of the review page: the index of a question,
// whose answer it shows, or SubmitRow.
type ReviewRow int

// SubmitRow is the last row of the review page, which sends the answers.
const SubmitRow ReviewRow = -1

// The text of the rows and pages of a question banner.
const (
	// CustomAnswerLabel names CustomRow.
	CustomAnswerLabel = "Type your own answer"
	// SubmitLabel names SubmitRow.
	SubmitLabel = "Submit"
	// ActionMark leads SubmitRow, which acts rather than answers, where an
	// option shows its number or its check box.
	ActionMark = "[-]"
	// ReviewTitle heads the review page.
	ReviewTitle = "Review"
	// NotAnswered stands for the answer of a question that has none, on the
	// review page and under the question in the transcript.
	NotAnswered = "[no answer]"
)

// QuestionPlaceholder is what the empty input shows while it takes a typed
// answer to a question.
const QuestionPlaceholder = "Type your answer"

// The keys the banner of a question names, beside HintMove: enter chooses
// the row selected, and space checks an option of a question that takes
// several; on the review page, enter submits the answers; the arrows move
// between the pages; and esc dismisses the questions. While the input holds
// the focus, enter takes what it holds as the answer and gives the focus
// back to the rows, and esc gives it back without the edit, as HintCancel
// names it.
var (
	HintChoose   = KeyHint{Key: "enter", Action: "choose"}
	HintSubmit   = KeyHint{Key: "enter", Action: "submit"}
	HintToggle   = KeyHint{Key: "space", Action: "toggle"}
	HintDone     = KeyHint{Key: "enter", Action: "done"}
	HintQuestion = KeyHint{Key: "←/→", Action: "page"}
	HintDismiss  = KeyHint{Key: "esc", Action: "dismiss"}
)

// QuestionForm is the questions of a tool call that the banner puts to the
// user, a page each, and then the review page, which lists the answers and
// sends them, as SubmitRow does.
type QuestionForm struct {
	// Session is the session whose run asked the questions.
	Session message.SessionID
	// Request is the questions, as the app asked them.
	Request app.QuestionRequest
	// Index is the page the banner shows: the index of a question, or the
	// number of questions for the review page.
	Index int
	// Answers are the answers given so far, one per question; one that
	// picks nothing is not given yet.
	Answers []agent.Answer
	// Checked are the options picked so far of each question: any number of
	// a question that takes several, and one at most of one that takes one.
	Checked [][]bool
	// Texts are the answers typed so far to each question, which the
	// input shows again as the user comes back to it. A question's answer
	// is its options picked and its text, as Picked gives it.
	Texts []string
	// Typing reports that the input holds the focus, and takes a typed
	// answer to the question shown, as enter on CustomRow gives it the
	// focus. The arrows then move its cursor, rather than through the rows
	// and pages, until enter or esc gives the focus back.
	Typing bool
	// Row is the value of the row the banner selects as it shows the page,
	// a QuestionRow or, on the review page, a ReviewRow.
	Row any
	// Stashed reports that the input's draft was set aside as the banner
	// first opened, to be put back once the questions end.
	Stashed bool
}

// NewQuestionForm returns the form of req, a request of session's run, on
// its first question, with nothing answered.
func NewQuestionForm(session message.SessionID, req app.QuestionRequest) *QuestionForm {
	n := len(req.Questions)
	f := &QuestionForm{
		Session: session,
		Request: req,
		Answers: make([]agent.Answer, n),
		Checked: make([][]bool, n),
		Texts:   make([]string, n),
	}
	for i, q := range req.Questions {
		f.Checked[i] = make([]bool, len(q.Options))
	}
	return f
}

// Reviewing reports whether the banner shows the review page.
func (f *QuestionForm) Reviewing() bool { return f.Index == len(f.Request.Questions) }

// Question returns the question the banner shows. It must not be called on
// the review page.
func (f *QuestionForm) Question() agent.Question { return f.Request.Questions[f.Index] }

// Several reports whether the question shown takes several options.
func (f *QuestionForm) Several() bool {
	q := f.Question()
	return q.Multiple && len(q.Options) > 0
}

// TypingNow reports whether the input holds the focus, as Typing says, on
// the page of a question. A question with no options leaves the focus to
// its rows too, until enter on CustomRow gives it to the input.
func (f *QuestionForm) TypingNow() bool {
	return !f.Reviewing() && f.Typing
}

// Picked returns the answer that the options picked of the question shown,
// and the text typed to it, make, beside them.
func (f *QuestionForm) Picked() agent.Answer {
	q := f.Question()
	var a agent.Answer
	for i, on := range f.Checked[f.Index] {
		if on {
			a.Options = append(a.Options, q.Options[i].Label)
		}
	}
	a.Text = f.Texts[f.Index]
	return a
}

// DefaultRow returns the row that the page shown selects as it shows. On a
// question's page, it is the first option picked, CustomRow when only a
// text was typed, or else the first option, or CustomRow for a question
// with none. On the review page, it is SubmitRow, whether or not each
// question has an answer.
func (f *QuestionForm) DefaultRow() any {
	if f.Reviewing() {
		return SubmitRow
	}
	if i := slices.Index(f.Checked[f.Index], true); i >= 0 {
		return QuestionRow(i)
	}
	if f.Texts[f.Index] != "" || len(f.Question().Options) == 0 {
		return CustomRow
	}
	return QuestionRow(0)
}

// NextUnanswered returns the first question after the one shown, going
// round, other than it, that has no answer yet, and false when there is
// none.
func (f *QuestionForm) NextUnanswered() (int, bool) {
	n := len(f.Answers)
	for step := 1; step < n; step++ {
		if i := (f.Index + step) % n; f.Answers[i].Unanswered() {
			return i, true
		}
	}
	return 0, false
}

// OpenQuestion shows req, questions that the run of session asked, in the
// banner, as ShowPendingQuestion does, or keeps them until the banner, the
// session list, or a login that is open now closes. A session other than
// the active one asks nothing here.
func (s *Service) OpenQuestion(session message.SessionID, req app.QuestionRequest) []UIEvent {
	if session != s.SessionID() || len(req.Questions) == 0 {
		return nil
	}
	s.state.Question = NewQuestionForm(session, req)
	return s.ShowPendingQuestion()
}

// ShowPendingQuestion shows the questions waiting for an answer in the
// banner, unless none waits, or the banner, the session list, or a login is
// open, which shows them once it closes. The slash menu closes, and the
// input's draft is set aside, to be put back once the questions end.
func (s *Service) ShowPendingQuestion() []UIEvent {
	f := s.state.Question
	if f == nil || s.state.Banner != NoBanner || s.state.SessionMenuVisible || s.state.Login != nil {
		return nil
	}
	var out []UIEvent
	if s.state.SlashMenuVisible {
		out = append(out, s.HideSlashMenu()...)
	}
	if !f.Stashed {
		f.Stashed = true
		out = append(out, EventInputStash{})
	}
	s.OpenBanner(QuestionBanner)
	f.Row = f.DefaultRow()
	return append(out, s.QuestionShown()...)
}

// QuestionShown returns the events that show the page of the open form in
// the banner, as QuestionPage or ReviewPage gives it.
func (s *Service) QuestionShown() []UIEvent {
	f := s.state.Question
	if f == nil || s.state.Banner != QuestionBanner {
		return nil
	}
	var ev EventBannerShow
	if f.Reviewing() {
		ev = ReviewPage(f)
	} else {
		ev = QuestionPage(f)
	}
	return []UIEvent{ev, EventInputHintChanged{}}
}

// RecommendedMark follows, as its hint, the name of an option that is
// agent.QuestionOption.Recommended.
const RecommendedMark = "[recommended]"

// QuestionPage returns the banner of the question that f shows: its header,
// and which of how many questions it is, as "Cache DB [1/2]", the question
// under it, and then its options, each with what it means at its right, and
// the one recommended marked with RecommendedMark, then CustomRow, with the
// text typed so far at its right, picked once a text is typed. A row of a
// question that takes one shows its number, as "[1]", until it is picked,
// and then CheckMark's "[✓]" in its place; one of a question that takes
// several shows its box, checked or not, as CheckMark marks it. The arrows,
// or tab, move on to the next page, as picking an option of a question that
// takes one does. The column of what each row means starts after the
// longest name and its mark, and holds still as rows are picked, as a
// number and a box are as wide. While the input holds the focus, it shows
// under the rows, holding that text.
func QuestionPage(f *QuestionForm) EventBannerShow {
	q, n := f.Question(), len(f.Request.Questions)
	title := cmp.Or(q.Header, "Question")
	if n > 1 {
		title += fmt.Sprintf(" [%d/%d]", f.Index+1, n)
	}
	// A panel's keys start with esc's, which its title names last.
	ev := EventBannerShow{Title: title, Text: q.Question, Prominent: true}
	if f.TypingNow() {
		ev.Input, ev.Query = true, f.Texts[f.Index]
		ev.Keys = []KeyHint{HintCancel, HintDone}
	}
	several := f.Several()
	// row returns the row of index i, named name, picked or not, recommended
	// or not, with desc at its right, and widens the name column to hold the
	// name and its mark.
	row := func(i int, name, desc string, picked, recommended bool, value QuestionRow) widget.SelectItem {
		mark := CheckMark(picked)
		if !several && !picked {
			mark = fmt.Sprintf("[%d]", i+1)
		}
		item := widget.SelectItem{Name: mark + " " + name, Description: desc, Value: value}
		width := textbuf.StringWidth(item.Name) + bannerNameGap
		if recommended {
			item.Hint = RecommendedMark
			width += textbuf.StringWidth(" " + item.Hint)
		}
		ev.NameWidth = max(ev.NameWidth, width)
		return item
	}
	text := f.Texts[f.Index]
	for i, o := range q.Options {
		ev.Items = append(ev.Items, row(i, o.Label, o.Description, f.Checked[f.Index][i], o.Recommended, QuestionRow(i)))
	}
	ev.Items = append(ev.Items, row(len(q.Options), CustomAnswerLabel, text, text != "", false, CustomRow))
	ev.SelectedIdx = slices.IndexFunc(ev.Items, func(item widget.SelectItem) bool { return item.Value == f.Row })
	if ev.Keys != nil {
		return ev
	}
	ev.Keys = []KeyHint{HintDismiss, HintMove}
	if several {
		ev.Keys = append(ev.Keys, HintToggle)
	}
	ev.Keys = append(ev.Keys, HintChoose, HintQuestion)
	return ev
}

// GapRow returns the blank row above SubmitRow, which parts it from the
// rows of the answers: a disabled row, which ↑/↓ pass over.
func GapRow() widget.SelectItem { return widget.SelectItem{Disabled: true} }

// ReviewPage returns the banner of the review page of f: ReviewTitle, then
// a row for each question, numbered as "[1]", the question itself on one
// line, its runs of spaces joined into one, as the transcript lists a
// finished call's, with its answer at its right, in a column after the
// longest question, as agent.Answer.String gives it, or NotAnswered, and
// last SubmitRow, a GapRow above it, which alone takes the selection: the
// questions' rows are disabled, so that ↑/↓ never leave Submit. The arrows
// that move between the pages, and a question's number, show a question
// again.
func ReviewPage(f *QuestionForm) EventBannerShow {
	ev := EventBannerShow{Title: ReviewTitle}
	for i, q := range f.Request.Questions {
		answer := f.Answers[i].String()
		if f.Answers[i].Unanswered() {
			answer = NotAnswered
		}
		name := fmt.Sprintf("[%d] %s", i+1, strings.Join(strings.Fields(q.Question), " "))
		ev.Items = append(ev.Items, widget.SelectItem{Name: name, Description: answer, Value: ReviewRow(i), Disabled: true})
	}
	ev.Items = append(ev.Items, GapRow(), widget.SelectItem{Name: ActionMark + " " + SubmitLabel, Value: SubmitRow})
	ev.SelectedIdx = len(ev.Items) - 1
	ev.Keys = []KeyHint{HintDismiss, HintSubmit, HintQuestion}
	return ev
}

// CheckMark returns the box a row of a question's page shows in: "[✓]"
// picked, and "[ ]" not, which a question that takes one shows its number
// in place of.
func CheckMark(checked bool) string {
	if checked {
		return "[✓]"
	}
	return "[ ]"
}

// QuestionTyping reports whether the banner shows a question whose input
// holds the focus, taking a typed answer.
func (s *Service) QuestionTyping() bool {
	f := s.state.Question
	return f != nil && s.state.Banner == QuestionBanner && f.TypingNow()
}

// ShowQuestionPage shows page i of the open form: a question's, or, for the
// number of questions, the review page, with its default row selected.
func (s *Service) ShowQuestionPage(i int) []UIEvent {
	f := s.state.Question
	if f == nil || i < 0 || i > len(f.Request.Questions) {
		return nil
	}
	f.Index, f.Typing = i, false
	f.Row = f.DefaultRow()
	return s.QuestionShown()
}

// ChooseQuestionRow acts on the row of the page shown that value, an item
// value of QuestionShown, identifies, as enter does. On a question's page,
// an option of a question that takes one is picked in place of any other,
// beside the text typed, and the page moves on, as AnswerQuestion does,
// unless it was picked already, which unpicks it and stays; an option of a
// question that takes several is checked or unchecked, as ToggleQuestionRow
// does; and CustomRow gives the focus to the input, for a typed answer,
// which enter there gives back, as SubmitQuestionText does. On the review
// page, a question's row shows its page, to change its answer, and
// SubmitRow sends the answers as they stand, a question with none left
// unanswered, as SubmitQuestion does.
func (s *Service) ChooseQuestionRow(value any) []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	switch row := value.(type) {
	case ReviewRow:
		if !f.Reviewing() {
			return nil
		}
		if row != SubmitRow {
			return s.ShowQuestionPage(int(row))
		}
		return s.SubmitQuestion()
	case QuestionRow:
		if f.Reviewing() {
			return nil
		}
		q := f.Question()
		switch {
		case row == CustomRow:
			f.Typing, f.Row = true, CustomRow
			return s.QuestionShown()
		case int(row) < 0 || int(row) >= len(q.Options):
			return nil
		case f.Several():
			return s.ToggleQuestionRow(row)
		}
		picked := f.Checked[f.Index][row]
		clear(f.Checked[f.Index])
		f.Row = row
		if picked {
			f.Answers[f.Index] = f.Picked()
			return s.QuestionShown()
		}
		f.Checked[f.Index][row] = true
		return s.AnswerQuestion(f.Picked())
	}
	return nil
}

// ToggleQuestionRow checks or unchecks the option of a question that takes
// several that value identifies, as space does, which answers the question
// with the options checked, and keeps it selected. On CustomRow, it lets the
// input take a typed answer. It does nothing on another page.
func (s *Service) ToggleQuestionRow(value any) []UIEvent {
	f := s.state.Question
	row, ok := value.(QuestionRow)
	if f == nil || !ok || f.Reviewing() || !f.Several() {
		return nil
	}
	if row == CustomRow {
		f.Typing, f.Row = true, CustomRow
		return s.QuestionShown()
	}
	if int(row) < 0 || int(row) >= len(f.Checked[f.Index]) {
		return nil
	}
	f.Checked[f.Index][row] = !f.Checked[f.Index][row]
	f.Answers[f.Index] = f.Picked()
	f.Row = row
	return s.QuestionShown()
}

// PickQuestionNumber chooses the row numbered n on the page shown, as the
// digit n does: on the page of a question that takes one, its option n, or
// CustomRow after the last, whether its number shows or it is picked and
// shows "[✓]", and on the review page the question n. It does nothing on the
// page of a question that takes several, whose rows are not numbered.
func (s *Service) PickQuestionNumber(n int) []UIEvent {
	f := s.state.Question
	if f == nil || n < 1 {
		return nil
	}
	if f.Reviewing() {
		if n > len(f.Request.Questions) {
			return nil
		}
		return s.ChooseQuestionRow(ReviewRow(n - 1))
	}
	options := len(f.Question().Options)
	switch {
	case f.Several() || n > options+1:
		return nil
	case n == options+1:
		return s.ChooseQuestionRow(CustomRow)
	}
	return s.ChooseQuestionRow(QuestionRow(n - 1))
}

// SubmitQuestionText takes text, typed into the input, as the answer of
// CustomRow to the question shown, and gives the focus back to the rows,
// CustomRow selected, as enter in the input does, so that the arrows move
// through the rows and pages again. The text is part of the answer, beside
// the options picked, as Picked gives it, and CustomRow is marked picked
// unless the text is blank; a blank text takes back the one typed before.
func (s *Service) SubmitQuestionText(text string) []UIEvent {
	f := s.state.Question
	if f == nil || !f.TypingNow() {
		return nil
	}
	f.Texts[f.Index] = strings.TrimSpace(text)
	f.Answers[f.Index] = f.Picked()
	f.Typing, f.Row = false, CustomRow
	return s.QuestionShown()
}

// QuestionBack gives the focus back from the input to the rows of the
// question shown, CustomRow selected, as esc in the input does, without
// the edit: the answer typed stays as it was before the input took the
// focus.
func (s *Service) QuestionBack() []UIEvent {
	f := s.state.Question
	if f == nil || !f.TypingNow() {
		return nil
	}
	f.Typing, f.Row = false, CustomRow
	return s.QuestionShown()
}

// MoveQuestion shows the page step places after the one shown, or before it
// for a negative step, as ←/→ and tab do while the rows hold the focus. It
// stops at the first question and at the review page.
func (s *Service) MoveQuestion(step int) []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	i := min(max(f.Index+step, 0), len(f.Request.Questions))
	if i == f.Index {
		return nil
	}
	return s.ShowQuestionPage(i)
}

// AnswerQuestion records a as the answer to the question shown, and moves
// on to the next question with no answer, or, once every question has one,
// to the review page.
func (s *Service) AnswerQuestion(a agent.Answer) []UIEvent {
	f := s.state.Question
	if f == nil || f.Reviewing() {
		return nil
	}
	f.Answers[f.Index] = a
	if next, ok := f.NextUnanswered(); ok {
		return s.ShowQuestionPage(next)
	}
	return s.ShowQuestionPage(len(f.Request.Questions))
}

// SubmitQuestion sends the answers of the open form to the run that asked
// them, an empty one for each question left unanswered, which the run tells
// the model was not answered, and closes the form. A run that no longer
// waits on them, as one that stopped meanwhile, is told in a toast.
func (s *Service) SubmitQuestion() []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	err := s.app.Session(f.Session).Answer(f.Request.ID, slices.Clone(f.Answers))
	out := s.CloseQuestion()
	if err != nil {
		out = append(out, s.ShowErrorToast(fmt.Sprintf("answer not sent: %v", err))...)
	}
	return out
}

// DismissQuestion tells the run that asked the questions of the open form
// that the user declines to answer them, as esc does, and closes the form.
func (s *Service) DismissQuestion() []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	// A run that no longer waits on them has nothing to be told.
	_ = s.app.Session(f.Session).Dismiss(f.Request.ID)
	return s.CloseQuestion()
}

// EndQuestion closes the open form when it shows request id, which has
// stopped waiting, as when another client answered it or its run stopped.
func (s *Service) EndQuestion(id string) []UIEvent {
	if f := s.state.Question; f == nil || f.Request.ID != id {
		return nil
	}
	return s.CloseQuestion()
}

// CloseQuestion drops the open form, takes its banner down, and puts the
// draft the input held back.
func (s *Service) CloseQuestion() []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	s.state.Question = nil
	var out []UIEvent
	if s.state.Banner == QuestionBanner {
		s.OpenBanner(NoBanner)
		out = append(out, EventBannerHide{})
	}
	if f.Stashed {
		out = append(out, EventInputRestore{})
	}
	return append(out, EventInputHintChanged{})
}
