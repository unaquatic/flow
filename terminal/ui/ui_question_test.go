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
// input's draft is set aside as it opens; ↑/↓ move through the rows, enter
// picks an option and moves on, space checks one of a question that takes
// several, ←/→ move between pages, keeping what was answered; enter on the
// row that types an answer focuses the input under the rows, which then
// takes the arrows, enter there gives the focus back with what was typed,
// and esc without the edit; → on the last question shows the review page,
// where ↑/↓ never leave Submit, and a digit shows the question it numbers;
// and esc dismisses the questions, which puts the draft back.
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
	if !s.QuestionTyping() || !ui.inputContentRow.Visible() || ui.bannerMenu.ItemCount() != 4 {
		t.Fatal("enter on the row that types an answer did not focus the input under the rows")
	}
	// The focused input takes the arrows; the rows stay as they were.
	ui.input.InsertText("lint too")
	press(ui, input.KeyUp)
	if ui.bannerMenu.SelectedIndex() != 3 {
		t.Errorf("↑ in the input moved the rows to %d, want them left on the custom row", ui.bannerMenu.SelectedIndex())
	}
	press(ui, input.KeyEnter)
	if s.QuestionTyping() || ui.inputContentRow.Visible() || f.Texts[1] != "lint too" || !f.Checked[1][0] ||
		ui.bannerMenu.SelectedIndex() != 3 {
		t.Errorf("enter in the input: typing %v, kept %q, row %d; want the focus back, the text kept, its row selected", s.QuestionTyping(), f.Texts[1], ui.bannerMenu.SelectedIndex())
	}
	press(ui, input.KeyEnter)
	ui.input.InsertText(" and more")
	press(ui, input.KeyEscape)
	if s.QuestionTyping() || f.Texts[1] != "lint too" {
		t.Errorf("esc in the input: typing %v, text %q; want the focus back without the edit", s.QuestionTyping(), f.Texts[1])
	}

	// The custom row is the last row, with no Next under it: ↓ goes round
	// to the first, and → on the last question shows the review page, where
	// a digit shows the question it numbers.
	press(ui, input.KeyDown)
	if ui.bannerMenu.SelectedIndex() != 0 {
		t.Errorf("↓ on the custom row moved to row %d, want the first, 0", ui.bannerMenu.SelectedIndex())
	}
	press(ui, input.KeyRight)
	if !f.Reviewing() || ui.bannerMenu.SelectedIndex() != 3 {
		t.Fatalf("→ on the last question: page %d, row %d; want the review page, Submit selected", f.Index, ui.bannerMenu.SelectedIndex())
	}
	// ↑/↓ never leave Submit, the only row the review page lets them select.
	press(ui, input.KeyUp)
	press(ui, input.KeyDown)
	press(ui, input.KeyUp)
	if ui.bannerMenu.SelectedIndex() != 3 {
		t.Errorf("↑/↓ on the review page moved to row %d, want Submit, 3", ui.bannerMenu.SelectedIndex())
	}
	press(ui, "1")
	if f.Index != 0 || ui.bannerMenu.SelectedIndex() != 1 {
		t.Errorf("1 on the review page: page %d, row %d; want the first question, its answer selected", f.Index, ui.bannerMenu.SelectedIndex())
	}

	press(ui, input.KeyEscape)
	if s.state.Question != nil || s.state.Banner != NoBanner {
		t.Fatalf("after esc: question %v, banner %v; want it dismissed", s.state.Question, s.state.Banner)
	}
	if got := ui.input.Text(); got != "draft prompt" {
		t.Errorf("input = %q after the question closed, want the draft back", got)
	}
}
