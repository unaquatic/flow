package agent_test

import (
	"context"
	"errors"
	"testing"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/agenttest"
	"github.com/unaquatic/flow/agent/message"
)

// TestQuestionCheck checks which answers a question takes: options it lists,
// each once, one option at most unless it takes several, a typed text beside
// them, or nothing, as a question left unanswered.
func TestQuestionCheck(t *testing.T) {
	one := agent.Question{Question: "Which?", Options: []agent.QuestionOption{{Label: "A"}, {Label: "B"}}}
	many := one
	many.Multiple = true
	tests := map[string]struct {
		q      agent.Question
		a      agent.Answer
		wantOK bool
	}{
		"one option":             {one, agent.Answer{Options: []string{"A"}}, true},
		"typed text":             {one, agent.Answer{Text: "neither"}, true},
		"left unanswered":        {one, agent.Answer{}, true},
		"blank text":             {one, agent.Answer{Text: "  "}, true},
		"two options to one":     {one, agent.Answer{Options: []string{"A", "B"}}, false},
		"option and text to one": {one, agent.Answer{Options: []string{"A"}, Text: "and"}, true},
		"unknown option":         {one, agent.Answer{Options: []string{"C"}}, false},
		"several":                {many, agent.Answer{Options: []string{"A", "B"}, Text: "and more"}, true},
		"option twice":           {many, agent.Answer{Options: []string{"A", "A"}}, false},
		"free text question":     {agent.Question{Question: "Name?"}, agent.Answer{Text: "calc"}, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if err := tt.q.Check(tt.a); (err == nil) != tt.wantOK {
				t.Errorf("Check(%+v) = %v, want ok %v", tt.a, err, tt.wantOK)
			}
		})
	}
}

// TestAnswerString checks that an answer reads on one line: the labels
// picked, then the text typed, its spaces joined.
func TestAnswerString(t *testing.T) {
	for _, tt := range []struct {
		a    agent.Answer
		want string
	}{
		{agent.Answer{Options: []string{"SQLite"}}, "SQLite"},
		{agent.Answer{Options: []string{"go vet", "staticcheck"}, Text: " also\n gofmt "}, "go vet, staticcheck, also gofmt"},
		{agent.Answer{Text: "Redis"}, "Redis"},
		{agent.Answer{}, ""},
	} {
		if got := tt.a.String(); got != tt.want {
			t.Errorf("%+v.String() = %q, want %q", tt.a, got, tt.want)
		}
	}
}

// TestCheckAnswers checks that answers must answer each question, in order.
func TestCheckAnswers(t *testing.T) {
	qs := []agent.Question{
		{Question: "Which?", Options: []agent.QuestionOption{{Label: "A"}}},
		{Question: "Name?"},
	}
	if err := agent.CheckAnswers(qs, []agent.Answer{{Options: []string{"A"}}, {Text: "calc"}}); err != nil {
		t.Errorf("CheckAnswers = %v, want nil", err)
	}
	if err := agent.CheckAnswers(qs, []agent.Answer{{}, {Text: "calc"}}); err != nil {
		t.Errorf("CheckAnswers with the first left unanswered = %v, want nil", err)
	}
	if !(agent.Answer{Text: " "}).Unanswered() || (agent.Answer{Text: "calc"}).Unanswered() {
		t.Error("Unanswered tells a blank answer from a typed one wrongly")
	}
	if err := agent.CheckAnswers(qs, []agent.Answer{{Options: []string{"A"}}}); err == nil {
		t.Error("CheckAnswers with an answer missing = nil, want an error")
	}
	if err := agent.CheckAnswers(qs, []agent.Answer{{Text: "calc"}, {Options: []string{"A"}}}); err == nil {
		t.Error("CheckAnswers out of order = nil, want an error")
	}
}

