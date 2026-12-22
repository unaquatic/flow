package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/unaquatic/catalog/gateway"
	"github.com/unaquatic/catalog/gateway/gatewaytest"
	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/agenttest"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension"
	"github.com/unaquatic/flow/extension/snapshot"
	"github.com/unaquatic/flow/internal/catalog"
	"github.com/unaquatic/flow/internal/flock"
	"github.com/unaquatic/flow/internal/pubsub"
)

// newTools returns Tools holding tools.
func newTools(tools ...agent.Tool) *agent.Tools {
	s := agent.NewTools()
	for _, t := range tools {
		s.Register(t)
	}
	return s
}

// eventsOfType returns events with concrete type E.
func eventsOfType[E Event](events []Event) []E {
	var out []E
	for _, ev := range events {
		if typed, ok := ev.(E); ok {
			out = append(out, typed)
		}
	}
	return out
}

// testInstructions is the AGENTS.md of the user of newActorTestApp's app.
const testInstructions = "Be brief."

// testSystemText returns the system prompt of a new session of a, an app of
// newActorTestApp, whose user's AGENTS.md holds testInstructions and whose
// configuration's agent.instructions is extra.
func testSystemText(a *App, extra string) string {
	return SystemInstruction(DefaultSystemPrompt, []Instruction{{Path: filepath.Join(a.config.Dir, InstructionsFile), Text: testInstructions}}, extra)
}

