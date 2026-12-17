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

// AnswersKey is the key of the answers in the metadata of a completed
// question call, as QuestionAnswers reads them.
const AnswersKey = "answers"

// Question returns a tool that puts questions to the user, through the
// agent.Asker of its call, as agent.AskUser asks them, and waits for the
// answers, which it returns as AnswersText writes them, and as metadata
// under AnswersKey. A call the user dismisses fails with DismissedNote, and
// one in a run where no one can answer, as a printed one, fails at once.
func Question() agent.Tool {
	option := agent.PropertySchema{
		Type: "object",
		Properties: map[string]agent.PropertySchema{
			"label":       {Type: "string", Description: "The option's text, in a few words."},
			"description": {Type: "string", Description: "What picking the option means."},
		},
		Required: []string{"label"},
	}
	return agent.Tool{
		Name: "question",
		Description: "Ask the user one or more questions and wait for the answers. Use it when you need the user's preferences, a choice between approaches, or facts only they know, before you go on. " +
			"Do not use it for what you can find out yourself, or to ask for permission to go on. " +
			fmt.Sprintf("Ask at most %d questions in a call, each with at most %d short options. ", MaxQuestions, MaxOptions) +
			"Put the option you recommend first, with \"(Recommended)\" at the end of its label, and set multiple when more than one option may apply. " +
			"The user may leave a question unanswered; go on with your best judgement for it. " +
			"The user can always type an answer of their own, so add no \"Other\" option; a question with no options takes a typed answer alone. Returns the answers.",
		Schema: agent.InputSchema{
			Type: "object",
			Properties: map[string]agent.PropertySchema{
				"questions": {
					Type:        "array",
					Description: "The questions to ask, in order.",
					Items: &agent.PropertySchema{
						Type: "object",
						Properties: map[string]agent.PropertySchema{
							"question": {Type: "string", Description: "The whole question, such as \"Which database should the cache use?\"."},
							"header":   {Type: "string", Description: "A short label of the question, at most 30 characters, such as \"Cache DB\"."},
							"options":  {Type: "array", Description: "The answers to pick from, in order.", Items: &option},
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
				return agent.FailedToolRun("The user dismissed the questions without answering. Do not ask them again; go on with your best judgement, or ask in your reply.", DismissedNote), nil
			case errors.Is(err, agent.ErrNoAsker):
				return agent.ToolOutput{}, fmt.Errorf("%w; go on with your best judgement, and say what you assumed", err)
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
