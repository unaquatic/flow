package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/agenttest"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension"
)

// adder is an extension.AnswerHook that runs add on each answer, and records
// the answers.
type adder struct {
	add     func(ctx context.Context, a extension.Answer) (message.ContentPart, error)
	answers []extension.Answer
}

func (*adder) Name() string { return "adder" }

func (h *adder) OnAnswer(ctx context.Context, a extension.Answer) (message.ContentPart, error) {
	h.answers = append(h.answers, a)
	return h.add(ctx, a)
}

// adds returns an adder of a text part that says text.
func adds(text string) *adder {
	return &adder{add: func(context.Context, extension.Answer) (message.ContentPart, error) {
		return message.TextPart{ID: message.NewPartID(), Text: text}, nil
	}}
}

// lastReply returns the last message that Messages gives of session id.
func lastReply(t *testing.T, a *App, id message.SessionID) Message {
	t.Helper()
	msgs, err := a.Session(id).Messages()
	if err != nil || len(msgs) == 0 {
		t.Fatalf("messages of %s = %+v, %v", id, msgs, err)
	}
	return msgs[len(msgs)-1]
}

// TestAnswerHook checks that a hook is asked once the final answer is stored,
// with the parts its turn hooks added, that each part it returns arrives
// between the answer's end and the run's, shows after the answer's own in
// Messages and Message, and that the stored answer, and so the next request,
// is left as it was.
func TestAnswerHook(t *testing.T) {
	a, gw := newActorTestApp(t, "Fixed it.")
	const id = "ses_answer"
	hook := adds("It works.")
	add := hook.add
	hook.add = func(ctx context.Context, ans extension.Answer) (message.ContentPart, error) {
		stored, err := a.Sessions().Message(t.Context(), id, ans.MessageID)
		if err != nil || message.PartsText(stored.Parts) != "Fixed it.\n\nTurn noted." {
			t.Errorf("stored answer as the hook runs = %+v, %v; want it whole, with what the turn hook added", stored, err)
		}
		return add(ctx, ans)
	}
	a.extensions = []extension.Extension{hook, noter{}}

	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "fix it"})
	got := collectUntilIdle(t, events)

	if len(hook.answers) != 1 {
		t.Fatalf("hook was asked %d times, want once", len(hook.answers))
	}
	reply := lastReply(t, a, id)
	if ans := hook.answers[0]; ans.SessionID != id || ans.MessageID != reply.ID || ans.Model != variantOf(reply.Content) || ans.Text != "Fixed it.\n\nTurn noted." {
		t.Errorf("answer = %+v, want the reply %s", ans, reply.ID)
	}
	if text := message.PartsText(reply.Parts); text != "Fixed it.\n\nTurn noted.\n\nIt works." {
		t.Errorf("answer reads %q, want the part the hook added last", text)
	}
	if one, err := a.Session(id).Message(reply.ID); err != nil || len(one.Parts) != len(reply.Parts) {
		t.Errorf("Message = %+v, %v; want the parts Messages gives", one, err)
	}
	if types := eventTypes(got); len(types) < 4 || !slices.Equal(types[len(types)-4:], []EventType{TypeMessageEnded, TypePartStarted, TypePartEnded, TypeAgentEnded}) {
		t.Errorf("events end %v, want the added part between the answer's end and the run's", types)
	}

	send(t, a, id, SendInput{Text: "commit it"})
	collectUntilIdle(t, events)
	sent := gw.StreamCalls[len(gw.StreamCalls)-1]
	if text := message.PartsText(sent[2].Content); text != "Fixed it.\n\nTurn noted." {
		t.Errorf("next request sends the answer as %q, want it without the added part", text)
	}
}