// newActorTestApp returns an isolated app with a stubbed text stream, whose
// user's AGENTS.md holds testInstructions.
func newActorTestApp(t *testing.T, streamText string) (*App, *agenttest.Gateway) {
	t.Helper()
	db, project := openTestDatabase(t, t.TempDir())
	gw := &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		return agenttest.TextResponse(streamText), nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, config.FileName), []byte(`{"default_provider":"mock","default_model":"test-model"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The user's instructions give each new session a system message.
	if err := os.WriteFile(filepath.Join(home, InstructionsFile), []byte(testInstructions), 0o644); err != nil {
		t.Fatal(err)
	}
	return &App{
		sessions:   openSessions(t, db, project),
		db:         db,
		providers:  agenttest.NewProviders(t, gw),
		tools:      agent.NewTools(),
		extensions: []extension.Extension{newDisabledSnapshot(t)},
		config:     config.NewService(home),
		broker:     pubsub.NewBroker[Event](),
		lockDir:    t.TempDir(),
		workerCtx:  ctx,
		cancel:     cancel,
		operations: make(map[message.SessionID]*Operation),
	}, gw
}

// send starts a send on session id, or fails the test.
func send(t *testing.T, a *App, id message.SessionID, input SendInput) {
	t.Helper()
	if err := a.Session(id).Send(input); err != nil {
		t.Fatalf("send to %s: %v", id, err)
	}
}

// collectUntilIdle collects events through EventAgentEnded.
func collectUntilIdle(t *testing.T, events <-chan Event) []Event {
	t.Helper()
	var out []Event
	for {
		select {
		case ev := <-events:
			out = append(out, ev)
			if ev.EventType() == TypeAgentEnded {
				return out
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for the run to end; got %d events", len(out))
		}
	}
}

// agentEnds returns the EventMessageEnded of each agent message in
// events.
func agentEnds(events []Event) []EventMessageEnded {
	var out []EventMessageEnded
	for _, e := range eventsOfType[EventMessageEnded](events) {
		if e.Message.Role == message.RoleAgent {
			out = append(out, e)
		}
	}
	return out
}

func eventTypes(events []Event) []EventType {
	out := make([]EventType, len(events))
	for i, ev := range events {
		out[i] = ev.EventType()
	}
	return out
}

func TestSend_StreamsAndPersists(t *testing.T) {
	a, _ := newActorTestApp(t, "hello there")
	events := a.Subscribe(t.Context())

	send(t, a, "ses_actor", SendInput{Text: "hi", MessageID: "msg_user1"})
	got := collectUntilIdle(t, events)

	types := eventTypes(got)
	for _, want := range []EventType{
		TypeAgentStarted, TypeMessageStarted, TypePartStarted, TypePartEnded, TypeMessageEnded, TypeAgentEnded,
	} {
		if !slices.Contains(types, want) {
			t.Errorf("missing event %q in %v", want, types)
		}
	}

	// The run starts, then the system message the new session opens with
	// starts and ends, stored, which stores the session, then the prompt
	// starts with its text, and ends once stored, with its creation time.
	// Snapshots are off, so no part event comes between.
	if len(got) < 6 {
		t.Fatalf("got %d events, want the run's start, the system message's start and end, the stored session, and the prompt's start and end first", len(got))
	}
	if _, ok := got[0].(EventAgentStarted); !ok {
		t.Errorf("first event = %+v, want the start of the run", got[0])
	}
	system, ok := got[1].(EventMessageStarted)
	if !ok || system.Message.Role != message.RoleSystem || system.Message.ParentID != nil {
		t.Fatalf("second event = %+v, want the start of the system message at the root", got[1])
	}
	if text := system.Message.Parts[0].(message.TextPart).Text; text != testSystemText(a, "") {
		t.Errorf("system message = %q, want the user's instructions", text)
	}
	if e, ok := got[2].(EventMessageEnded); !ok || e.Message.ID != system.Message.ID || e.Message.CreatedAt.IsZero() {
		t.Errorf("third event = %+v, want the end of the system message, stored", got[2])
	}
	if _, ok := got[3].(EventSessionUpdated); !ok {
		t.Errorf("fourth event = %+v, want the session the system message stored", got[3])
	}
	started, ok := got[4].(EventMessageStarted)
	if !ok || started.Message.ID != "msg_user1" || started.Message.Role != message.RoleUser || started.SessionID != "ses_actor" {
		t.Fatalf("fifth event = %+v, want the start of user message msg_user1 in ses_actor", got[4])
	}
	if !started.Message.CreatedAt.IsZero() {
		t.Errorf("prompt started with creation time %v, want none before it is stored", started.Message.CreatedAt)
	}
	ended, ok := got[5].(EventMessageEnded)
	if !ok || ended.Message.ID != started.Message.ID || !reflect.DeepEqual(ended.Message.Parts, started.Message.Parts) ||
		ended.Message.CreatedAt.IsZero() || ended.Error != nil {
		t.Errorf("sixth event = %+v, want the end of the same prompt, stored", got[5])
	}
	if tp, ok := started.Message.Parts[0].(message.TextPart); !ok || tp.Text != "hi" || tp.ID == "" {
		t.Errorf("prompt parts = %+v, want the text with a part ID", started.Message.Parts)
	}

	if a.Session("ses_actor").Busy() {
		t.Error("session still streaming after its run ended")
	}

	msgs := branchOf(t, a.Sessions(), "ses_actor")
	if len(msgs) != 3 {
		t.Fatalf("persisted %d messages, want 3", len(msgs))
	}
	if msgs[0].ID != system.Message.ID || msgs[1].Role != message.RoleUser || msgs[2].Role != message.RoleAgent {
		t.Errorf("roles = %v, %v, %v; want system, user, agent", msgs[0].Role, msgs[1].Role, msgs[2].Role)
	}
}

// conversation returns branch without the system message that opens it,
// failing the test when it opens with none, as a session's first prompt
// stores one.
func conversation(t *testing.T, branch []message.Content) []message.Content {
	t.Helper()
	if len(branch) == 0 || branch[0].Role != message.RoleSystem || branch[0].ParentID != nil {
		t.Fatalf("branch = %+v, want it to open with a system message at the root", branch)
	}
	return branch[1:]
}

// TestSend_OpensWithTheSystemPrompt checks that a session's first prompt is
// stored below a system message holding DefaultSystemPrompt, the user's and
// the project's AGENTS.md and the configuration's agent.instructions, and
// nothing else, that every request of the session sends it first, and that a
// later prompt stores no other.
func TestSend_OpensWithTheSystemPrompt(t *testing.T) {
	a, gw := newActorTestApp(t, "reply")
	a.workingDir = t.TempDir()
	userFile, projectFile := filepath.Join(a.config.Dir, InstructionsFile), filepath.Join(a.workingDir, InstructionsFile)
	for path, body := range map[string]string{
		filepath.Join(a.config.Dir, config.FileName): `{"default_provider":"mock","default_model":"test-model","agent":{"instructions":"Answer in haiku."}}`,
		userFile:    "Call me Sam.\n",
		projectFile: "\n# Project\n\nUse tabs.\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	events := a.Subscribe(t.Context())
	send(t, a, "ses_system", SendInput{Text: "hi"})
	collectUntilIdle(t, events)
	// A change to the instructions reaches the sessions opened after it.
	if err := os.WriteFile(projectFile, []byte("Use spaces."), 0o644); err != nil {
		t.Fatal(err)
	}
	send(t, a, "ses_system", SendInput{Text: "again"})
	collectUntilIdle(t, events)

	branch := branchOf(t, a.Sessions(), "ses_system")
	conversation(t, branch)
	var systems int
	for _, m := range branch {
		if m.Role == message.RoleSystem {
			systems++
		}
	}
	if systems != 1 {
		t.Errorf("stored %d system messages, want 1", systems)
	}
	text := branch[0].Parts[0].(message.TextPart).Text
	want := Section(SystemTag, DefaultSystemPrompt) + `

<instructions path="` + userFile + `">
Call me Sam.
</instructions>

<instructions path="` + projectFile + `">
# Project

Use tabs.
</instructions>

<instructions>
Answer in haiku.
</instructions>`
	if text != want {
		t.Errorf("system message = %q, want %q", text, want)
	}
	if len(gw.StreamCalls) != 2 {
		t.Fatalf("gateway saw %d stream calls, want 2", len(gw.StreamCalls))
	}
	for i, call := range gw.StreamCalls {
		if len(call) == 0 || call[0].Role != message.RoleSystem || call[0].TextContent() != text {
			t.Errorf("request %d opens with %+v, want the stored system message", i+1, call[:min(1, len(call))])
		}
	}
}

// TestSend_WithoutInstructionsSendsTheDefault checks that a session with no
// AGENTS.md and no agent.instructions opens with a system message holding
// DefaultSystemPrompt alone, which its request sends before the prompt.
func TestSend_WithoutInstructionsSendsTheDefault(t *testing.T) {
	a, gw := newActorTestApp(t, "reply")
	if err := os.Remove(filepath.Join(a.config.Dir, InstructionsFile)); err != nil {
		t.Fatal(err)
	}
	events := a.Subscribe(t.Context())
	send(t, a, "ses_bare", SendInput{Text: "hi"})
	collectUntilIdle(t, events)

	if msgs := conversation(t, branchOf(t, a.Sessions(), "ses_bare")); len(msgs) != 2 || msgs[0].Role != message.RoleUser {
		t.Errorf("messages below the system message = %+v, want the prompt and its reply", msgs)
	}
	if len(gw.StreamCalls) != 1 {
		t.Fatalf("gateway saw %d stream calls, want 1", len(gw.StreamCalls))
	}
	if call := gw.StreamCalls[0]; len(call) != 2 || call[0].Role != message.RoleSystem || call[0].TextContent() != Section(SystemTag, DefaultSystemPrompt) {
		t.Errorf("request = %+v, want DefaultSystemPrompt alone and then the prompt", call)
	}
}

// TestSend_SystemFile checks that the user's SYSTEM.md takes the place of
// DefaultSystemPrompt in a new session's system message, that
// Options.SystemInstruction takes the place of both, that a project's
// SYSTEM.md is not read, and that a session with a blank system text and no
// instructions stores no system message.
func TestSend_SystemFile(t *testing.T) {
	for _, tt := range []struct {
		name string
		// file is the user's SYSTEM.md, or nil for none.
		file   *string
		option *string
		want   string
	}{
		{"no file", nil, nil, DefaultSystemPrompt},
		{"file", new("You are a tester.\n"), nil, "You are a tester."},
		{"blank file", new("\n"), nil, ""},
		{"option", new("You are a tester."), new("You are a poet."), "You are a poet."},
		{"blank option", new("You are a tester."), new(""), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, gw := newActorTestApp(t, "reply")
			a.workingDir, a.systemInstruction = t.TempDir(), tt.option
			write(t, filepath.Join(a.workingDir, SystemFile), "You are the project's.")
			if tt.file != nil {
				write(t, filepath.Join(a.config.Dir, SystemFile), *tt.file)
			}
			if err := os.Remove(filepath.Join(a.config.Dir, InstructionsFile)); err != nil {
				t.Fatal(err)
			}
			events := a.Subscribe(t.Context())
			send(t, a, "ses_file", SendInput{Text: "hi"})
			collectUntilIdle(t, events)

			call := gw.StreamCalls[0]
			if tt.want == "" {
				if len(call) != 1 || call[0].Role != message.RoleUser {
					t.Errorf("request = %+v, want the prompt alone", call)
				}
				return
			}
			if want := Section(SystemTag, tt.want); call[0].Role != message.RoleSystem || call[0].TextContent() != want {
				t.Errorf("request opens with %+v, want the system message %q", call[0], want)
			}
		})
	}
}

// TestSend_SystemPromptOptions checks that Options.NoInstructionFiles leaves
// the AGENTS.md files out of a new session's system message, and that
// Options.Instructions takes the place of the configuration's
// agent.instructions in it.
func TestSend_SystemPromptOptions(t *testing.T) {
	for _, tt := range []struct {
		name               string
		noInstructionFiles bool
		instructions       string
		// extra is the configured text the system message holds.
		extra string
	}{
		{"default", false, "", "Answer in prose."},
		{"no instructions", true, "", "Answer in prose."},
		{"instructions", false, "Answer in haiku.", "Answer in haiku."},
		{"both", true, "Answer in haiku.", "Answer in haiku."},
	} {
		a, gw := newActorTestApp(t, "reply")
		want := testSystemText(a, tt.extra)
		if tt.noInstructionFiles {
			want = SystemInstruction(DefaultSystemPrompt, nil, tt.extra)
		}
		settings := `{"default_provider":"mock","default_model":"test-model","agent":{"instructions":"Answer in prose."}}`
		if err := os.WriteFile(filepath.Join(a.config.Dir, config.FileName), []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
		a.noInstructionFiles, a.instructions = tt.noInstructionFiles, tt.instructions
		events := a.Subscribe(t.Context())
		send(t, a, "ses_options", SendInput{Text: "hi"})
		collectUntilIdle(t, events)
		if call := gw.StreamCalls[0]; call[0].Role != message.RoleSystem || call[0].TextContent() != want {
			t.Errorf("%s: request opens with %+v, want the system message %q", tt.name, call[0], want)
		}
	}
}

// sectioner is an extension that adds a section to the system prompt, and
// records the system prompts it was asked about.
type sectioner struct {
	section string
	asked   []extension.System
}

func (*sectioner) Name() string { return "sectioner" }

func (s *sectioner) SystemPrompt(_ context.Context, sys extension.System) string {
	s.asked = append(s.asked, sys)
	return s.section
}

// TestSend_SystemHook checks that the section an extension.SystemHook adds
// follows the AGENTS.md files of a new session's system message and comes
// before the configured instructions, that the hook is told the tools the
// session opens with, and that it is asked once, as the session opens.
func TestSend_SystemHook(t *testing.T) {
	a, gw := newActorTestApp(t, "reply")
	hook := &sectioner{section: "<available_skills>\n</available_skills>"}
	a.extensions = append(a.extensions, hook)
	a.tools = newTools(agent.Tool{Name: "read", Schema: agent.InputSchema{Type: "object"}})
	a.instructions = "Answer in haiku."
	events := a.Subscribe(t.Context())
	for _, text := range []string{"hi", "again"} {
		send(t, a, "ses_hook", SendInput{Text: text})
		collectUntilIdle(t, events)
	}
	want := SystemInstruction(DefaultSystemPrompt, []Instruction{{Path: filepath.Join(a.config.Dir, InstructionsFile), Text: testInstructions}},
		"Answer in haiku.", hook.section)
	if call := gw.StreamCalls[0]; call[0].Role != message.RoleSystem || call[0].TextContent() != want {
		t.Errorf("request opens with %+v, want the system message %q", call[0], want)
	}
	if len(hook.asked) != 1 || hook.asked[0].SessionID != "ses_hook" || len(hook.asked[0].Tools) != 1 || hook.asked[0].Tools[0].Name != "read" {
		t.Errorf("hook asked about %+v, want the new session once, with its read tool", hook.asked)
	}
}

// toolsOf returns the tool definitions msg holds, in order.
func toolsOf(msg message.Content) []agent.ToolDefinition {
	p, _ := message.LastPart[message.ToolSetPart](msg.Parts)
	return p.Tools
}

// systemsOf returns the system messages of branch, in order.
func systemsOf(branch []message.Content) []message.Content {
	return slices.DeleteFunc(slices.Clone(branch), func(m message.Content) bool { return m.Role != message.RoleSystem })
}

// TestSend_StoresTheTools checks that a new session's system message holds
// the app's tools after its text, sorted by name, that a prompt sent with the
// same tools stores no other, and that one sent once they changed stores a
// system message holding the whole new set and no text, below the reply
// before it, which the request then sends: the stored tools follow the
// app's.
func TestSend_StoresTheTools(t *testing.T) {
	a, gw := newActorTestApp(t, "reply")
	read := agent.Tool{Name: "read", Description: "Read a file.", Schema: agent.InputSchema{
		Type: "object", Properties: map[string]agent.PropertySchema{"path": {Type: "string"}}, Required: []string{"path"},
	}}
	bash := agent.Tool{Name: "bash", Description: "Run a command.", Schema: agent.InputSchema{Type: "object"}}
	a.tools = newTools(read, bash)
	const id = "ses_tools"
	events := a.Subscribe(t.Context())
	for _, text := range []string{"hi", "again"} {
		send(t, a, id, SendInput{Text: text})
		collectUntilIdle(t, events)
	}

	systems := systemsOf(branchOf(t, a.Sessions(), id))
	if len(systems) != 1 {
		t.Fatalf("stored %d system messages, want 1", len(systems))
	}
	root := systems[0]
	if text, ok := root.Parts[0].(message.TextPart); !ok || text.Text != testSystemText(a, "") {
		t.Errorf("system message opens with %+v, want the instructions", root.Parts[0])
	}
	if got := toolsOf(root); !agent.SameTools(got, a.tools.WireTools()) || got[0].Name != "bash" {
		t.Errorf("system message tools = %+v, want bash and then read", got)
	}

	a.tools.Register(agent.Tool{Name: "grep", Schema: agent.InputSchema{Type: "object"}})
	send(t, a, id, SendInput{Text: "third"})
	collectUntilIdle(t, events)

	branch := branchOf(t, a.Sessions(), id)
	systems = systemsOf(branch)
	if len(systems) != 2 {
		t.Fatalf("stored %d system messages, want the one the session opened with and the new set", len(systems))
	}
	changed := systems[1]
	if got := toolsOf(changed); !agent.SameTools(got, a.tools.WireTools()) || len(got) != 3 || len(changed.Parts) != 1 {
		t.Errorf("new set = %+v, want one part of the three tools alone", changed.Parts)
	}
	if len(root.Parts) != 2 {
		t.Errorf("system message = %+v, want its text and one part of its tools", root.Parts)
	}
	if i := slices.IndexFunc(branch, func(m message.Content) bool { return m.ID == changed.ID }); i != len(branch)-3 || branch[i-1].Role != message.RoleAgent {
		t.Errorf("new set at %d of %d, want it below the second reply, above the third prompt", i, len(branch))
	}
	last := gw.StreamCalls[len(gw.StreamCalls)-1]
	if got, ok := agent.ToolsIn(last); !ok || !agent.SameTools(got, a.tools.WireTools()) {
		t.Errorf("tools in force in the last request = %+v, %v; want the new set", got, ok)
	}
	if last[0].TextContent() != testSystemText(a, "") {
		t.Errorf("last request opens with %+v, want the system prompt the session opened with", last[0])
	}

	// An app left with no tools stores an empty set, which leaves none.
	a.tools = agent.NewTools()
	send(t, a, id, SendInput{Text: "fourth"})
	collectUntilIdle(t, events)
	systems = systemsOf(branchOf(t, a.Sessions(), id))
	if len(systems) != 3 {
		t.Fatalf("stored %d system messages, want a third, emptying the set", len(systems))
	}
	if p, ok := message.LastPart[message.ToolSetPart](systems[2].Parts); !ok || len(p.Tools) != 0 {
		t.Errorf("emptied set = %+v, want an empty set", systems[2].Parts)
	}
	if got, ok := agent.ToolsIn(gw.StreamCalls[len(gw.StreamCalls)-1]); !ok || len(got) != 0 {
		t.Errorf("tools in force in the last request = %+v, %v; want none", got, ok)
	}
}

// TestSend_StoresTheToolsOfAnOlderSession checks that a session stored
// before tools were, whose system message holds text alone, gets the app's
// tools in a system message below its head with the next prompt, and that
// one with no system message gets none while the app has no tools.
func TestSend_StoresTheToolsOfAnOlderSession(t *testing.T) {
	a, _ := newActorTestApp(t, "reply")
	const older, bare = "ses_older", "ses_bare_older"
	for _, m := range []message.Content{
		{ID: "msg_s", Role: message.RoleSystem, Parts: []message.ContentPart{message.TextPart{Text: testInstructions}}},
		{ID: "msg_u", Role: message.RoleUser, Parts: []message.ContentPart{message.TextPart{Text: "earlier"}}},
		{ID: "msg_a", Role: message.RoleAgent, Parts: []message.ContentPart{message.TextPart{Text: "answer"}}},
	} {
		appendMessage(t, a.sessions, older, &m)
	}
	appendMessage(t, a.sessions, bare, &message.Content{ID: "msg_b", Role: message.RoleUser, Parts: []message.ContentPart{message.TextPart{Text: "earlier"}}})
	events := a.Subscribe(t.Context())
	send(t, a, bare, SendInput{Text: "next"})
	collectUntilIdle(t, events)
	if systems := systemsOf(branchOf(t, a.Sessions(), bare)); len(systems) != 0 {
		t.Errorf("session without tools stored %d system messages, want none", len(systems))
	}

	a.tools = newTools(agent.Tool{Name: "read", Schema: agent.InputSchema{Type: "object"}})
	send(t, a, older, SendInput{Text: "next"})
	collectUntilIdle(t, events)
	branch := branchOf(t, a.Sessions(), older)
	if len(branch) != 6 || branch[3].Role != message.RoleSystem || branch[3].ParentID == nil || *branch[3].ParentID != "msg_a" {
		t.Fatalf("branch = %+v, want the older turn, the tools, the prompt and its reply", branch)
	}
	if got := toolsOf(branch[3]); !agent.SameTools(got, a.tools.WireTools()) {
		t.Errorf("stored tools = %+v, want the app's", got)
	}
}

// TestContinue_StoresChangedTools checks that a continue run stores tools
// that differ from those in force before it sends the history.
func TestContinue_StoresChangedTools(t *testing.T) {
	a, gw := newActorTestApp(t, "reply")
	const id = "ses_continue_tools"
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "hi"})
	collectUntilIdle(t, events)

	a.tools = newTools(agent.Tool{Name: "read", Schema: agent.InputSchema{Type: "object"}})
	if err := a.Session(id).Continue(""); err != nil {
		t.Fatalf("continue: %v", err)
	}
	collectUntilIdle(t, events)
	if systems := systemsOf(branchOf(t, a.Sessions(), id)); len(systems) != 2 || !agent.SameTools(toolsOf(systems[1]), a.tools.WireTools()) {
		t.Errorf("system messages = %+v, want the opening one and the new tools", systems)
	}
	if got, ok := agent.ToolsIn(gw.StreamCalls[len(gw.StreamCalls)-1]); !ok || len(got) != 1 {
		t.Errorf("tools in force in the continue request = %+v, %v; want read", got, ok)
	}
}

// noter is an extension that adds a text part to each prompt and to each
// reply, as an extension may, which the model is sent.
type noter struct{}

func (noter) Name() string { return "noter" }

func (noter) OnPrompt(_ context.Context, _ extension.Prompt, sink agent.PartSink) {
	part := message.TextPart{ID: message.NewPartID(), Text: "Workspace: clean."}
	sink.Start(part)
	sink.End(part)
}

func (noter) OnTurnEnd(_ context.Context, _ agent.Turn, sink agent.PartSink) {
	part := message.TextPart{ID: message.NewPartID(), Text: "Turn noted."}
	sink.Start(part)
	sink.End(part)
}

// expander expands a prompt that reads "/note what" to "<note/>" and then
// "what", and records the prompts it was asked about.
type expander struct{ asked []extension.Prompt }

func (*expander) Name() string { return "expander" }

func (e *expander) ExpandPrompt(_ context.Context, p extension.Prompt) (string, bool) {
	e.asked = append(e.asked, p)
	what, ok := strings.CutPrefix(p.Text, "/note ")
	if !ok {
		return "", false
	}
	return "<note/>\n\n" + what, true
}

// prompted records the text of each prompt it is told of.
type prompted struct{ texts []string }

func (*prompted) Name() string { return "prompted" }

func (r *prompted) OnPrompt(_ context.Context, p extension.Prompt, _ agent.PartSink) {
	r.texts = append(r.texts, p.Text)
}

// TestSend_ExpandHook checks that the text an extension.ExpandHook expands a
// prompt's text to takes the place of what was typed, which is stored
// nowhere, as the prompt's text part, before the files it attaches and the
// parts a PromptHook adds; that the hook is told the prompt as typed and its
// ID, and a PromptHook the expanded text; and that a prompt the hook does
// not expand is stored as it was sent.
func TestSend_ExpandHook(t *testing.T) {
	a, _ := newActorTestApp(t, "reply")
	hook, told := &expander{}, &prompted{}
	a.extensions = []extension.Extension{hook, told, noter{}}
	file := message.FilePart{ID: message.NewPartID(), Data: "aGk=", MediaType: "text/plain", Filename: "a.txt"}
	const id = "ses_expand"
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "/note check main.go", Parts: []message.ContentPart{file}, MessageID: "u1"})
	collectUntilIdle(t, events)
	send(t, a, id, SendInput{Text: "plain"})
	collectUntilIdle(t, events)

	branch, err := a.Sessions().Branch(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	texts := func(m message.Content) []string {
		var out []string
		for _, p := range m.Parts {
			switch p := p.(type) {
			case message.TextPart:
				out = append(out, p.Text)
			case message.FilePart:
				out = append(out, "file "+p.Filename)
			}
		}
		return out
	}
	var prompts [][]string
	var ids []message.ID
	for _, m := range branch {
		if m.Role == message.RoleUser {
			prompts = append(prompts, texts(m))
			ids = append(ids, m.ID)
		}
	}
	want := [][]string{
		{"<note/>\n\ncheck main.go", "file a.txt", "Workspace: clean."},
		{"plain", "Workspace: clean."},
	}
	if !slices.EqualFunc(prompts, want, slices.Equal) {
		t.Errorf("stored prompts = %q, want %q", prompts, want)
	}
	if len(hook.asked) != 2 || hook.asked[0].Text != "/note check main.go" || hook.asked[0].MessageID != "u1" ||
		len(ids) != 2 || hook.asked[1].MessageID != ids[1] {
		t.Errorf("hook asked about %+v, want the two prompts as typed, by the IDs they are stored under, %v", hook.asked, ids)
	}
	if want := []string{"<note/>\n\ncheck main.go", "plain"}; !slices.Equal(told.texts, want) {
		t.Errorf("prompt hook told of %q, want the prompts as expanded, %q", told.texts, want)
	}
}

// TestRequests_AreTheStoredBranch checks that every request of a session is
// the session's stored branch through the message the request answers, as
// the provider is sent it, with the tools in force in it: a turn's tool call
// and its result, the parts extensions add to prompts and replies, a change
// of tools and a continue alike. So each request opens with the whole of the
// one before it, and the prefix a provider caches only grows.
func TestRequests_AreTheStoredBranch(t *testing.T) {
	a, gw := newActorTestApp(t, "")
	responses := []agent.StreamResponse{
		agenttest.ToolCallResponse("call_1", "read", `{"path":"a.txt"}`),
		agenttest.TextResponse("Read it."),
		agenttest.TextResponse("Again."),
		agenttest.TextResponse("With grep."),
		agenttest.TextResponse("Continued."),
	}
	var calls int
	gw.StreamFunc = func() (agent.StreamResponse, error) {
		if calls >= len(responses) {
			return nil, errors.New("no response left")
		}
		calls++
		return responses[calls-1], nil
	}
	read := agent.Tool{Name: "read", Description: "Read a file.", Schema: agent.InputSchema{Type: "object"},
		Execute: func(context.Context, map[string]any) (agent.ToolOutput, error) {
			return agent.ToolOutput{Text: "contents"}, nil
		}}
	a.tools = newTools(read)
	a.extensions = []extension.Extension{noter{}}
	const id = "ses_requests"
	events := a.Subscribe(t.Context())
	for _, text := range []string{"hi", "again"} {
		send(t, a, id, SendInput{Text: text})
		collectUntilIdle(t, events)
	}
	a.tools.Register(agent.Tool{Name: "grep", Schema: agent.InputSchema{Type: "object"}})
	send(t, a, id, SendInput{Text: "third"})
	collectUntilIdle(t, events)
	if err := a.Session(id).Continue(""); err != nil {
		t.Fatalf("continue: %v", err)
	}
	collectUntilIdle(t, events)

	if len(gw.StreamCalls) != len(responses) {
		t.Fatalf("sent %d requests, want %d", len(gw.StreamCalls), len(responses))
	}
	history, err := a.Session(id).historyFromLog()
	if err != nil {
		t.Fatal(err)
	}
	stored := agent.ExpandToolParts(agent.OwnReasoning(history, "mock", "test-model"))
	before := 0
	for i, call := range gw.StreamCalls {
		if len(call) <= before || len(call) > len(stored) {
			t.Fatalf("request %d sends %d messages, want more than the %d before it, and at most the %d stored", i, len(call), before, len(stored))
		}
		if !reflect.DeepEqual(call, stored[:len(call)]) {
			t.Errorf("request %d =\n%+v\nwant the stored branch\n%+v", i, call, stored[:len(call)])
		}
		inForce, ok := agent.ToolsIn(call)
		if !ok || len(inForce) == 0 || !agent.SameTools(gw.StreamTools[i], inForce) {
			t.Errorf("request %d offers %+v, want the tools in force in it, %+v", i, gw.StreamTools[i], inForce)
		}
		before = len(call)
	}
	if prompt := gw.StreamCalls[0][1]; !slices.ContainsFunc(prompt.Content, func(p message.ContentPart) bool {
		text, ok := p.(message.TextPart)
		return ok && text.Text == "Workspace: clean."
	}) {
		t.Errorf("first prompt sent = %+v, want the part the prompt hook added", prompt)
	}
	if got := gw.StreamTools[len(gw.StreamTools)-1]; len(got) != 2 {
		t.Errorf("last request offers %+v, want read and grep", got)
	}
}

// TestSend_Parts checks that a prompt's Parts follow its text, in the
// request and in the stored prompt.
func TestSend_Parts(t *testing.T) {
	a, gw := newActorTestApp(t, "reply")
	file := message.FilePart{ID: message.NewPartID(), Data: "AAAA", MediaType: "application/pdf", Filename: "spec.pdf"}
	events := a.Subscribe(t.Context())
	send(t, a, "ses_parts", SendInput{Text: "summarize", Parts: []message.ContentPart{file}})
	collectUntilIdle(t, events)

	call := gw.StreamCalls[0]
	sent := call[len(call)-1]
	if sent.Role != message.RoleUser || len(sent.Content) != 2 || sent.TextContent() != "summarize" || sent.Content[1] != file {
		t.Errorf("prompt sent = %+v, want its text and then the file", sent)
	}
	stored := conversation(t, branchOf(t, a.Sessions(), "ses_parts"))[0]
	if len(stored.Parts) != 2 || stored.Parts[0] != sent.Content[0] || stored.Parts[1] != file {
		t.Errorf("stored prompt = %+v, want the parts sent, with their IDs", stored)
	}
}

// TestUndo_KeepsTheSystemMessage checks that undoing a session's first
// prompt leaves the head on the system message it was sent with, which has
// nothing to continue or undo, and that the prompt sent next is stored below
// that message, beside the one undone, without another system message.
func TestUndo_KeepsTheSystemMessage(t *testing.T) {
	a, _ := newActorTestApp(t, "reply")
	a.extensions = nil
	const id = "ses_undo_system"
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "first"})
	collectUntilIdle(t, events)
	system := branchOf(t, a.Sessions(), id)[0]

	s := a.Session(id)
	if _, err := s.Undo(); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if h := storedSession(t, a.Sessions(), id).Head; h.ID != system.ID {
		t.Errorf("head after undo = %q, want the system message %q", h.ID, system.ID)
	}
	if _, err := s.Undo(); !errors.Is(err, ErrNothingToUndo) {
		t.Errorf("second undo = %v, want ErrNothingToUndo", err)
	}
	if err := s.Continue(""); !errors.Is(err, ErrNothingToContinue) {
		t.Errorf("Continue = %v, want ErrNothingToContinue", err)
	}

	send(t, a, id, SendInput{Text: "second"})
	collectUntilIdle(t, events)
	branch := branchOf(t, a.Sessions(), id)
	if len(branch) != 3 || branch[0].ID != system.ID || branch[1].Role != message.RoleUser {
		t.Fatalf("branch = %+v, want the system message, the second prompt and its reply", branch)
	}
	children, err := a.Sessions().Children(t.Context(), id, system.ID)
	if err != nil || len(children) != 2 {
		t.Errorf("prompts below the system message = %d, %v; want both", len(children), err)
	}
}

func TestSend_DerivesHistoryFromLog(t *testing.T) {
	a, gw := newActorTestApp(t, "reply")
	appendMessage(t, a.sessions, "ses_hist", &message.Content{
		ID:    message.NewID(),
		Role:  message.RoleUser,
		Parts: []message.ContentPart{message.TextPart{Text: "earlier"}},
	})

	events := a.Subscribe(t.Context())
	send(t, a, "ses_hist", SendInput{Text: "again"})
	collectUntilIdle(t, events)

	// Provider history includes the persisted message and new prompt.
	if len(gw.StreamCalls) != 1 {
		t.Fatalf("gateway saw %d stream calls, want 1", len(gw.StreamCalls))
	}
	if got := len(gw.StreamCalls[0]); got != 2 {
		t.Fatalf("stream history has %d messages, want 2", got)
	}

	// The next send rebuilds the expanded persisted history.
	send(t, a, "ses_hist", SendInput{Text: "once more"})
	collectUntilIdle(t, events)
	if got := len(gw.StreamCalls[1]); got != 4 {
		t.Fatalf("second stream history has %d messages, want 4", got)
	}
}

// TestSend_KeepsReasoningOfTheModelThatRuns checks that history rebuilt from
// the log keeps the reasoning of the replies that the model running now
// wrote, in any mode and at any effort, and drops that of the replies another
// model wrote, as the variant each message names tells them apart.
func TestSend_KeepsReasoningOfTheModelThatRuns(t *testing.T) {
	a, gw := newActorTestApp(t, "hello")
	dir := t.TempDir()
	gatewaytest.WriteEntry(t, dir, gatewaytest.Entry{Fetched: time.Now(), Data: catalogDoc(t, variantDoc)})
	a.providers = agent.NewProviders(agent.ProviderOptions{Catalog: catalog.NewStore(gateway.StoreOptions{Dir: dir})}, agenttest.Provider{ID: providerA, Gateway: gw})
	stored := func(role message.Role, provider agent.ProviderID, model string, parts ...message.ContentPart) {
		appendMessage(t, a.sessions, "ses_mixed", &message.Content{ID: message.NewID(), Role: role, Provider: provider, Model: model, Parts: parts})
	}
	stored(message.RoleUser, providerA, "lab-a/model-a:fast:high", message.TextPart{Text: "hi"})
	stored(message.RoleAgent, providerA, "lab-a/model-a:fast:high", message.ReasoningPart{Text: "own"}, message.TextPart{Text: "one"})
	stored(message.RoleUser, "provider-b", "model-x", message.TextPart{Text: "and you?"})
	stored(message.RoleAgent, "provider-b", "model-x", message.ReasoningPart{Text: "other"}, message.TextPart{Text: "two"})

	events := a.Subscribe(t.Context())
	send(t, a, "ses_mixed", SendInput{Text: "again", Model: "provider-a/lab-a/model-a:xhigh"})
	collectUntilIdle(t, events)

	if len(gw.StreamCalls) != 1 {
		t.Fatalf("gateway saw %d stream calls, want 1", len(gw.StreamCalls))
	}
	var thoughts []string
	for _, m := range gw.StreamCalls[0] {
		for _, p := range m.Content {
			if r, ok := p.(message.ReasoningPart); ok {
				thoughts = append(thoughts, r.Text)
			}
		}
	}
	if !slices.Equal(thoughts, []string{"own"}) {
		t.Errorf("reasoning sent = %q, want only the running model's", thoughts)
	}
}

// toolState returns the state of the only tool part of msg.
func toolState(t *testing.T, msg message.Content) message.ToolState {
	t.Helper()
	var states []message.ToolState
	for _, p := range msg.Parts {
		if tp, ok := p.(message.ToolPart); ok {
			states = append(states, tp.State)
		}
	}
	if len(states) != 1 {
		t.Fatalf("message %s has %d tool parts, want 1", msg.ID, len(states))
	}
	return states[0]
}

// TestSend_StoresResponseWhenTurnEnds checks that a response is stored
// once its turn ends, after its tools have run, and that the prompt and each
// response end with a snapshot part recording the workspace.
func TestSend_StoresResponseWhenTurnEnds(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	a.extensions = []extension.Extension{snapshotForAgentTest(t)}
	calls := 0
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		calls++
		if calls == 1 {
			return agenttest.ToolCallResponse("call_1", "echo", `{"text":"hi"}`), nil
		}
		return agenttest.TextResponse("done"), nil
	}})
	var during []message.Content
	var duringErr error
	a.tools = newTools(agent.Tool{
		Name: "echo",
		Execute: func(ctx context.Context, _ map[string]any) (agent.ToolOutput, error) {
			during, duringErr = a.Sessions().Branch(ctx, "ses_store")
			return agent.ToolOutput{Text: "echoed"}, nil
		},
	})

	events := a.Subscribe(t.Context())
	send(t, a, "ses_store", SendInput{Text: "hi"})
	got := collectUntilIdle(t, events)

	if duringErr != nil {
		t.Fatal(duringErr)
	}
	if len(conversation(t, during)) != 1 {
		t.Fatalf("while the tool ran the session held %d messages, want only the prompt", len(during))
	}

	after := conversation(t, branchOf(t, a.Sessions(), "ses_store"))
	if len(after) != 3 {
		t.Fatalf("stored %d messages, want the prompt and two responses", len(after))
	}
	if done, ok := toolState(t, after[1]).(message.ToolStateCompleted); !ok || done.Output != "echoed" {
		t.Errorf("stored tool state = %+v, want completed with the output", toolState(t, after[1]))
	}
	for _, m := range after {
		if parts := m.Parts; len(parts) == 0 {
			t.Errorf("stored %s message has no parts", m.Role)
		} else if step, ok := parts[len(parts)-1].(snapshot.SnapshotPart); !ok || step.Tree.IsZero() {
			t.Errorf("stored %s message ends with %+v, want a snapshot part holding a tree", m.Role, parts[len(parts)-1])
		}
	}

	ended := agentEnds(got)
	if len(ended) != 2 || ended[0].Message.ID != after[1].ID {
		t.Fatalf("EventMessageEnded = %+v, want one per response", ended)
	}
	if e := ended[0]; e.Finish != agent.StopToolUse || e.Stopped || e.Error != nil {
		t.Errorf("first response ended with %+v, want finished for tool use", e)
	}
}

// TestSend_PromptSnapshotEvents checks that a prompt's snapshot part, which
// the snapshot extension adds, arrives through the part events between the
// prompt's start and its end: pending first when recording the workspace
// takes longer than the extension's IndexingDelay, as a delay of zero makes
// it, and with its tree at once when recording is quicker. The prompt ends
// stored, with the part's tree.
func TestSend_PromptSnapshotEvents(t *testing.T) {
	for _, tt := range []struct {
		name    string
		delay   time.Duration
		pending bool
	}{
		{name: "slow", delay: 0, pending: true},
		{name: "quick", delay: time.Hour, pending: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := newActorTestApp(t, "done")
			snaps := snapshotForAgentTest(t)
			snaps.IndexingDelay = tt.delay
			a.extensions = []extension.Extension{snaps}
			events := a.Subscribe(t.Context())
			send(t, a, "ses_snap", SendInput{Text: "hi", MessageID: "msg_prompt"})

			var types []EventType
			var steps []snapshot.SnapshotPart
			var ended EventMessageEnded
			for _, ev := range collectUntilIdle(t, events) {
				switch e := ev.(type) {
				case EventMessageStarted:
					if e.Message.ID == "msg_prompt" {
						types = append(types, e.EventType())
					}
				case EventPartStarted:
					if e.MessageID == "msg_prompt" {
						types, steps = append(types, e.EventType()), append(steps, e.Part.(snapshot.SnapshotPart))
					}
				case EventPartEnded:
					if e.MessageID == "msg_prompt" {
						types, steps = append(types, e.EventType()), append(steps, e.Part.(snapshot.SnapshotPart))
					}
				case EventMessageEnded:
					if e.Message.ID == "msg_prompt" {
						types, ended = append(types, e.EventType()), e
					}
				}
			}
			if want := []EventType{TypeMessageStarted, TypePartStarted, TypePartEnded, TypeMessageEnded}; !slices.Equal(types, want) {
				t.Fatalf("prompt events = %v, want %v", types, want)
			}
			started, last := steps[0], steps[1]
			if started.Pending != tt.pending || started.Pending == !started.Tree.IsZero() {
				t.Errorf("step started as %+v, want pending = %v, with a tree unless pending", started, tt.pending)
			}
			if last.Pending || last.Tree.IsZero() || last.ID != started.ID {
				t.Errorf("step ended as %+v, want the part %q with its tree", last, started.ID)
			}
			if ended.Message.CreatedAt.IsZero() || snapshot.TreeIn(ended.Message.Parts) != last.Tree {
				t.Errorf("prompt ended as %+v, want it stored with the snapshot's tree", ended.Message)
			}
		})
	}
}

// TestSend_FailedRunEndsWithError checks that a failed run and its message
// end with the failure.
func TestSend_FailedRunEndsWithError(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		return nil, errors.New("dial failed")
	}})

	events := a.Subscribe(t.Context())
	send(t, a, "ses_fail", SendInput{Text: "hi"})

	got := collectUntilIdle(t, events)
	run := got[len(got)-1].(EventAgentEnded)
	if run.Error == nil || !strings.Contains(run.Error.Message, "dial failed") {
		t.Errorf("EventAgentEnded error = %+v, want the dial failure", run.Error)
	}
	ended := agentEnds(got)
	if len(ended) != 1 || ended[0].Error == nil || ended[0].Stopped {
		t.Errorf("EventMessageEnded = %+v, want one with the failure", ended)
	}
}

// TestSend_StoppedRunEndsWithoutError checks that a stopped run and its
// message end without an error, the message marked as stopped.
func TestSend_StoppedRunEndsWithoutError(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	release := make(chan struct{})
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		return func(yield func(agent.StreamPart, error) bool) {
			if !yield(agent.TextDelta{Text: "partial"}, nil) {
				return
			}
			<-release
			yield(agent.TextDelta{Text: " more"}, nil)
		}, nil
	}})

	events := a.Subscribe(t.Context())
	send(t, a, "ses_stop", SendInput{Text: "hi"})
	for ev := range events {
		if _, ok := ev.(EventPartStarted); ok {
			break
		}
	}
	a.Session("ses_stop").Stop()
	close(release)

	got := collectUntilIdle(t, events)
	if run := got[len(got)-1].(EventAgentEnded); run.Error != nil {
		t.Errorf("EventAgentEnded error = %+v, want none", run.Error)
	}
	ended := agentEnds(got)
	if len(ended) != 1 || !ended[0].Stopped || ended[0].Error != nil {
		t.Errorf("EventMessageEnded = %+v, want one stopped without an error", ended)
	}
}

// TestSend_ShutdownStoresTheStreamingMessage checks that a message still
// streaming when the app shuts down is stored as far as it got.
func TestSend_ShutdownStoresTheStreamingMessage(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	release := make(chan struct{})
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		return func(yield func(agent.StreamPart, error) bool) {
			if !yield(agent.TextDelta{Text: "partial"}, nil) {
				return
			}
			<-release
			yield(agent.TextDelta{Text: " more"}, nil)
		}, nil
	}})

	events := a.Subscribe(t.Context())
	send(t, a, "ses_shutdown", SendInput{Text: "hi"})
	for ev := range events {
		if _, ok := ev.(EventPartStarted); ok {
			break
		}
	}
	a.cancel()
	close(release)
	a.wg.Wait()

	msgs := conversation(t, branchOf(t, a.Sessions(), "ses_shutdown"))
	if len(msgs) != 2 {
		t.Fatalf("stored %d messages, want the prompt and the partial reply", len(msgs))
	}
	if parts := msgs[1].Parts; len(parts) != 1 {
		t.Errorf("stored reply parts = %+v, want the partial text", parts)
	} else if tp, ok := parts[0].(message.TextPart); !ok || tp.Text != "partial" {
		t.Errorf("stored reply part = %+v, want the text partial", parts[0])
	}
}

// TestSend_StopDuringToolArgumentsInterruptsTheCall checks that a stop while
// a call's arguments stream stores the call as interrupted, with the
// arguments it had, and that the next request sends it as an interrupted
// result with empty arguments.
func TestSend_StopDuringToolArgumentsInterruptsTheCall(t *testing.T) {
	a, gw := newActorTestApp(t, "done")
	release := make(chan struct{})
	gw.StreamFunc = func() (agent.StreamResponse, error) {
		if len(gw.StreamCalls) > 1 {
			return agenttest.TextResponse("done"), nil
		}
		return func(yield func(agent.StreamPart, error) bool) {
			if !yield(agent.ToolUseStart{ID: "call_1", Name: "bash"}, nil) ||
				!yield(agent.ToolUseDelta{ID: "call_1", JSON: `{"command":"go te`}, nil) {
				return
			}
			<-release
			yield(agent.ToolUseDelta{ID: "call_1", JSON: `st"}`}, nil)
		}, nil
	}

	events := a.Subscribe(t.Context())
	send(t, a, "ses_args", SendInput{Text: "run the tests"})
	// The call starts, then its first argument chunk updates it.
	for ev := range events {
		if _, ok := ev.(EventPartUpdated); ok {
			break
		}
	}
	a.Session("ses_args").Stop()
	close(release)
	got := collectUntilIdle(t, events)

	want := message.ToolStateError{Input: json.RawMessage(`{"command":"go te`), Error: message.InterruptedError}
	ended := agentEnds(got)
	if len(ended) != 1 || !reflect.DeepEqual(toolState(t, message.Content{Parts: ended[0].Message.Parts}), want) {
		t.Fatalf("EventMessageEnded = %+v, want the call interrupted", ended)
	}
	stored := conversation(t, branchOf(t, a.Sessions(), "ses_args"))
	if len(stored) != 2 || !reflect.DeepEqual(toolState(t, stored[1]), want) {
		t.Fatalf("stored %+v, want the prompt and the interrupted call", stored)
	}

	send(t, a, "ses_args", SendInput{Text: "again"})
	collectUntilIdle(t, events)
	history := gw.StreamCalls[1]
	var use message.ToolUsePart
	var result message.ToolResultPart
	for _, m := range history {
		for _, p := range m.Content {
			switch v := p.(type) {
			case message.ToolUsePart:
				use = v
			case message.ToolResultPart:
				result = v
			}
		}
	}
	if string(use.Input) != "{}" || !result.IsError || result.Text != message.InterruptedError {
		t.Errorf("sent call %+v with result %+v, want empty arguments and an interrupted result", use, result)
	}
}

