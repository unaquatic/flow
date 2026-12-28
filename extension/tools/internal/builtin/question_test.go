package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/unaquatic/flow/agent"
)

// scriptedAsker answers with answers, or fails with err, and records the
// questions it was asked.
type scriptedAsker struct {
	answers []agent.Answer
	err     error
	asked   []agent.Question
}

func (a *scriptedAsker) Ask(_ context.Context, _ agent.ToolCallRef, qs []agent.Question) ([]agent.Answer, error) {
	a.asked = qs
	return a.answers, a.err
}

// runQuestion runs the question tool with input, asking through asker, or
// with no one to answer when asker is nil.
func runQuestion(t *testing.T, ctx context.Context, asker agent.Asker, input string) (agent.ToolOutput, error) {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		t.Fatal(err)
	}
	if asker != nil {
		ctx = agent.WithAsker(ctx, asker, agent.ToolCallRef{MessageID: "msg_1", CallID: "call_1"})
	}
	return Question().Execute(ctx, args)
}

const twoQuestions = `{"questions":[
	{"question":"Which database should the cache use?","header":"Cache DB","options":[{"label":"SQLite","recommended":true,"description":"Reuse the app database"},{"label":"In memory"}]},
	{"question":"Which checks should run before commit?","header":"Checks","options":[{"label":"go vet"},{"label":"go test"},{"label":"staticcheck"}],"multiple":true}
]}`

// TestQuestion_Answered checks that a call returns the answers as text, each
// question with what the user picked and typed below it, and as metadata.
func TestQuestion_Answered(t *testing.T) {
	answers := []agent.Answer{
		{Options: []string{"SQLite"}},
		{Options: []string{"go vet", "staticcheck"}, Text: "also run gofmt\non every file"},
	}
	asker := &scriptedAsker{answers: answers}
	out, err := runQuestion(t, t.Context(), asker, twoQuestions)
	if err != nil {
		t.Fatal(err)
	}
	want := "The user answered your questions.\n\n" +
		"Which database should the cache use?\n- SQLite\n\n" +
		"Which checks should run before commit?\n- go vet\n- staticcheck\n- (typed) also run gofmt\n  on every file"
	if out.Text != want || out.IsError {
		t.Errorf("output = %q (error %v), want %q", out.Text, out.IsError, want)
	}
	if got, ok := QuestionAnswers(out.Metadata); !ok || !reflect.DeepEqual(got, answers) {
		t.Errorf("metadata answers = %+v, want %+v", got, answers)
	}
	if len(asker.asked) != 2 || asker.asked[1].Header != "Checks" || !asker.asked[1].Multiple {
		t.Errorf("asked %+v, want both questions", asker.asked)
	}
}

// TestQuestion_LeftUnanswered checks that a question the user left
// unanswered, with an answer that picks nothing, is listed as not answered,
// beside the others' answers.
func TestQuestion_LeftUnanswered(t *testing.T) {
	answers := []agent.Answer{{}, {Options: []string{"go vet"}}}
	out, err := runQuestion(t, t.Context(), &scriptedAsker{answers: answers}, twoQuestions)
	if err != nil {
		t.Fatal(err)
	}
	want := "The user answered your questions.\n\n" +
		"Which database should the cache use?\n- " + NotAnsweredItem + "\n\n" +
		"Which checks should run before commit?\n- go vet"
	if out.Text != want || out.IsError {
		t.Errorf("output = %q (error %v), want %q", out.Text, out.IsError, want)
	}
}

