package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/fluid/widget"
)

// QuestionRow identifies a row of the banner that shows a question: the
// index of one of its options, or CustomRow.
type QuestionRow int

// CustomRow is the row that types an answer of the user's own, after the
// question's options.
const CustomRow QuestionRow = -1

// CustomAnswerLabel names CustomRow.
const CustomAnswerLabel = "Type your own answer"

// QuestionPlaceholder is what the empty input shows while it takes a typed
// answer to a question.
const QuestionPlaceholder = "Type your answer"

// The keys the banner of a question names, beside HintMove: enter picks an
// option of a question that takes one, and confirms the options checked of
// one that takes several, whose options space checks; enter sends a typed
// answer, and esc goes back from it to the options; the arrows, or tab, move
// between the questions of a call that asks several; and esc dismisses them
// all.
var (
	HintChoose   = KeyHint{Key: "enter", Action: "choose"}
	HintConfirm  = KeyHint{Key: "enter", Action: "confirm"}
	HintToggle   = KeyHint{Key: "space", Action: "toggle"}
	HintAnswer   = KeyHint{Key: "enter", Action: "answer"}
	HintBack     = KeyHint{Key: "esc", Action: "back"}
	HintQuestion = KeyHint{Key: "←/→", Action: "question"}
	HintNext     = KeyHint{Key: "tab", Action: "question"}
	HintDismiss  = KeyHint{Key: "esc", Action: "dismiss"}
)