// TestSessionBusy holds a session's lock from another open file, as another
// process would. Every operation that changes the session fails with
// ErrSessionBusy until the lock is released, and then succeeds.
func TestSessionBusy(t *testing.T) {
	a, _ := newActorTestApp(t, "hello")
	const id = "ses_busy"
	// A stored session is listed, so its status reports the other holder.
	appendMessage(t, a.sessions, id, &message.Content{
		ID:    message.NewID(),
		Role:  message.RoleUser,
		Parts: []message.ContentPart{message.TextPart{Text: "earlier"}},
	})
	path, err := a.sessionLockPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(a.lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	other, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := flock.Lock(t.Context(), other, true); err != nil {
		t.Fatal(err)
	}
	events := a.Subscribe(t.Context())

	if _, err := a.Session(id).Undo(); !errors.Is(err, ErrSessionBusy) {
		t.Errorf("Undo error = %v, want ErrSessionBusy", err)
	}
	if err := a.Session(id).DeleteMessage("m1"); !errors.Is(err, ErrSessionBusy) {
		t.Errorf("DeleteMessage error = %v, want ErrSessionBusy", err)
	}
	if err := a.Session(id).Send(SendInput{Text: "hi"}); !errors.Is(err, ErrSessionBusy) {
		t.Errorf("Send error = %v, want ErrSessionBusy", err)
	}
	if msgs := branchOf(t, a.Sessions(), id); len(msgs) != 1 {
		t.Errorf("busy send left %d messages, want only the earlier one", len(msgs))
	}
	if busy, err := a.BusySessions(t.Context()); err != nil || !busy[id] {
		t.Errorf("BusySessions = %v, %v; want %s busy", busy, err, id)
	}
	if err := a.DeleteSession(t.Context(), id); !errors.Is(err, ErrSessionBusy) {
		t.Errorf("DeleteSession error = %v, want ErrSessionBusy", err)
	}

	if err := flock.Unlock(other); err != nil {
		t.Fatal(err)
	}
	send(t, a, id, SendInput{Text: "hi"})
	got := collectUntilIdle(t, events)
	if end := got[len(got)-1].(EventAgentEnded); end.Error != nil {
		t.Fatalf("send after release ended with %+v", end.Error)
	}
	if busy, err := a.BusySessions(t.Context()); err != nil || busy[id] {
		t.Errorf("BusySessions = %v, %v; want %s idle", busy, err, id)
	}
	if err := a.DeleteSession(t.Context(), id); err != nil {
		t.Fatalf("DeleteSession after release: %v", err)
	}
}

// TestSession_OneOperationAtATime checks that while a run holds a session,
// every other operation on it fails with ErrBusy and changes nothing, that
// Wait returns once the stopped run has let go, and that the session then
// takes the next operation.
func TestSession_OneOperationAtATime(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	release := make(chan struct{})
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		return func(yield func(agent.StreamPart, error) bool) {
			if yield(agent.TextDelta{Text: "partial"}, nil) {
				<-release
			}
		}, nil
	}})
	const id = "ses_one"
	s := a.Session(id)
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "first"})
	if !s.Busy() {
		t.Fatal("the run does not hold the session")
	}
	// Wait for the reply to stream, so that the stop below leaves one stored.
	for ev := range events {
		if _, ok := ev.(EventPartStarted); ok {
			break
		}
	}

	if err := s.Send(SendInput{Text: "second"}); !errors.Is(err, ErrBusy) {
		t.Errorf("Send error = %v, want ErrBusy", err)
	}
	if _, err := s.Undo(); !errors.Is(err, ErrBusy) {
		t.Errorf("Undo error = %v, want ErrBusy", err)
	}
	if err := s.DeleteMessage("m1"); !errors.Is(err, ErrBusy) {
		t.Errorf("DeleteMessage error = %v, want ErrBusy", err)
	}
	if busy, err := a.BusySessions(t.Context()); err != nil || !busy[id] {
		t.Errorf("BusySessions = %v, %v; want %s busy", busy, err, id)
	}

	s.Stop()
	close(release)
	if err := s.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if s.Busy() {
		t.Error("the stopped run still holds the session after Wait")
	}
	collectUntilIdle(t, events)
	if msgs := conversation(t, branchOf(t, a.Sessions(), id)); len(msgs) != 2 {
		t.Fatalf("stored %d messages, want the first prompt and its reply only", len(msgs))
	}

	send(t, a, id, SendInput{Text: "second"})
	collectUntilIdle(t, events)
	if msgs := conversation(t, branchOf(t, a.Sessions(), id)); len(msgs) != 4 {
		t.Errorf("stored %d messages, want both prompts and their replies", len(msgs))
	}
}

