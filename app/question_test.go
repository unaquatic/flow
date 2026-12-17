package app

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/agenttest"
	"github.com/unaquatic/flow/agent/message"
)

// testQuestions are the questions the ask tool of askingApp asks.
var testQuestions = []agent.Question{
	{Question: "Which database should the cache use?", Header: "Cache DB", Options: []agent.QuestionOption{{Label: "SQLite"}, {Label: "In memory"}}},
	{Question: "Which checks should run?", Header: "Checks", Options: []agent.QuestionOption{{Label: "vet"}, {Label: "test"}}, Multiple: true},
}

// askResult is what the ask tool's call got: answers, or an error.
type askResult struct {
	answers []agent.Answer
	err     error
}

// askingApp returns an app whose model calls the ask tool once, which asks
// testQuestions, and then replies "done", and the channel that tells what
// the call got.
func askingApp(t *testing.T) (*App, <-chan askResult) {
	t.Helper()
	a, _ := newActorTestApp(t, "unused")
	calls := 0
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		calls++
		if calls == 1 {
			return agenttest.ToolCallResponse("call_ask", "ask", `{}`), nil
		}
		return agenttest.TextResponse("done"), nil
	}})
	got := make(chan askResult, 1)
	a.tools = newTools(agent.Tool{
		Name: "ask",
		Execute: func(ctx context.Context, _ map[string]any) (agent.ToolOutput, error) {
			answers, err := agent.AskUser(ctx, testQuestions)
			got <- askResult{answers, err}
			if err != nil {
				return agent.ToolOutput{}, err
			}
			return agent.ToolOutput{Text: "answered"}, nil
		},
	})
	return a, got
}

// waitForEvent reads events until one of type E, which it returns with the
// events read before it, or fails the test after a while.
func waitForEvent[E Event](t *testing.T, events <-chan Event) (E, []Event) {
	t.Helper()
	var seen []Event
	for {
		select {
		case ev := <-events:
			if e, ok := ev.(E); ok {
				return e, seen
			}
			seen = append(seen, ev)
		case <-time.After(5 * time.Second):
			var zero E
			t.Fatalf("timed out waiting for %T; got %v", zero, eventTypes(seen))
			return zero, nil
		}
	}
}

// receive returns what the ask tool's call got, or fails the test after a
// while.
func receive(t *testing.T, got <-chan askResult) askResult {
	t.Helper()
	select {
	case r := <-got:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the question to end")
		return askResult{}
	}
}

// TestQuestion_Answered checks that a tool call's questions wait for a
// client, which reads them, and whose answers, once they fit the questions,
// the call gets, with the events that start and end the request between the
// call's running and its end.
func TestQuestion_Answered(t *testing.T) {
	a, got := askingApp(t)
	const id = "ses_ask"
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "add a cache"})

	started, before := waitForEvent[EventQuestionStarted](t, events)
	req := started.Request
	if !strings.HasPrefix(req.ID, QuestionRequestIDPrefix) || req.CallID != "call_ask" || req.MessageID == "" || !reflect.DeepEqual(req.Questions, testQuestions) {
		t.Fatalf("request = %+v, want the call's questions", req)
	}
	if !runningCall(before, "call_ask") {
		t.Errorf("events before the question = %v, want the call running", eventTypes(before))
	}
	if list := a.Session(id).Questions(); len(list) != 1 || list[0].ID != req.ID {
		t.Errorf("Questions() = %+v, want the request", list)
	}
	if list := a.Session("ses_other").Questions(); len(list) != 0 {
		t.Errorf("Questions() of another session = %+v, want none", list)
	}

	if err := a.Session(id).Answer(req.ID, []agent.Answer{{Options: []string{"Redis"}}, {Text: "lint"}}); !errors.Is(err, ErrInvalidAnswer) {
		t.Errorf("Answer with an unknown option = %v, want ErrInvalidAnswer", err)
	}
	if err := a.Session("ses_other").Answer(req.ID, nil); !errors.Is(err, ErrNoQuestion) {
		t.Errorf("Answer of another session = %v, want ErrNoQuestion", err)
	}
	answers := []agent.Answer{{Options: []string{"SQLite"}}, {Options: []string{"vet", "test"}, Text: "and lint"}}
	if err := a.Session(id).Answer(req.ID, answers); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if r := receive(t, got); r.err != nil || !reflect.DeepEqual(r.answers, answers) {
		t.Errorf("call got %+v, want the answers", r)
	}

	ended, _ := waitForEvent[EventQuestionEnded](t, events)
	if ended.RequestID != req.ID || ended.Outcome != QuestionAnswered || !reflect.DeepEqual(ended.Answers, answers) || ended.SessionID != id {
		t.Errorf("ended = %+v, want answered with the answers", ended)
	}
	rest := collectUntilIdle(t, events)
	if !endedCall(rest, "call_ask") {
		t.Errorf("events after the question = %v, want the call ended", eventTypes(rest))
	}
	if list := a.Session(id).Questions(); len(list) != 0 {
		t.Errorf("Questions() after the answer = %+v, want none", list)
	}
	if err := a.Session(id).Answer(req.ID, answers); !errors.Is(err, ErrNoQuestion) {
		t.Errorf("second Answer = %v, want ErrNoQuestion", err)
	}
}