// TestQuestion_Failures checks how a call ends when the user dismisses it,
// when no one can answer, when the run stops, and when the answers do not
// fit the questions.
func TestQuestion_Failures(t *testing.T) {
	t.Run("dismissed", func(t *testing.T) {
		out, err := runQuestion(t, t.Context(), &scriptedAsker{err: agent.ErrDismissed}, twoQuestions)
		if err != nil || !out.IsError || out.Text != "["+DismissedNote+"]" {
			t.Errorf("output = %+v, err %v; want a failed run of [%s] alone", out, err, DismissedNote)
		}
	})
	t.Run("no one to answer", func(t *testing.T) {
		_, err := runQuestion(t, t.Context(), nil, twoQuestions)
		if !errors.Is(err, agent.ErrNoAsker) || err.Error() != agent.ErrNoAsker.Error() {
			t.Errorf("err = %v, want ErrNoAsker alone", err)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		// A stopped call reads as a stopped command does: [cancelled].
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		out, err := runQuestion(t, ctx, &scriptedAsker{err: context.Canceled}, twoQuestions)
		if err != nil || !out.IsError || out.Text != "["+CancelledNote+"]" {
			t.Errorf("output = %+v, err %v; want a failed run of [%s] alone", out, err, CancelledNote)
		}
	})
	t.Run("answers that do not fit", func(t *testing.T) {
		_, err := runQuestion(t, t.Context(), &scriptedAsker{answers: []agent.Answer{{Text: "x"}}}, twoQuestions)
		if err == nil {
			t.Error("err = nil, want the answers refused")
		}
	})
}

// TestParseQuestions checks which questions a call may ask, and that their
// texts are tidied.
func TestParseQuestions(t *testing.T) {
	tests := map[string]struct {
		input   string
		wantErr string
	}{
		"free text":      {input: `[{"question":"Name?","header":"Name","options":[]}]`},
		"encoded list":   {input: `"[{\"question\":\"Name?\",\"header\":\"Name\"}]"`},
		"empty":          {input: `[]`, wantErr: "questions is empty"},
		"not a list":     {input: `{"question":"Name?"}`, wantErr: "must be an array"},
		"too many":       {input: `[{"question":"1"},{"question":"2"},{"question":"3"},{"question":"4"},{"question":"5"}]`, wantErr: "ask at most 4"},
		"no question":    {input: `[{"question":" ","header":"Name"}]`, wantErr: "questions[0]: question is empty"},
		"empty label":    {input: `[{"question":"Which?","options":[{"label":" "}]}]`, wantErr: "questions[0].options[0]: label is empty"},
		"label twice":    {input: `[{"question":"Which?","options":[{"label":"A"},{"label":" A "}]}]`, wantErr: `label "A" is offered twice`},
		"too many opts":  {input: `[{"question":"Which?","options":[{"label":"1"},{"label":"2"},{"label":"3"},{"label":"4"},{"label":"5"},{"label":"6"},{"label":"7"},{"label":"8"},{"label":"9"}]}]`, wantErr: "offer at most 8"},
		"missing fields": {input: `[{"question":"Name?"}]`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var v any
			if err := json.Unmarshal([]byte(tt.input), &v); err != nil {
				t.Fatal(err)
			}
			_, err := ParseQuestions(v)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v; want one containing %q", err, tt.wantErr)
			}
		})
	}

	var v any
	json.Unmarshal([]byte(`[{"question":"  Which?\n","header":" Cache\n DB ","options":[{"label":" In\n memory ","description":" Fast ","recommended":true}]}]`), &v)
	qs, err := ParseQuestions(v)
	if err != nil {
		t.Fatal(err)
	}
	want := agent.Question{Question: "Which?", Header: "Cache DB", Options: []agent.QuestionOption{{Label: "In memory", Description: "Fast", Recommended: true}}}
	if !reflect.DeepEqual(qs[0], want) {
		t.Errorf("question = %+v, want %+v", qs[0], want)
	}
}

// TestQuestionAnswers checks that the answers read from the metadata of a
// call as stored, decoded from JSON, as well as from the call's own.
func TestQuestionAnswers(t *testing.T) {
	var stored map[string]any
	json.Unmarshal([]byte(`{"answers":[{"options":["go vet"],"text":"gofmt"}]}`), &stored)
	got, ok := QuestionAnswers(stored)
	if want := []agent.Answer{{Options: []string{"go vet"}, Text: "gofmt"}}; !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("answers = %+v, %v; want %+v", got, ok, want)
	}
	if _, ok := QuestionAnswers(nil); ok {
		t.Error("answers of no metadata: ok, want none")
	}
}

// TestQuestionSchema checks that the schema describes each question as an
// object with its question, header and options.
func TestQuestionSchema(t *testing.T) {
	b, err := json.Marshal(Question().Schema)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"multiple":{"type":"boolean"`,
		`"required":["question","header","options"]`,
		`"required":["label"]`,
		`"required":["questions"]`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("schema %s; want it to hold %s", b, want)
		}
	}
}