// TestClose_StopsRunsAndRefusesNewOnes checks that Close stops a run in
// progress and returns only once the run has let go of its session, and that
// no operation starts afterwards.
func TestClose_StopsRunsAndRefusesNewOnes(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	// The stream never ends by itself, so only the stop that Close makes
	// ends the run.
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		return func(yield func(agent.StreamPart, error) bool) {
			for yield(agent.TextDelta{Text: "."}, nil) {
				time.Sleep(time.Millisecond)
			}
		}, nil
	}})
	const id = "ses_close"
	events := a.Subscribe(t.Context())
	send(t, a, id, SendInput{Text: "hi"})
	for ev := range events {
		if _, ok := ev.(EventPartStarted); ok {
			break
		}
	}

	a.Close()
	if op := a.Operation(id); op != nil {
		t.Error("the run still holds the session after Close")
	}
	s := a.Session(id)
	if err := s.Send(SendInput{Text: "again"}); !errors.Is(err, ErrClosed) {
		t.Errorf("Send after Close error = %v, want ErrClosed", err)
	}
	if _, err := s.Undo(); !errors.Is(err, ErrClosed) {
		t.Errorf("Undo after Close error = %v, want ErrClosed", err)
	}
}

// TestSession_Stream checks that Stream runs a send in the caller: it yields
// the run's events in order, from its start to its end, while subscribers
// receive them too, and returns once the run has let go of the session.
func TestSession_Stream(t *testing.T) {
	a, _ := newActorTestApp(t, "hello")
	const id = "ses_stream"
	s := a.Session(id)
	events := a.Subscribe(t.Context())

	var types []EventType
	for ev, err := range s.Stream(SendInput{Text: "hi"}) {
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		if ev.Base().SessionID != id {
			t.Errorf("event %s is of session %q, want %q", ev.EventType(), ev.Base().SessionID, id)
		}
		types = append(types, ev.EventType())
	}

	if s.Busy() {
		t.Error("the run still holds the session after Stream returned")
	}
	if len(types) < 2 || types[0] != TypeAgentStarted || types[len(types)-1] != TypeAgentEnded {
		t.Fatalf("event types = %v, want the run's start first and its end last", types)
	}
	if !slices.Contains(types, TypePartStarted) {
		t.Errorf("event types = %v, want the reply's parts", types)
	}
	if got := eventTypes(collectUntilIdle(t, events)); !slices.Equal(got, types) {
		t.Errorf("subscriber received %v, want %v", got, types)
	}
	if msgs := conversation(t, branchOf(t, a.Sessions(), id)); len(msgs) != 2 {
		t.Errorf("stored %d messages, want the prompt and its reply", len(msgs))
	}
}