// QuestionForm is the questions of a tool call that the banner puts to the
// user, one at a time, and the answers given so far, which go to the app
// once every question has one.
type QuestionForm struct {
	// Session is the session whose run asked the questions.
	Session message.SessionID
	// Request is the questions, as the app asked them.
	Request app.QuestionRequest
	// Index is the question the banner shows.
	Index int
	// Answers are the answers given so far, one per question; one that
	// picks nothing is not given yet.
	Answers []agent.Answer
	// Checked are the options checked so far of each question that takes
	// several.
	Checked [][]bool
	// Texts are the answers typed so far to each question, which the
	// input shows again as the user comes back to it.
	Texts []string
	// Typing reports that the input takes a typed answer to the question
	// shown.
	Typing bool
	// Row is the row the banner selects as it shows the question.
	Row QuestionRow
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

// Question returns the question the banner shows.
func (f *QuestionForm) Question() agent.Question { return f.Request.Questions[f.Index] }

// TypingNow reports whether the input takes a typed answer to the question
// shown: as the user asked for it, or since the question offers no options.
func (f *QuestionForm) TypingNow() bool {
	return f.Typing || len(f.Question().Options) == 0
}

// Picked returns the answer that the options checked of the question shown,
// and the text typed to it, make, for a question that takes several.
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

// DefaultRow returns the row that the question shown selects as it shows:
// the first option its answer picks, CustomRow when its answer was typed,
// or else its first row.
func (f *QuestionForm) DefaultRow() QuestionRow {
	q, a := f.Question(), f.Answers[f.Index]
	if len(a.Options) > 0 {
		if i := slices.IndexFunc(q.Options, func(o agent.QuestionOption) bool { return o.Label == a.Options[0] }); i >= 0 {
			return QuestionRow(i)
		}
	}
	if a.Text != "" {
		return CustomRow
	}
	return 0
}

// Unanswered returns the first question after the one shown, going round,
// that has no answer yet, and false when every question has one.
func (f *QuestionForm) Unanswered() (int, bool) {
	n := len(f.Answers)
	for step := 1; step <= n; step++ {
		if i := (f.Index + step) % n; f.Answers[i].Choices() == 0 {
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

// QuestionShown returns the events that show the question of the open form
// in the banner: its header, and which of how many questions it is, as
// "Cache DB [1/2]", the question under it, and then its options, each
// checked or not for a question that takes several, and CustomRow, with the
// text typed so far after it, or, while the input takes a typed answer, the
// input under the question, holding that text.
func (s *Service) QuestionShown() []UIEvent {
	f := s.state.Question
	if f == nil || s.state.Banner != QuestionBanner {
		return nil
	}
	q, n := f.Question(), len(f.Request.Questions)
	title := cmp.Or(q.Header, "Question")
	if n > 1 {
		title += fmt.Sprintf(" [%d/%d]", f.Index+1, n)
	}
	// A panel's keys start with esc's, which its title names last.
	ev := EventBannerShow{Title: title, Text: q.Question, Prominent: true}
	if f.TypingNow() {
		ev.Input, ev.Query = true, f.Texts[f.Index]
		ev.Keys = []KeyHint{HintDismiss, HintAnswer}
		if len(q.Options) > 0 {
			ev.Keys[0] = HintBack
		}
		if n > 1 {
			ev.Keys = append(ev.Keys, HintNext)
		}
		return []UIEvent{ev, EventInputHintChanged{}}
	}
	text := f.Texts[f.Index]
	for i, o := range q.Options {
		name := o.Label
		if q.Multiple {
			name = CheckMark(f.Checked[f.Index][i]) + " " + name
		}
		ev.Items = append(ev.Items, widget.SelectItem{Name: name, Description: o.Description, Value: QuestionRow(i)})
	}
	custom := CustomAnswerLabel
	if q.Multiple {
		custom = CheckMark(strings.TrimSpace(text) != "") + " " + custom
	}
	ev.Items = append(ev.Items, widget.SelectItem{Name: custom, Description: text, Value: CustomRow})
	ev.SelectedIdx = int(f.Row)
	if f.Row == CustomRow {
		ev.SelectedIdx = len(q.Options)
	}
	ev.Keys = []KeyHint{HintDismiss, HintMove}
	if q.Multiple {
		ev.Keys = append(ev.Keys, HintToggle, HintConfirm)
	} else {
		ev.Keys = append(ev.Keys, HintChoose)
	}
	if n > 1 {
		ev.Keys = append(ev.Keys, HintQuestion)
	}
	return []UIEvent{ev, EventInputHintChanged{}}
}

// CheckMark returns the box an option that a question taking several shows
// in: "[✓]" checked, and "[ ]" not.
func CheckMark(checked bool) string {
	if checked {
		return "[✓]"
	}
	return "[ ]"
}

// QuestionTyping reports whether the banner shows a question whose answer
// the input takes, typed.
func (s *Service) QuestionTyping() bool {
	f := s.state.Question
	return f != nil && s.state.Banner == QuestionBanner && f.TypingNow()
}

// ChooseQuestionRow acts on the row of the question shown that value, an
// item value of QuestionShown, identifies, as enter does: CustomRow lets
// the input take a typed answer; an option answers a question that takes
// one; and for a question that takes several, the options checked, and the
// text typed, answer it, the option chosen checked first when nothing else
// answers it. Once answered, the banner moves on to the next question with
// no answer, or sends the answers once every question has one.
func (s *Service) ChooseQuestionRow(value any) []UIEvent {
	f := s.state.Question
	row, ok := value.(QuestionRow)
	if f == nil || !ok {
		return nil
	}
	q := f.Question()
	if row == CustomRow {
		f.Typing, f.Row = true, CustomRow
		return s.QuestionShown()
	}
	if int(row) < 0 || int(row) >= len(q.Options) {
		return nil
	}
	f.Row = row
	if !q.Multiple {
		return s.AnswerQuestion(agent.Answer{Options: []string{q.Options[row].Label}})
	}
	if f.Picked().Choices() == 0 {
		f.Checked[f.Index][row] = true
	}
	return s.AnswerQuestion(f.Picked())
}

// ToggleQuestionRow checks or unchecks the option of a question that takes
// several that value identifies, as space does, and keeps it selected. On
// CustomRow, it lets the input take a typed answer. It does nothing for a
// question that takes one.
func (s *Service) ToggleQuestionRow(value any) []UIEvent {
	f := s.state.Question
	row, ok := value.(QuestionRow)
	if f == nil || !ok || !f.Question().Multiple {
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
	f.Row = row
	return s.QuestionShown()
}

// SubmitQuestionText takes text, typed into the input, as the answer to
// the question shown, beside the options checked of a question that takes
// several, as enter does. A blank text answers nothing, and leaves the
// input to take one, but for a question whose options checked answer it.
func (s *Service) SubmitQuestionText(text string) []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	f.Texts[f.Index] = strings.TrimSpace(text)
	if !f.Question().Multiple {
		if f.Texts[f.Index] == "" {
			return nil
		}
		return s.AnswerQuestion(agent.Answer{Text: f.Texts[f.Index]})
	}
	a := f.Picked()
	if a.Choices() == 0 {
		return nil
	}
	return s.AnswerQuestion(a)
}

// QuestionBack takes the input back from a typed answer to the options of
// the question shown, as esc does, keeping text, what was typed, for when
// the user comes back to it. A question with no options has nothing to go
// back to, and esc dismisses the questions, as DismissQuestion does.
func (s *Service) QuestionBack(text string) []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	if len(f.Question().Options) == 0 {
		return s.DismissQuestion()
	}
	f.Texts[f.Index] = strings.TrimSpace(text)
	f.Typing, f.Row = false, CustomRow
	return s.QuestionShown()
}

// MoveQuestion shows the question step places after the one shown, or
// before it for a negative step, as ←/→ and tab do, keeping text, what the
// input holds as a typed answer, as QuestionBack does. It stops at the
// first and the last question.
func (s *Service) MoveQuestion(step int, text string) []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	i := min(max(f.Index+step, 0), len(f.Request.Questions)-1)
	if i == f.Index {
		return nil
	}
	if f.TypingNow() {
		f.Texts[f.Index] = strings.TrimSpace(text)
	}
	f.Index, f.Typing = i, false
	f.Row = f.DefaultRow()
	return s.QuestionShown()
}

// AnswerQuestion records a as the answer to the question shown, and moves
// on to the next question with no answer, or, once every question has one,
// sends the answers to the run, as SubmitQuestion does.
func (s *Service) AnswerQuestion(a agent.Answer) []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	f.Answers[f.Index] = a
	f.Typing = false
	next, ok := f.Unanswered()
	if !ok {
		return s.SubmitQuestion()
	}
	f.Index = next
	f.Row = f.DefaultRow()
	return s.QuestionShown()
}

// SubmitQuestion sends the answers of the open form to the run that asked
// them, and closes the form. A run that no longer waits on them, as one
// that stopped meanwhile, is told in a toast.
func (s *Service) SubmitQuestion() []UIEvent {
	f := s.state.Question
	if f == nil {
		return nil
	}
	err := s.app.Session(f.Session).Answer(f.Request.ID, slices.Clone(f.Answers))
	out := s.CloseQuestion()
	if err != nil {
		out = append(out, s.ShowToast(fmt.Sprintf("Answer not sent: %v", err))...)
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