// TestAnswerHook_AsksForFinalAnswersAlone checks that a run asks a hook once
// for all its turns, about the last, and not at all when it fails or answers
// with no text.
func TestAnswerHook_AsksForFinalAnswersAlone(t *testing.T) {
	stream := func(parts ...agent.StreamPart) func() (agent.StreamResponse, error) {
		return func() (agent.StreamResponse, error) { return agenttest.Stream(parts...), nil }
	}
	stop := agent.Stop{Reason: agent.StopEndTurn}
	tests := []struct {
		name  string
		turns []func() (agent.StreamResponse, error)
		want  []string
	}{
		{name: "tool calls first", turns: []func() (agent.StreamResponse, error){
			func() (agent.StreamResponse, error) { return agenttest.ToolCallResponse("c1", "missing", `{}`), nil },
			stream(agent.TextDelta{Text: "Done."}, stop),
		}, want: []string{"Done."}},
		{name: "no text", turns: []func() (agent.StreamResponse, error){stream(agent.ReasoningDelta{Text: "hm"}, stop)}},
		{name: "failed", turns: []func() (agent.StreamResponse, error){
			func() (agent.StreamResponse, error) { return nil, errors.New("down") },
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, gw := newActorTestApp(t, "")
			hook, turn := adds("added"), 0
			a.extensions = []extension.Extension{hook}
			gw.StreamFunc = func() (agent.StreamResponse, error) {
				turn++
				return tt.turns[turn-1]()
			}
			events := a.Subscribe(t.Context())
			send(t, a, "ses_final", SendInput{Text: "go"})
			collectUntilIdle(t, events)
			var texts []string
			for _, ans := range hook.answers {
				texts = append(texts, ans.Text)
			}
			if !slices.Equal(texts, tt.want) {
				t.Errorf("hook was asked about %q, want %q", texts, tt.want)
			}
		})
	}
}

// TestAnswerHook_Fails checks that a hook that fails is reported about the
// answer, leaves the answer and the run as they are, and does not keep the
// next hook from adding to it.
func TestAnswerHook_Fails(t *testing.T) {
	a, _ := newActorTestApp(t, "Fixed it.")
	bad := &adder{add: func(context.Context, extension.Answer) (message.ContentPart, error) {
		return nil, &agent.ResponseError{Provider: "provider-a", StatusCode: 529}
	}}
	a.extensions = []extension.Extension{bad, adds("It works.")}
	events := a.Subscribe(t.Context())
	send(t, a, "ses_fails", SendInput{Text: "fix it"})
	got := collectUntilIdle(t, events)

	reply := lastReply(t, a, "ses_fails")
	failed := eventsOfType[EventExtensionFailed](got)
	if len(failed) != 1 || failed[0].MessageID != reply.ID || failed[0].Extension != "adder" || failed[0].Error.Status != 529 {
		t.Errorf("failures = %+v, want the first hook's, about the answer", failed)
	}
	if ended := eventsOfType[EventAgentEnded](got); len(ended) != 1 || ended[0].Error != nil {
		t.Errorf("run ended %+v, want no error", ended)
	}
	if text := message.PartsText(reply.Parts); text != "Fixed it.\n\nIt works." {
		t.Errorf("answer reads %q, want it with the second hook's part", text)
	}
}

// TestAnswerHook_Stopped checks that stopping the run ends a hook that takes
// its time, that the answer stays stored without it, that neither a failure
// nor a part is published, and that no other hook is asked.
func TestAnswerHook_Stopped(t *testing.T) {
	a, _ := newActorTestApp(t, "Fixed it.")
	const id = "ses_stopped"
	slow := &adder{add: func(ctx context.Context, _ extension.Answer) (message.ContentPart, error) {
		a.Session(id).Stop()
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	next := adds("never")
	a.extensions = []extension.Extension{slow, next}
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "fix it"})
	got := collectUntilIdle(t, events)

	if failed := eventsOfType[EventExtensionFailed](got); len(failed) != 0 || len(next.answers) != 0 {
		t.Errorf("failures = %+v, next hook asked %d times; want neither after a stop", failed, len(next.answers))
	}
	ends := agentEnds(got)
	if len(ends) != 1 || ends[0].Stopped || ends[0].Error != nil {
		t.Errorf("answer ended %+v, want it whole", ends)
	}
	if text := message.PartsText(lastReply(t, a, id).Parts); text != "Fixed it." {
		t.Errorf("answer reads %q, want it as the model wrote it", text)
	}
}