// TestSession_StreamErrors checks that a run that cannot start yields only its
// error, and that a failed run ends with its end and then its error.
func TestSession_StreamErrors(t *testing.T) {
	t.Run("busy", func(t *testing.T) {
		a, _ := newActorTestApp(t, "unused")
		const id = "ses_busy_stream"
		op, _, err := a.Claim(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Release(id, op)

		var got []error
		for ev, err := range a.Session(id).Stream(SendInput{Text: "hi"}) {
			if ev != nil {
				t.Errorf("Stream yielded %s, want no event", ev.EventType())
			}
			got = append(got, err)
		}
		if len(got) != 1 || !errors.Is(got[0], ErrBusy) {
			t.Errorf("Stream yielded errors %v, want ErrBusy alone", got)
		}
	})

	t.Run("failed run", func(t *testing.T) {
		a, _ := newActorTestApp(t, "unused")
		a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
			return nil, errors.New("dial failed")
		}})

		var last Event
		var runErr error
		for ev, err := range a.Session("ses_fail_stream").Stream(SendInput{Text: "hi"}) {
			if err != nil {
				runErr = err
				break
			}
			last = ev
		}
		if runErr == nil || !strings.Contains(runErr.Error(), "dial failed") {
			t.Fatalf("Stream error = %v, want the dial failure", runErr)
		}
		if end, ok := last.(EventAgentEnded); !ok || end.Error == nil {
			t.Errorf("event before the error = %+v, want the run's end with its error", last)
		}
	})
}

