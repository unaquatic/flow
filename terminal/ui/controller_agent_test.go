package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/agent/session"
	"github.com/unaquatic/flow/app"
)

// turnT0 is the time the runs of turn tests start at.
var turnT0 = time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local)

// at stamps an event d after turnT0.
func at(d time.Duration) app.EventBase { return app.EventBase{Timestamp: turnT0.Add(d)} }

// openPrompt opens prompt id d after turnT0.
func openPrompt(id message.ID, d time.Duration) app.Event {
	return app.EventMessageStarted{EventBase: at(d), Message: app.Message{ID: id, Role: message.RoleUser}}
}

// openReply opens reply id d after turnT0.
func openReply(id message.ID, d time.Duration) app.Event {
	return app.EventMessageStarted{EventBase: at(d), Message: app.Message{ID: id, Role: message.RoleAgent}}
}

// endReply ends reply id, whole and holding parts, d after turnT0.
func endReply(id message.ID, d time.Duration, parts ...message.ContentPart) app.Event {
	return app.EventMessageEnded{EventBase: at(d), Message: app.Message{ID: id, Role: message.RoleAgent, Parts: parts}}
}

// turnsEnded returns the EventTurnEnded events in out.
func turnsEnded(out []UIEvent) []EventTurnEnded {
	var ended []EventTurnEnded
	for _, ev := range out {
		if e, ok := ev.(EventTurnEnded); ok {
			ended = append(ended, e)
		}
	}
	return ended
}

