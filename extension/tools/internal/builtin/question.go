package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/unaquatic/flow/agent"
)

// The limits of a question call: the questions it asks at most, and the
// options each offers at most. A question may offer none, and then takes a
// typed answer alone.
const (
	MaxQuestions = 4
	MaxOptions   = 8
)

// DismissedNote is the marker that ends the output of a question call the
// user dismissed, in brackets, as FailedToolRun writes it.
const DismissedNote = "dismissed"

// CancelledNote is the marker that is the whole output of a question call
// whose run stopped before anyone answered it, as of a stopped command.
const CancelledNote = "cancelled"

// AnswersKey is the key of the answers in the metadata of a completed
// question call, as QuestionAnswers reads them.
const AnswersKey = "answers"

// Question returns a tool that puts questions to the user, through the
// agent.Asker of its call, as agent.AskUser asks them, and waits for the
// answers, which it returns as AnswersText writes them, and as metadata
// under AnswersKey. A call the user dismisses fails with DismissedNote, one
// whose run stops first with CancelledNote, and one in a run where no one
// can answer, as a printed one, fails at once. A compaction keeps its calls,
// as they hold the user's answers.
func Question() agent.Tool {
	option := agent.PropertySchema{
		Type: "object",
		Properties: map[string]agent.PropertySchema{
			"label":       {Type: "string", Description: "A few words."},
			"description": {Type: "string", Description: "What picking it means."},
			"recommended": {Type: "boolean", Description: "Mark the option you recommend; the label stays plain."},
		},
		Required: []string{"label"},
	}
	return agent.Tool{
		Name:          "question",
		KeepOnCompact: true,
		Description: "Ask the user questions and wait for the answers. " +
			"Use it for preferences, choices between approaches, or facts only the user knows.",
		Schema: agent.InputSchema{
			Type: "object",
			Properties: map[string]agent.PropertySchema{
				"questions": {
					Type:        "array",
					Description: fmt.Sprintf("At most %d.", MaxQuestions),
					Items: &agent.PropertySchema{
						Type: "object",
						Properties: map[string]agent.PropertySchema{
							"question": {Type: "string", Description: "The full question."},
							"header":   {Type: "string", Description: "A short label, such as \"Cache DB\"."},
							"options": {Type: "array", Items: &option, Description: fmt.Sprintf("At most %d. ", MaxOptions) +
								"Put the one you recommend first, with recommended set."},
							"multiple": {Type: "boolean", Description: "Let the user pick more than one option."},
						},
						Required: []string{"question", "header", "options"},
					},
				},
			},
			Required: []string{"questions"},
		},
		Execute: func(ctx context.Context, args map[string]any) (agent.ToolOutput, error) {
			v, ok := args["questions"]
			if !ok {
				return agent.ToolOutput{}, errors.New("missing questions")
			}
			qs, err := ParseQuestions(v)
			if err != nil {
				return agent.ToolOutput{}, err
			}
			answers, err := agent.AskUser(ctx, qs)
			switch {
			case errors.Is(err, agent.ErrDismissed):
				return agent.FailedToolRun("", DismissedNote), nil
			case errors.Is(err, agent.ErrNoAsker):
				return agent.ToolOutput{}, err
			case ctx.Err() != nil:
				// The run stopped before anyone answered, as a stopped
				// command is cancelled.
				return agent.FailedToolRun("", CancelledNote), nil
			case err != nil:
				return agent.ToolOutput{}, err
			}
			if err := agent.CheckAnswers(qs, answers); err != nil {
				return agent.ToolOutput{}, err
			}
			return agent.ToolOutput{
				Text:     AnswersText(qs, answers),
				Metadata: map[string]any{AnswersKey: answers},
			}, nil
		},
	}
}

// ParseQuestions returns the questions that v, the questions argument of a
// question call, holds: an array of questions, as JSON decodes into a
// map[string]any, or that array encoded as a JSON string, as some models
// send it. There are one to MaxQuestions, each with a question, and at most
// MaxOptions options, whose labels are set and differ. The spaces around
// each text are dropped, and each run of spaces in a header or a label is
// joined into one space, so that it shows on one line.
func ParseQuestions(v any) ([]agent.Question, error) {
	data, ok := v.(string)
	if !ok {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("questions: %w", err)
		}
		data = string(b)
	}
	var qs []agent.Question
	if err := json.Unmarshal([]byte(data), &qs); err != nil {
		return nil, fmt.Errorf("questions must be an array of questions with question, header and options: %w", err)
	}
	switch {
	case len(qs) == 0:
		return nil, errors.New("questions is empty")
	case len(qs) > MaxQuestions:
		return nil, fmt.Errorf("%d questions; ask at most %d in a call", len(qs), MaxQuestions)
	}
	for i := range qs {
		q := &qs[i]
		q.Question = strings.TrimSpace(q.Question)
		q.Header = strings.Join(strings.Fields(q.Header), " ")
		if q.Question == "" {
			return nil, fmt.Errorf("questions[%d]: question is empty", i)
		}
		if len(q.Options) > MaxOptions {
			return nil, fmt.Errorf("questions[%d]: %d options; offer at most %d", i, len(q.Options), MaxOptions)
		}
		if q.Options == nil {
			// Clients read a question with no options as an empty list.
			q.Options = []agent.QuestionOption{}
		}
		for j := range q.Options {
			o := &q.Options[j]
			o.Label = strings.Join(strings.Fields(o.Label), " ")
			o.Description = strings.TrimSpace(o.Description)
			if o.Label == "" {
				return nil, fmt.Errorf("questions[%d].options[%d]: label is empty", i, j)
			}
			if slices.ContainsFunc(q.Options[:j], func(p agent.QuestionOption) bool { return p.Label == o.Label }) {
				return nil, fmt.Errorf("questions[%d].options[%d]: label %q is offered twice", i, j, o.Label)
			}
		}
	}
	return qs, nil
}

// NotAnsweredItem is the item that a question left unanswered lists under
// it in AnswersText.
const NotAnsweredItem = "(not answered)"

// AnswersText returns what a question call tells the model the user
// answered qs: each question, a blank line apart, with what the user picked
// below it, an item per line, the text they typed marked as typed, or
// NotAnsweredItem for a question they left unanswered.
func AnswersText(qs []agent.Question, answers []agent.Answer) string {
	var b strings.Builder
	if len(qs) == 1 {
		b.WriteString("The user answered your question.")
	} else {
		b.WriteString("The user answered your questions.")
	}
	for i, q := range qs {
		b.WriteString("\n\n")
		b.WriteString(q.Question)
		if i >= len(answers) || answers[i].Unanswered() {
			b.WriteString("\n- " + NotAnsweredItem)
			continue
		}
		for _, label := range answers[i].Options {
			b.WriteString("\n- ")
			b.WriteString(label)
		}
		if text := strings.TrimSpace(answers[i].Text); text != "" {
			b.WriteString("\n- (typed) ")
			b.WriteString(strings.ReplaceAll(text, "\n", "\n  "))
		}
	}
	return b.String()
}

// QuestionAnswers returns the answers that metadata, that of a completed
// question call, holds under AnswersKey, as the call returned them or as
// they decode from the stored JSON, and reports whether it holds any.
func QuestionAnswers(metadata map[string]any) ([]agent.Answer, bool) {
	v, ok := metadata[AnswersKey]
	if !ok {
		return nil, false
	}
	if answers, ok := v.([]agent.Answer); ok {
		return answers, true
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var answers []agent.Answer
	if err := json.Unmarshal(data, &answers); err != nil {
		return nil, false
	}
	return answers, true
}