// TestSession_StreamBreakStopsTheRun checks that leaving the loop early stops
// the run, and that the loop ends only once the run has let go of the
// session, with what it streamed stored.
func TestSession_StreamBreakStopsTheRun(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	// The stream never ends by itself, so only the stop ends the run.
	a.providers = agenttest.NewProviders(t, &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		return func(yield func(agent.StreamPart, error) bool) {
			for yield(agent.TextDelta{Text: "."}, nil) {
				time.Sleep(time.Millisecond)
			}
		}, nil
	}})
	const id = "ses_break"
	s := a.Session(id)

	for ev, err := range s.Stream(SendInput{Text: "hi"}) {
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		if _, ok := ev.(EventPartStarted); ok {
			break
		}
	}

	if s.Busy() {
		t.Error("the run still holds the session after the loop ended")
	}
	if msgs := conversation(t, branchOf(t, a.Sessions(), id)); len(msgs) != 2 {
		t.Errorf("stored %d messages, want the prompt and the partial reply", len(msgs))
	}
}

// TestPlay_StoresItsTurns checks that a script holds the session like any
// run, answers its prompt with its own model and tools, and stores its
// prompt and the replies it streamed before Stop ended it, each with the
// script's model and its usage.
func TestPlay_StoresItsTurns(t *testing.T) {
	a, _ := newActorTestApp(t, "unused")
	const id = "ses_script"
	s := a.Session(id)
	events := a.Subscribe(t.Context())
	calls := 0
	gw := &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) {
		if calls++; calls == 1 {
			return agenttest.ToolCallResponse("call_1", "echo", `{"text":"hi"}`), nil
		}
		return agenttest.Stream(agent.TextDelta{Text: "done"}, agent.Usage{InputTokens: 9, OutputTokens: 2},
			agent.Stop{Reason: agent.StopEndTurn}), nil
	}}
	script := Script{
		Provider: agenttest.Provider{ID: "script", Gateway: gw},
		Variant:  agent.Variant{Provider: "script", Model: "player"},
		Tools: newTools(agent.Tool{Name: "echo", Execute: func(context.Context, map[string]any) (agent.ToolOutput, error) {
			return agent.ToolOutput{Text: "hi"}, nil
		}}),
		Next: func(ctx context.Context, i int) (string, bool) {
			if i > 0 {
				<-ctx.Done()
				return "", false
			}
			return "play", true
		},
	}
	if err := s.Play(script); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(SendInput{Text: "hi"}); !errors.Is(err, ErrBusy) {
		t.Errorf("Send during the script error = %v, want ErrBusy", err)
	}

	var ended []EventMessageEnded
	for ev := range events {
		if e, ok := ev.(EventMessageEnded); ok && e.Message.Role == message.RoleAgent {
			if ended = append(ended, e); len(ended) == 2 {
				break
			}
		}
	}
	s.Stop()
	got := collectUntilIdle(t, events)
	if end := got[len(got)-1].(EventAgentEnded); end.Error != nil {
		t.Fatalf("the script ended with %+v", end.Error)
	}

	msgs := conversation(t, branchOf(t, a.Sessions(), id))
	if text, _ := message.LastPart[message.TextPart](msgs[0].Parts); len(msgs) != 3 || msgs[0].Role != message.RoleUser || text.Text != "play" {
		t.Fatalf("stored %d messages, want the script's prompt and its 2 replies", len(msgs))
	}
	for i, e := range ended {
		stored := msgs[i+1]
		if stored.ID != e.Message.ID || stored.Role != message.RoleAgent {
			t.Errorf("stored message %d = %s %s, want reply %s", i+1, stored.Role, stored.ID, e.Message.ID)
		}
		if e.Message.ParentID == nil || e.Message.CreatedAt.IsZero() {
			t.Errorf("reply %s ended without its parent and creation time", e.Message.ID)
		}
		if e.Message.Provider != "script" || e.Message.Model != "player" || stored.Provider != e.Message.Provider || stored.Model != e.Message.Model {
			t.Errorf("reply %s came from %s/%s, stored %s/%s; want script/player, stored with it",
				e.Message.ID, e.Message.Provider, e.Message.Model, stored.Provider, stored.Model)
		}
	}
	if u := ended[1].Message.Usage(); u.InputTokens != 9 || msgs[2].Usage() != u {
		t.Errorf("last reply usage = %+v, stored %+v; want the script model's, stored with it", u, msgs[2].Usage())
	}
}