// asks returns an adder named adder of what a model replies about the answer,
// asked with system answerSystem.
func asks() *adder {
	return &adder{add: func(ctx context.Context, a extension.Answer) (message.ContentPart, error) {
		resp, err := a.Reply(ctx, "", answerSystem)
		if err != nil {
			return nil, err
		}
		return message.TextPart{ID: message.NewPartID(), Text: resp.Message.TextContent()}, nil
	}}
}

// answerSystem is the system message the hook of asks asks with.
const answerSystem = "shorten this"

// setRetryDelay makes a wait d before it sends a failed request again.
func setRetryDelay(t *testing.T, a *App, d time.Duration) {
	t.Helper()
	settings := fmt.Sprintf(`{"default_provider":"mock","default_model":"test-model","agent":{"retry_delay":%q}}`, d)
	if err := os.WriteFile(filepath.Join(a.config.Dir, config.FileName), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAnswerReply checks what the Reply of an answer sends and stores: a
// request of the hook's system message, an empty tool set and the answer
// alone, sent again after a transient error; stored whole before it is sent,
// as a chain of its own under the hook's name, linked to no message of the
// conversation, with the reply, its model and its usage below it; apart from
// the part the hook adds below the answer.
func TestAnswerReply(t *testing.T) {
	a, gw := newActorTestApp(t, "")
	setRetryDelay(t, a, time.Millisecond)
	const id = "ses_reply"
	a.extensions = []extension.Extension{asks()}
	calls := 0
	gw.StreamFunc = func() (agent.StreamResponse, error) {
		calls++
		switch calls {
		case 1:
			return agenttest.TextResponse("Fixed the check."), nil
		case 2:
			if n := len(chains(t, a, id, "adder")); n != 1 {
				t.Errorf("session holds %d requests as the first is sent, want it stored already", n)
			}
			return nil, &agent.ResponseError{Provider: "mock", StatusCode: 529}
		}
		return agenttest.Stream(agent.TextDelta{Text: "Fixed."}, agent.Usage{InputTokens: 20, OutputTokens: 2}, agent.Stop{Reason: agent.StopEndTurn}), nil
	}
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "fix it"})
	collectUntilIdle(t, events)

	reply := lastReply(t, a, id)
	if text := message.PartsText(reply.Parts); text != "Fixed the check.\n\nFixed." || calls != 3 {
		t.Fatalf("answer reads %q after %d requests, want the reply added once the failed request is sent again", text, calls)
	}
	stored := chains(t, a, id, "adder")
	if len(stored) != 1 {
		t.Fatalf("session holds %d requests of the hook, want one, sent twice", len(stored))
	}
	chain := stored[0]
	if got, want := roles(chain), []message.Role{message.RoleSystem, message.RoleUser, message.RoleAgent}; !slices.Equal(got, want) {
		t.Fatalf("request stored as %v, want %v", got, want)
	}
	if chain[0].ParentID != nil {
		t.Errorf("request hangs below %s, want a root of its own", *chain[0].ParentID)
	}
	for i, m := range gw.StreamCalls[2] {
		if !reflect.DeepEqual(m.Content, chain[i].Parts) || m.Role != chain[i].Role {
			t.Errorf("sent %+v, stored %+v; want them the same", m, chain[i])
		}
	}
	if got, want := texts(gw.StreamCalls[2]), []string{Section(InstructionsTag, answerSystem), "Fixed the check."}; !slices.Equal(got, want) || len(gw.StreamTools[2]) != 0 {
		t.Errorf("sent %q with %d tools, want %q with none", got, len(gw.StreamTools[2]), want)
	}
	if want := []bool{false, true, true}; !slices.Equal(gw.StreamOnce, want) {
		t.Errorf("requests marked Once = %v, want the hook's alone, %v", gw.StreamOnce, want)
	}
	if u := chain[2].Usage(); u.InputTokens != 20 || u.OutputTokens != 2 || variantOf(chain[2]) != variantOf(reply.Content) {
		t.Errorf("reply stored with usage %+v of %s, want what the provider reported, of the answer's model", u, variantOf(chain[2]))
	}
	if added, err := a.Sessions().ForkChildren(t.Context(), id, reply.ID, message.TypeAddition); err != nil || len(added) != 1 {
		t.Errorf("additions below the answer = %d, %v; want the hook's part", len(added), err)
	}
}

