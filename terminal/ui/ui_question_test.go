package ui

import (
	"testing"

	"github.com/unaquatic/fluid/input"
)

// press sends ui a key named name, with no modifiers.
func press(ui *UI, name input.KeyName) {
	ui.HandleKey(&input.KeyEvent{Name: name})
}

// TestQuestionKeys checks the keys of a question the banner shows: the
// input's draft is set aside as it opens; ↑/↓ move through the options,
// enter picks one and moves on, space checks one of a question that takes
// several, ←/→ move between questions, keeping what was answered; the row
// that types an answer shows the input, and esc goes back from it, keeping
// what was typed; and esc dismisses the questions, which puts the draft
// back.
func TestQuestionKeys(t *testing.T) {
	ui := newInputTestUI(t)
	s := ui.service
	ui.input.InsertText("draft prompt")
	ui.Apply(s.OpenQuestion(s.SessionID(), frameQuestion(t)))
	if s.state.Banner != QuestionBanner || ui.input.Text() != "" || ui.inputContentRow.Visible() {
		t.Fatalf("banner %v, input %q shown %v; want the question open, the input hidden and empty", s.state.Banner, ui.input.Text(), ui.inputContentRow.Visible())
	}

	press(ui, input.KeyDown)
	press(ui, input.KeyEnter)
	f := s.state.Question
	if f.Index != 1 || len(f.Answers[0].Options) != 1 || f.Answers[0].Options[0] != "In memory" {
		t.Fatalf("after ↓ and enter: question %d, answers %+v; want In memory picked and the second question shown", f.Index, f.Answers)
	}
	press(ui, input.KeySpace)
	if !f.Checked[1][0] {
		t.Error("space left go vet unchecked")
	}
	press(ui, input.KeyLeft)
	if f.Index != 0 || ui.bannerMenu.SelectedIndex() != 1 {
		t.Errorf("after ←: question %d, row %d; want the first question, its answer selected", f.Index, ui.bannerMenu.SelectedIndex())
	}
	press(ui, input.KeyRight)
	for range 3 {
		press(ui, input.KeyDown)
	}
	press(ui, input.KeyEnter)
	if !s.QuestionTyping() || !ui.inputContentRow.Visible() {
		t.Fatal("enter on the row that types an answer did not show the input")
	}
	ui.input.InsertText("lint too")
	press(ui, input.KeyEscape)
	if s.QuestionTyping() || f.Texts[1] != "lint too" || ui.bannerMenu.SelectedIndex() != 3 {
		t.Errorf("esc from the input: typing %v, kept %q, row %d; want the options, the text kept, its row selected", s.QuestionTyping(), f.Texts[1], ui.bannerMenu.SelectedIndex())
	}

	press(ui, input.KeyEscape)
	if s.state.Question != nil || s.state.Banner != NoBanner {
		t.Fatalf("after esc: question %v, banner %v; want it dismissed", s.state.Question, s.state.Banner)
	}
	if got := ui.input.Text(); got != "draft prompt" {
		t.Errorf("input = %q after the question closed, want the draft back", got)
	}
}