// TestSend_RecordsVariant checks that a send records the variant of its
// model, with its option and the level it runs at, on the prompt and the
// reply, in their events and stored, and sends the provider's model ID
// alone to the provider. A model that names no level is recorded at the
// provider's default.
func TestSend_RecordsVariant(t *testing.T) {
	tests := []struct {
		model, want string
	}{
		{model: "provider-a/lab-a/model-a:fast:high", want: "lab-a/model-a:fast:high"},
		{model: "provider-a/lab-a/model-a:xhigh", want: "lab-a/model-a:xhigh"},
		{model: "provider-a/lab-a/model-a", want: "lab-a/model-a:medium"},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			a, gw := newActorTestApp(t, "hello")
			dir := t.TempDir()
			gatewaytest.WriteEntry(t, dir, gatewaytest.Entry{Fetched: time.Now(), Data: catalogDoc(t, variantDoc)})
			a.providers = agent.NewProviders(agent.ProviderOptions{Catalog: catalog.NewStore(gateway.StoreOptions{Dir: dir})}, agenttest.Provider{ID: providerA, Gateway: gw})

			events := a.Subscribe(t.Context())
			send(t, a, "ses_variant", SendInput{Text: "hi", Model: tt.model})
			got := collectUntilIdle(t, events)

			if !slices.Equal(gw.StreamModels, []string{"lab-a/model-a"}) {
				t.Errorf("provider got models %q, want lab-a/model-a", gw.StreamModels)
			}
			// The system message names no model: no model wrote it.
			ended := slices.DeleteFunc(eventsOfType[EventMessageEnded](got), func(e EventMessageEnded) bool {
				return e.Message.Role == message.RoleSystem && e.Message.Model == ""
			})
			if len(ended) != 2 {
				t.Fatalf("got %d message ends, want the prompt's and the reply's", len(ended))
			}
			for _, e := range ended {
				if m := e.Message; m.Provider != providerA || m.Model != tt.want {
					t.Errorf("%v message ended as %s at %s, want %s", m.Role, m.Model, m.Provider, tt.want)
				}
			}
			for _, m := range conversation(t, branchOf(t, a.Sessions(), "ses_variant")) {
				if m.Provider != providerA || m.Model != tt.want {
					t.Errorf("stored %v message as %s at %s, want %s", m.Role, m.Model, m.Provider, tt.want)
				}
			}
		})
	}
}