// TestAskUser_NoAsker checks that a question finds no one to answer it in a
// context without an Asker, or with a nil one.
func TestAskUser_NoAsker(t *testing.T) {
	qs := []agent.Question{{Question: "Name?"}}
	if _, err := agent.AskUser(t.Context(), qs); !errors.Is(err, agent.ErrNoAsker) {
		t.Errorf("AskUser without an asker = %v, want ErrNoAsker", err)
	}
	ctx := agent.WithAsker(t.Context(), nil, agent.ToolCallRef{CallID: "call_1"})
	if _, err := agent.AskUser(ctx, qs); !errors.Is(err, agent.ErrNoAsker) {
		t.Errorf("AskUser with a nil asker = %v, want ErrNoAsker", err)
	}
}

// fakeAsker answers every question with its first option, and records the
// calls that asked.
type fakeAsker struct {
	calls []agent.ToolCallRef
}

func (f *fakeAsker) Ask(_ context.Context, call agent.ToolCallRef, qs []agent.Question) ([]agent.Answer, error) {
	f.calls = append(f.calls, call)
	answers := make([]agent.Answer, len(qs))
	for i, q := range qs {
		answers[i] = agent.Answer{Options: []string{q.Options[0].Label}}
	}
	return answers, nil
}

// TestAgent_AsksForEachCall checks that a tool asks through the agent's
// Asker for the call it runs, and that the metadata it returns ends up in the
// call's completed state.
func TestAgent_AsksForEachCall(t *testing.T) {
	responses := []agent.StreamResponse{
		agenttest.ToolCallResponse("call_1", "ask", `{}`),
		agenttest.TextResponse("done"),
	}
	gw := &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		r := responses[0]
		responses = responses[1:]
		return r, nil
	}}
	ask := agent.Tool{
		Name: "ask",
		Execute: func(ctx context.Context, _ map[string]any) (agent.ToolOutput, error) {
			answers, err := agent.AskUser(ctx, []agent.Question{{Question: "Which?", Options: []agent.QuestionOption{{Label: "A"}}}})
			if err != nil {
				return agent.ToolOutput{}, err
			}
			return agent.ToolOutput{Text: answers[0].Options[0], Metadata: map[string]any{"answers": answers}}, nil
		},
	}
	asker := &fakeAsker{}
	ag := &agent.Agent{
		Providers: agenttest.NewProviders(t, gw, "test"),
		Tools:     newTools(ask),
		Variant:   agent.Variant{Provider: "test", Model: "test-model"},
		Messages:  []agent.Message{agent.NewUserMessage("hi")},
		Asker:     asker,
	}

	turns, _, err := runAgent(t, t.Context(), ag)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(asker.calls) != 1 || asker.calls[0] != (agent.ToolCallRef{MessageID: turns[0].ID, CallID: "call_1"}) {
		t.Fatalf("asked for %+v, want call_1 of %s", asker.calls, turns[0].ID)
	}
	var state message.ToolStateCompleted
	for _, p := range turns[0].Parts {
		if tp, ok := p.(message.ToolPart); ok {
			state, _ = tp.State.(message.ToolStateCompleted)
		}
	}
	if state.Output != "A" || state.Metadata["answers"] == nil {
		t.Errorf("completed state = %+v, want output A with the answers as metadata", state)
	}
}

// TestToolsExecute_DropsMetadataOfFailedRun checks that a failed run's
// metadata, as its attachments, is dropped.
func TestToolsExecute_DropsMetadataOfFailedRun(t *testing.T) {
	tools := newTools(agent.Tool{
		Name: "fail",
		Execute: func(context.Context, map[string]any) (agent.ToolOutput, error) {
			return agent.ToolOutput{Text: "[exit 1]", IsError: true, Metadata: map[string]any{"k": "v"}}, nil
		},
	})
	if res := tools.Execute(t.Context(), agent.ToolCall{ID: "call_1", Name: "fail"}); res.Metadata != nil {
		t.Errorf("metadata = %v, want none for a failed run", res.Metadata)
	}
}