// TestTurnWorked checks that a turn's time shows under its last reply once
// its run ends, or once a prompt in the same run opens the next turn, and
// that a turn that ends without a reply of its own shows none.
func TestTurnWorked(t *testing.T) {
	failed := &app.Error{Code: app.CodeModelNotFound, Message: "no model"}
	tests := []struct {
		name string
		// stopped marks the run as Service.Stop stopped it.
		stopped bool
		events  []app.Event
		want    []EventTurnEnded
	}{
		// The turn starts with its prompt, and ends with its run.
		{name: "prompt and replies", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", time.Second),
			openReply("a1", 2*time.Second),
			openReply("a2", 20*time.Second),
			app.EventAgentEnded{EventBase: at(43 * time.Second)},
		}, want: []EventTurnEnded{{MessageID: "a2", Worked: 42 * time.Second}}},
		// A run without a prompt, as /continue starts, is timed from its start.
		{name: "continue", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openReply("a1", time.Second),
			app.EventAgentEnded{EventBase: at(3 * time.Second)},
		}, want: []EventTurnEnded{{MessageID: "a1", Worked: 3 * time.Second}}},
		// Each prompt of a demo ends the turn before it.
		{name: "demo", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			openPrompt("u2", 5*time.Second),
			openReply("a2", 6*time.Second),
			app.EventAgentEnded{EventBase: at(12 * time.Second)},
		}, want: []EventTurnEnded{
			{MessageID: "a1", Worked: 5 * time.Second},
			{MessageID: "a2", Worked: 7 * time.Second},
		}},
		{name: "failed before the prompt", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			app.EventAgentEnded{EventBase: at(time.Second), Error: failed},
		}},
		{name: "failed before a reply", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			app.EventAgentEnded{EventBase: at(time.Second), Error: failed},
		}},
		// A run that fails before it adds a reply leaves the turn before it
		// as it was.
		{name: "failed after a turn", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			app.EventAgentEnded{EventBase: at(4 * time.Second)},
			app.EventAgentStarted{EventBase: at(time.Minute)},
			app.EventAgentEnded{EventBase: at(time.Minute + time.Second), Error: failed},
		}, want: []EventTurnEnded{{MessageID: "a1", Worked: 4 * time.Second}}},
		// A run that fails after a reply ends its turn as failed.
		{name: "failed after a reply", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			app.EventAgentEnded{EventBase: at(5 * time.Second), Error: failed},
		}, want: []EventTurnEnded{{MessageID: "a1", Worked: 5 * time.Second, Outcome: TurnFailed}}},
		// A run that is stopped ends its turn as interrupted.
		{name: "interrupted", stopped: true, events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			app.EventAgentEnded{EventBase: at(6 * time.Second)},
		}, want: []EventTurnEnded{{MessageID: "a1", Worked: 6 * time.Second, Outcome: TurnInterrupted}}},
		// A stop once the answer is whole cuts none of it short, only what
		// an extension adds to it.
		{name: "stopped after the answer", stopped: true, events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			endReply("a1", 5*time.Second, message.TextPart{Text: "Done."}),
			app.EventAgentEnded{EventBase: at(6 * time.Second)},
		}, want: []EventTurnEnded{{MessageID: "a1", Worked: 6 * time.Second}}},
		// A reply that called tools is no answer: another was to follow it.
		{name: "stopped after tool calls", stopped: true, events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			endReply("a1", 5*time.Second, message.TextPart{Text: "Looking."}, message.ToolPart{Name: "bash", State: message.ToolStateCompleted{}}),
			app.EventAgentEnded{EventBase: at(6 * time.Second)},
		}, want: []EventTurnEnded{{MessageID: "a1", Worked: 6 * time.Second, Outcome: TurnInterrupted}}},
		// An extension that fails to add to the answer fails no turn.
		{name: "extension failed", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			endReply("a1", 5*time.Second, message.TextPart{Text: "Done."}),
			app.EventExtensionFailed{EventBase: at(6 * time.Second), MessageID: "a1", Extension: "transform", Error: *failed},
			app.EventAgentEnded{EventBase: at(6 * time.Second)},
		}, want: []EventTurnEnded{{MessageID: "a1", Worked: 6 * time.Second}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Service{state: &UIState{Stopped: tt.stopped}}
			var got []EventTurnEnded
			for _, ev := range tt.events {
				got = append(got, turnsEnded(s.ApplyAgentEvent(ev))...)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("turns ended %+v, want %+v", got, tt.want)
			}
			// The transcript records each time, so a frame drawn from it
			// again shows the same.
			for _, e := range tt.want {
				i := slices.IndexFunc(s.state.Messages, func(m ChatMessage) bool { return m.ID == e.MessageID })
				if i < 0 {
					t.Fatalf("no reply %s in the transcript", e.MessageID)
				}
				if m := s.state.Messages[i]; m.Worked != e.Worked || m.Outcome != e.Outcome || !m.EndsTurn {
					t.Errorf("reply %s records worked %v %v, ends turn %v, want %v %v ending it", e.MessageID, m.Worked, m.Outcome, m.EndsTurn, e.Worked, e.Outcome)
				}
			}
		})
	}
}

// TestTurnFailedError checks where the error a run ends with shows: in the
// reply that ends its turn, after its parts and so above the footer that
// names the turn as failed, with the indicator hidden, or, when the run
// added no reply to show it in, in the indicator.
func TestTurnFailedError(t *testing.T) {
	failed := &app.Error{Code: app.CodeProviderError, Message: "provider-a response error (400)",
		Provider: "provider-a", Status: 400, Body: `{"error":"bad request"}`}
	tests := []struct {
		name   string
		events []app.Event
		// reply is the reply that shows the error, or "" for the indicator.
		reply message.ID
	}{
		{name: "after a reply", reply: "a1", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			openReply("a1", time.Second),
			app.EventAgentEnded{EventBase: at(112 * time.Second), Error: failed},
		}},
		{name: "before a reply", events: []app.Event{
			app.EventAgentStarted{EventBase: at(0)},
			openPrompt("u1", 0),
			app.EventAgentEnded{EventBase: at(time.Second), Error: failed},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Service{state: &UIState{}}
			var out []UIEvent
			for _, ev := range tt.events {
				out = s.ApplyAgentEvent(ev)
			}
			var updated *ChatMessage
			var shown *EventIndicatorShow
			hidden := false
			for _, ev := range out {
				switch e := ev.(type) {
				case EventMessageUpdated:
					updated = &e.Msg
				case EventIndicatorShow:
					shown = &e
				case EventIndicatorHide:
					hidden = true
				}
			}
			if tt.reply == "" {
				if updated != nil {
					t.Errorf("the run's end updated reply %s, want none", updated.ID)
				}
				if want := ErrorIndicator(*failed); shown == nil || *shown != want {
					t.Errorf("indicator = %+v, want %+v", shown, want)
				}
				return
			}
			if shown != nil || !hidden {
				t.Errorf("indicator shows %+v (hidden %v), want it hidden", shown, hidden)
			}
			if updated == nil || updated.ID != tt.reply {
				t.Fatalf("the run's end updated %+v, want reply %s", updated, tt.reply)
			}
			parts := updated.ShownParts()
			if len(parts) == 0 || parts[len(parts)-1] != (ErrorPart{Err: *failed}) {
				t.Errorf("reply %s shows %+v, want its error last", tt.reply, parts)
			}
			// The transcript records the error, so a rebuild shows it again.
			if m := s.state.Messages[len(s.state.Messages)-1]; m.Error == nil || *m.Error != *failed {
				t.Errorf("reply %s records error %+v, want %+v", tt.reply, m.Error, failed)
			}
		})
	}
}

