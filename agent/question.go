package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/unaquatic/flow/agent/message"
)

// Question is a question that a tool call, such as one of the question
// tool, puts to the user, with the options the user picks from. The user may
// always type an answer of their own instead.
type Question struct {
	// Question is the whole question, such as "Which database should the
	// cache use?".
	Question string `json:"question"`
	// Header is a short label of the question, such as "Cache DB".
	Header string `json:"header"`
	// Options are the answers the user picks from, in order. A question
	// with none takes a typed answer alone.
	Options []QuestionOption `json:"options"`
	// Multiple lets the user pick more than one option.
	Multiple bool `json:"multiple,omitempty"`
}

// QuestionOption is one answer a Question offers.
type QuestionOption struct {
	// Label is the option's text, which an Answer names it by.
	Label string `json:"label"`
	// Description says what picking the option means, or is empty.
	Description string `json:"description,omitempty"`
	// Recommended marks the option that whoever asks recommends, which
	// clients show beside its Label rather than in it.
	Recommended bool `json:"recommended,omitempty"`
}

// Answer is what the user answered a Question: the options they picked, the
// text they typed, or both, the text beside the options. An Answer that
// picks nothing, as Unanswered reports, is a question the user left
// unanswered.
type Answer struct {
	// Options are the labels of the options picked, in the order the
	// question lists them.
	Options []string `json:"options,omitempty"`
	// Text is the answer the user typed, or empty.
	Text string `json:"text,omitempty"`
}

// Choices returns the number of things a picks: its options, and its text
// when it has any.
func (a Answer) Choices() int {
	n := len(a.Options)
	if strings.TrimSpace(a.Text) != "" {
		n++
	}
	return n
}

// Unanswered reports whether a picks nothing: the question it answers was
// left unanswered.
func (a Answer) Unanswered() bool { return a.Choices() == 0 }

// String returns a on one line, as the terminal UI shows it: the labels
// picked, and then the text typed, its runs of spaces joined into one,
// separated by commas, as "go vet, staticcheck, also gofmt".
func (a Answer) String() string {
	parts := slices.Clone(a.Options)
	if text := strings.Join(strings.Fields(a.Text), " "); text != "" {
		parts = append(parts, text)
	}
	return strings.Join(parts, ", ")
}

// Check reports why a does not answer q, or nil when it does: it picks
// only options that q lists, each once, and, unless q is Multiple, one
// option at most, beside which the user may type a text of their own. One
// that picks nothing leaves q unanswered, which the user may.
func (q Question) Check(a Answer) error {
	if n := len(a.Options); n > 1 && !q.Multiple {
		return fmt.Errorf("%d options picked of a question that takes one", n)
	}
	for i, label := range a.Options {
		if !slices.ContainsFunc(q.Options, func(o QuestionOption) bool { return o.Label == label }) {
			return fmt.Errorf("no option %q", label)
		}
		if slices.Contains(a.Options[:i], label) {
			return fmt.Errorf("option %q picked twice", label)
		}
	}
	return nil
}

// CheckAnswers reports why answers do not answer qs, an answer to each
// question in order, as Question.Check tells, or nil when they do.
func CheckAnswers(qs []Question, answers []Answer) error {
	if len(answers) != len(qs) {
		return fmt.Errorf("%d answers to %d questions", len(answers), len(qs))
	}
	for i, q := range qs {
		if err := q.Check(answers[i]); err != nil {
			return fmt.Errorf("answers[%d]: %w", i, err)
		}
	}
	return nil
}

// ToolCallRef names the tool call that asks the user questions.
type ToolCallRef struct {
	// MessageID identifies the agent message that holds the call.
	MessageID message.ID
	// CallID is the provider-assigned identifier of the call.
	CallID string
}

// Asker puts the questions of a tool call to the user and waits for the
// answers, as the app does through its clients.
type Asker interface {
	// Ask puts qs, which call asks, to the user, and returns an answer to
	// each, in order, that CheckAnswers accepts. It returns ErrDismissed
	// when the user declines to answer, and ctx's error once ctx ends.
	Ask(ctx context.Context, call ToolCallRef, qs []Question) ([]Answer, error)
}

var (
	// ErrNoAsker reports a run in which no one can answer questions, such
	// as a printed one.
	ErrNoAsker = errors.New("no one can answer questions in this run")
	// ErrDismissed reports questions that the user declined to answer.
	ErrDismissed = errors.New("dismissed")
)

// askerKey is the context key of the BoundAsker that WithAsker binds. It is
// unexported, as a context key is, so that no other package's key collides
// with it.
type askerKey struct{}

// BoundAsker is an Asker bound to the tool call that asks through it, as
// WithAsker binds it.
type BoundAsker struct {
	// Asker puts the questions to the user, or is nil when no one can.
	Asker Asker
	// Call is the tool call that asks.
	Call ToolCallRef
}

// WithAsker returns ctx with asker bound to tool call call, so that the
// tool that runs the call asks the user through it with AskUser. A nil
// asker leaves no one to answer.
func WithAsker(ctx context.Context, asker Asker, call ToolCallRef) context.Context {
	return context.WithValue(ctx, askerKey{}, BoundAsker{Asker: asker, Call: call})
}

// AskUser puts qs to the user through the Asker that WithAsker bound to ctx,
// for the tool call it names, and returns the answers. It returns ErrNoAsker
// when ctx has none, as in a run where no one can answer.
func AskUser(ctx context.Context, qs []Question) ([]Answer, error) {
	b, ok := ctx.Value(askerKey{}).(BoundAsker)
	if !ok || b.Asker == nil {
		return nil, ErrNoAsker
	}
	return b.Asker.Ask(ctx, b.Call, qs)
}