// TestQuestion_Dismissed checks that a dismissed request ends the call with
// agent.ErrDismissed, and the request as dismissed.
func TestQuestion_Dismissed(t *testing.T) {
	a, got := askingApp(t)
	const id = "ses_dismiss"
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "add a cache"})

	started, _ := waitForEvent[EventQuestionStarted](t, events)
	if err := a.Session(id).Dismiss("que_missing"); !errors.Is(err, ErrNoQuestion) {
		t.Errorf("Dismiss of no request = %v, want ErrNoQuestion", err)
	}
	if err := a.Session(id).Dismiss(started.Request.ID); err != nil {
		t.Fatalf("Dismiss: %v", err)
	}
	if r := receive(t, got); !errors.Is(r.err, agent.ErrDismissed) {
		t.Errorf("call got %+v, want ErrDismissed", r)
	}
	if ended, _ := waitForEvent[EventQuestionEnded](t, events); ended.Outcome != QuestionDismissed || ended.Answers != nil {
		t.Errorf("ended = %+v, want dismissed", ended)
	}
	collectUntilIdle(t, events)
}

// TestQuestion_Stopped checks that stopping the run ends its request as
// stopped, which no client can answer then.
func TestQuestion_Stopped(t *testing.T) {
	a, got := askingApp(t)
	const id = "ses_stop_ask"
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "add a cache"})

	started, _ := waitForEvent[EventQuestionStarted](t, events)
	a.Session(id).Stop()
	if r := receive(t, got); !errors.Is(r.err, context.Canceled) {
		t.Errorf("call got %+v, want it cancelled", r)
	}
	if ended, _ := waitForEvent[EventQuestionEnded](t, events); ended.Outcome != QuestionStopped {
		t.Errorf("ended = %+v, want stopped", ended)
	}
	collectUntilIdle(t, events)
	if err := a.Session(id).Answer(started.Request.ID, []agent.Answer{{Text: "x"}, {Text: "y"}}); !errors.Is(err, ErrNoQuestion) {
		t.Errorf("Answer after the stop = %v, want ErrNoQuestion", err)
	}
}

// TestQuestion_NoQuestions checks that an app made with NoQuestions fails a
// call's questions at once, as no one would answer them.
func TestQuestion_NoQuestions(t *testing.T) {
	a, got := askingApp(t)
	a.noQuestions = true
	events := a.Subscribe(t.Context())
	send(t, a, "ses_print", SendInput{Text: "add a cache"})

	if r := receive(t, got); !errors.Is(r.err, agent.ErrNoAsker) {
		t.Errorf("call got %+v, want ErrNoAsker", r)
	}
	for _, ev := range collectUntilIdle(t, events) {
		if _, ok := ev.(EventQuestionStarted); ok {
			t.Error("the run published a question")
		}
	}
}

// TestQuestion_Stream checks that a streamed run yields its question events,
// and goes on once another client answers.
func TestQuestion_Stream(t *testing.T) {
	a, got := askingApp(t)
	s := a.Session("ses_stream_ask")
	var types []EventType
	for ev, err := range s.Stream(SendInput{Text: "add a cache"}) {
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		types = append(types, ev.EventType())
		if e, ok := ev.(EventQuestionStarted); ok {
			go func() {
				if err := a.Session(s.ID()).Answer(e.Request.ID, []agent.Answer{{Options: []string{"In memory"}}, {Options: []string{"vet"}}}); err != nil {
					t.Errorf("Answer: %v", err)
				}
			}()
		}
	}
	if r := receive(t, got); r.err != nil {
		t.Errorf("call got %+v, want answers", r)
	}
	started := slices.Index(types, TypeQuestionStarted)
	ended := slices.Index(types, TypeQuestionEnded)
	if started < 0 || ended < started || types[len(types)-1] != TypeAgentEnded {
		t.Errorf("streamed %v, want the question's start and end, and the run's end last", types)
	}
}

// runningCall reports whether events turned tool call callID running.
func runningCall(events []Event, callID string) bool {
	return slices.ContainsFunc(eventsOfType[EventPartUpdated](events), func(e EventPartUpdated) bool {
		tp, ok := e.Part.(message.ToolPart)
		_, running := tp.State.(message.ToolStateRunning)
		return ok && running && tp.CallID == callID
	})
}

// endedCall reports whether events ended tool call callID.
func endedCall(events []Event, callID string) bool {
	return slices.ContainsFunc(eventsOfType[EventPartEnded](events), func(e EventPartEnded) bool {
		tp, ok := e.Part.(message.ToolPart)
		return ok && tp.CallID == callID
	})
}