// TestExtensionFailedError checks that the error of an extension that failed
// to add to an answer shows last in the answer, under the extension's name,
// is recorded there for a rebuild once the run ends, and pauses no queue.
func TestExtensionFailedError(t *testing.T) {
	failed := app.Error{Code: app.CodeProviderError, Message: "provider-a response error (529)"}
	s := &Service{state: &UIState{}}
	var out []UIEvent
	for _, ev := range []app.Event{
		app.EventAgentStarted{EventBase: at(0)},
		openPrompt("u1", 0),
		openReply("a1", time.Second),
		endReply("a1", 5*time.Second, message.TextPart{Text: "Done."}),
		app.EventExtensionFailed{EventBase: at(6 * time.Second), MessageID: "a1", Extension: "transform", Error: failed},
		app.EventAgentEnded{EventBase: at(6 * time.Second)},
	} {
		out = append(out, s.ApplyAgentEvent(ev)...)
	}
	want := ErrorPart{Err: failed, From: "transform"}
	updates := 0
	for _, ev := range out {
		if e, ok := ev.(EventMessageUpdated); ok && e.Msg.Error != nil {
			updates++
			if parts := e.Msg.ShownParts(); parts[len(parts)-1] != want {
				t.Errorf("answer shows %+v, want the extension's error last", parts)
			}
		}
	}
	if updates != 2 {
		t.Errorf("%d updates show the error, want the failure's and the turn's end", updates)
	}
	if m, _ := s.LastMessage(); m.Error == nil || *m.Error != failed || m.ErrorFrom != "transform" {
		t.Errorf("answer records %+v from %q, want the error of transform", m.Error, m.ErrorFrom)
	}
	if s.state.QueuePaused {
		t.Error("the queue is paused, want it to go on")
	}
}

// TestTurnWorkedSessionSet checks that a run whose start came before its
// session was made active, as one still ending in a session the terminal
// opens, shows no time.
func TestTurnWorkedSessionSet(t *testing.T) {
	s := &Service{state: &UIState{}}
	s.SetSession(&session.Session{ID: "s1"})
	base := func(d time.Duration) app.EventBase {
		b := at(d)
		b.SessionID = "s1"
		return b
	}
	s.ApplyAgentEvent(app.EventAgentStarted{EventBase: base(0)})
	s.ApplyAgentEvent(app.EventMessageStarted{EventBase: base(time.Second),
		Message: app.Message{ID: "a1", Role: message.RoleAgent}})

	s.SetSession(&session.Session{ID: "s1"})
	if ended := turnsEnded(s.ApplyAgentEvent(app.EventAgentEnded{EventBase: base(5 * time.Second)})); len(ended) != 0 {
		t.Errorf("turns ended %+v, want none", ended)
	}
}