// TestReply_KeepsUnansweredRequests checks that a request that fails, and one
// a stop cuts short, stay stored, with no reply below them, for an answer
// and for a titling alike.
func TestReply_KeepsUnansweredRequests(t *testing.T) {
	denied := &agent.ResponseError{Provider: "mock", StatusCode: 401}
	for _, tt := range []struct {
		name string
		ext  extension.Extension
		typ  message.Type
		stop bool
	}{
		{name: "answer failed", ext: asks(), typ: "adder"},
		{name: "answer stopped", ext: asks(), typ: "adder", stop: true},
		{name: "titling failed", ext: &titler{name: "replying"}, typ: message.TypeTitling},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, gw := newActorTestApp(t, "")
			const id = "ses_unanswered"
			a.extensions = []extension.Extension{tt.ext}
			var mu sync.Mutex
			gw.StreamFunc = func() (agent.StreamResponse, error) {
				mu.Lock()
				defer mu.Unlock()
				// The run's own request is the one that no fork is stored for.
				if len(chains(t, a, id, tt.typ)) == 0 {
					return agenttest.TextResponse("Done."), nil
				}
				if tt.stop {
					a.Session(id).Stop()
					return nil, context.Canceled
				}
				return nil, denied
			}
			if tt.typ == message.TypeTitling {
				// The titling asks beside the run, in either order, so both
				// fail.
				gw.StreamFunc = func() (agent.StreamResponse, error) { return nil, denied }
			}
			events := a.Subscribe(t.Context())
			sendAndSettle(t, a, events, id, SendInput{Text: "go"})
			stored := chains(t, a, id, tt.typ)
			if len(stored) != 1 || !slices.Equal(roles(stored[0]), []message.Role{message.RoleSystem, message.RoleUser}) {
				t.Errorf("stored %+v, want the request with no reply", stored)
			}
		})
	}
}

// unstorable is an adder whose name is no type that a message can be stored
// with, so that none of its requests can be.
type unstorable struct{ *adder }

func (unstorable) Name() string { return "Not-A-Type" }

// TestReply_SendsNoUnstoredRequest checks that a request that cannot be
// stored is not sent, and fails: for an answer's hook, as a failure told
// about the answer, which stays as it was; and for a titling, whose session
// is gone.
func TestReply_SendsNoUnstoredRequest(t *testing.T) {
	a, gw := newActorTestApp(t, "Fixed it.")
	const id = "ses_unstored"
	a.extensions = []extension.Extension{unstorable{asks()}}
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "fix it"})
	got := collectUntilIdle(t, events)
	if len(gw.StreamCalls) != 1 {
		t.Errorf("%d requests were sent, want the prompt's alone", len(gw.StreamCalls))
	}
	if failed := eventsOfType[EventExtensionFailed](got); len(failed) != 1 || !strings.Contains(failed[0].Error.Message, "not sent") {
		t.Errorf("failures = %+v, want one that tells the request was not sent", failed)
	}
	if text := message.PartsText(lastReply(t, a, id).Parts); text != "Fixed it." {
		t.Errorf("answer reads %q, want it as the model wrote it", text)
	}

	reply := a.Session("ses_gone").reply(message.TypeTitling, "mock/test-model", "hi", sendOnce)
	if resp, err := reply(t.Context(), "", titleSystem); resp != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("titling a session not stored = %+v, %v; want fs.ErrNotExist", resp, err)
	}
	if len(gw.StreamCalls) != 1 {
		t.Errorf("%d requests were sent, want none for the session not stored", len(gw.StreamCalls))
	}
}