// TestReplyWindow checks that a reply that ends with usage carries the prompt
// window of its model, as the catalog lists it, to its footer, both as it
// ends and once loaded, and that a reply without usage, or of a model the
// catalog lacks, carries none.
func TestReplyWindow(t *testing.T) {
	s, a := newTestService(t)
	want := offeringOf(t, a, "provider-a/lab-a/model-c").Limit.PromptWindow()
	usage := message.Usage{InputTokens: 1_000, OutputTokens: 100}

	reply := message.Content{ID: "a1", Role: message.RoleAgent, Provider: providerA, Model: "lab-a/model-c"}
	s.ApplyAgentEvent(app.EventMessageStarted{Message: app.Message{Content: reply}})
	reply.Parts = []message.ContentPart{message.UsagePart{ID: "a1-usage", Usage: usage}}
	var shown []int
	for _, ev := range s.ApplyAgentEvent(app.EventMessageEnded{Message: app.Message{Content: reply}}) {
		if e, ok := ev.(EventMessageUpdated); ok {
			shown = append(shown, e.Msg.Window)
		}
	}
	if !slices.Equal(shown, []int{want}) || s.state.Messages[0].Window != want {
		t.Errorf("ended reply shows windows %v and records %d, want %d", shown, s.state.Messages[0].Window, want)
	}

	loaded := []ChatMessage{
		{ID: "a1", Role: message.RoleAgent, Provider: providerA, Model: "lab-a/model-c", Usage: usage},
		{ID: "a2", Role: message.RoleAgent, Provider: providerA, Model: "lab-a/model-c"},
		{ID: "a3", Role: message.RoleAgent, Provider: "provider", Model: "model", Usage: usage},
	}
	s.AssignWindows(loaded)
	for i, w := range []int{want, 0, 0} {
		if loaded[i].Window != w {
			t.Errorf("loaded %s window = %d, want %d", loaded[i].ID, loaded[i].Window, w)
		}
	}
}

func TestAssignWorked(t *testing.T) {
	msg := func(id message.ID, role message.Role, d time.Duration) ChatMessage {
		return ChatMessage{ID: id, Role: role, CreatedAt: turnT0.Add(d)}
	}
	msgs := []ChatMessage{
		msg("u1", message.RoleUser, 0),
		msg("a1", message.RoleAgent, 3*time.Second),
		msg("a2", message.RoleAgent, 42*time.Second),
		// A prompt whose run failed before a reply, and the prompt sent
		// after it, which opens the turn.
		msg("u2", message.RoleUser, time.Minute),
		msg("u3", message.RoleUser, 2*time.Minute),
		msg("a3", message.RoleAgent, 2*time.Minute+5*time.Second),
		// A reply without a creation time records nothing.
		msg("u4", message.RoleUser, 3*time.Minute),
		{ID: "a4", Role: message.RoleAgent},
	}
	AssignWorked(msgs)

	// Each turn finishes when its last reply was stored.
	want := map[message.ID]time.Duration{
		"a2": 42 * time.Second,
		"a3": 5 * time.Second,
	}
	for _, m := range msgs {
		if m.Worked != want[m.ID] {
			t.Errorf("%s worked %v, want %v", m.ID, m.Worked, want[m.ID])
		}
	}
}

// TestOpenSessionTimesTurns checks that a stored session's turns are timed
// from when their prompt and last reply were stored.
func TestOpenSessionTimesTurns(t *testing.T) {
	s, a := newTestService(t)
	id := storePrompts(t, a, "Run the tests", "commit it")
	if err := s.OpenSession(id); err != nil {
		t.Fatal(err)
	}
	if len(s.state.Messages) != 4 {
		t.Fatalf("got %d messages, want 4", len(s.state.Messages))
	}
	for turn := range slices.Chunk(s.state.Messages, 2) {
		prompt, reply := turn[0], turn[1]
		if prompt.CreatedAt.IsZero() || reply.CreatedAt.IsZero() {
			t.Fatalf("turn %s, %s has no creation times", prompt.ID, reply.ID)
		}
		if want := reply.CreatedAt.Sub(prompt.CreatedAt); reply.Worked != want {
			t.Errorf("reply %s worked = %v, want %v", reply.ID, reply.Worked, want)
		}
	}
}
