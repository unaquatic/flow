package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
)

// callOf returns a completed call of tool name, with input in and output
// out.
func callOf(name, in, out string) message.ToolPart {
	return message.ToolPart{
		ID:     message.NewPartID(),
		CallID: "call_" + name,
		Name:   name,
		State:  message.ToolStateCompleted{Input: json.RawMessage(in), Output: out},
	}
}

// compaction returns the user message of a compaction with ID id that kept
// the tools kept names.
func compaction(id message.ID, kept ...string) message.Content {
	return message.Content{ID: id, Role: message.RoleUser, Parts: []message.ContentPart{
		CompactionPart{ID: message.PartID("part_" + id), DroppedCalls: 1, KeptTools: kept},
	}}
}

// textOf returns a message of role with one text part.
func textOf(id message.ID, role message.Role, text string) message.Content {
	return message.Content{ID: id, Role: role, Parts: []message.ContentPart{message.TextPart{Text: text}}}
}

// partTypes returns the type of each part of m, a tool call's as its
// tool's name.
func partTypes(m message.Content) []string {
	var out []string
	for _, p := range m.Parts {
		if tp, ok := p.(message.ToolPart); ok {
			out = append(out, "tool:"+tp.Name)
			continue
		}
		out = append(out, string(p.PartType()))
	}
	return out
}

// noticeText returns the text of m's first part, the notice of a compaction
// in a message that leads with one, as it is sent, or "" when the part holds
// no text.
func noticeText(m message.Content) string {
	if len(m.Parts) == 0 {
		return ""
	}
	tp, _ := m.Parts[0].(message.TextPart)
	return tp.Text
}

// TestCompactHistory_RemovesTheCallsBeforeACompaction checks that the tool
// calls before a compaction are left out, but those of the tools it kept,
// with the reasoning that led to them alone and the messages left empty,
// while the prompts, the replies' text and what follows the compaction stay.
func TestCompactHistory_RemovesTheCallsBeforeACompaction(t *testing.T) {
	read := callOf("read", `{"path":"calc.go"}`, "package calc")
	todo := callOf("todo", `{"todos":[]}`, "[no todos]")
	msgs := []message.Content{
		textOf("msg_system", message.RoleSystem, "Be brief."),
		textOf("msg_prompt", message.RoleUser, "fix calc"),
		{ID: "msg_read", Role: message.RoleAgent, Parts: []message.ContentPart{
			message.ReasoningPart{Text: "look first"},
			message.TextPart{Text: "Reading the file."},
			message.ReasoningPart{Text: "then read"},
			read,
			message.UsagePart{Usage: message.Usage{InputTokens: 10}},
		}},
		{ID: "msg_only_calls", Role: message.RoleAgent, Parts: []message.ContentPart{
			message.ReasoningPart{Text: "read again"},
			read,
		}},
		{ID: "msg_plan", Role: message.RoleAgent, Parts: []message.ContentPart{
			message.ReasoningPart{Text: "plan"},
			todo,
			read,
		}},
		textOf("msg_answer", message.RoleAgent, "Fixed."),
		compaction("msg_compact", "todo"),
		textOf("msg_next", message.RoleUser, "now the tests"),
		{ID: "msg_after", Role: message.RoleAgent, Parts: []message.ContentPart{read}},
	}
	before := slices.Clone(msgs[2].Parts)

	got := CompactHistory(msgs)

	var ids []message.ID
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	want := []message.ID{"msg_system", "msg_prompt", "msg_read", "msg_plan", "msg_answer", "msg_next", "msg_after"}
	if !slices.Equal(ids, want) {
		t.Fatalf("messages = %v, want %v", ids, want)
	}
	if types := partTypes(got[2]); !slices.Equal(types, []string{"reasoning", "text", "usage"}) {
		t.Errorf("read reply parts = %v, want its reasoning, text and usage, without the call and the reasoning that led to it", types)
	}
	if types := partTypes(got[3]); !slices.Equal(types, []string{"reasoning", "tool:todo"}) {
		t.Errorf("plan reply parts = %v, want the kept todo call and the reasoning that led to it", types)
	}
	next := got[5]
	if len(next.Parts) != 2 || noticeText(next) != CompactionNotice+"\n" || message.PartsText(next.Parts[1:]) != "now the tests" {
		t.Errorf("next prompt = %+v, want the notice on a line of its own and then the prompt", next.Parts)
	}
	if types := partTypes(got[6]); !slices.Equal(types, []string{"tool:read"}) {
		t.Errorf("reply after the compaction = %v, want its call", types)
	}
	if !slices.EqualFunc(msgs[2].Parts, before, func(a, b message.ContentPart) bool { return a.PartID() == b.PartID() && a.PartType() == b.PartType() }) {
		t.Error("CompactHistory changed the parts of a message it was given")
	}
}

// TestCompactHistory_NoticeStandsAlone checks that a compaction that no
// prompt follows, as when a run continues from it, becomes a user message of
// the notice alone, after a change of tools that comes before the prompt.
func TestCompactHistory_NoticeStandsAlone(t *testing.T) {
	read := callOf("read", `{"path":"calc.go"}`, "package calc")
	reply := message.Content{ID: "msg_reply", Role: message.RoleAgent, Parts: []message.ContentPart{message.TextPart{Text: "Reading."}, read}}
	tools := message.Content{ID: "msg_tools", Role: message.RoleSystem, Parts: []message.ContentPart{message.ToolSetPart{}}}

	for _, tc := range []struct {
		name  string
		after []message.Content
		want  []message.ID
	}{
		{"at the end", nil, []message.ID{"msg_reply", "msg_compact"}},
		{"before a reply", []message.Content{textOf("msg_more", message.RoleAgent, "More.")}, []message.ID{"msg_reply", "msg_compact", "msg_more"}},
		{"before a change of tools", []message.Content{tools, textOf("msg_next", message.RoleUser, "next")}, []message.ID{"msg_reply", "msg_tools", "msg_next"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := append([]message.Content{reply, compaction("msg_compact")}, tc.after...)
			got := CompactHistory(msgs)
			var ids []message.ID
			for _, m := range got {
				ids = append(ids, m.ID)
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("messages = %v, want %v", ids, tc.want)
			}
			for _, m := range got {
				if m.Role == message.RoleUser {
					// The notice ends in a line break only when a prompt
					// follows it in the message.
					want := CompactionNotice
					if len(m.Parts) > 1 {
						want += "\n"
					}
					if text := noticeText(m); text != want {
						t.Errorf("user message %s leads with %q, want %q", m.ID, text, want)
					}
				}
				if slices.ContainsFunc(m.Parts, func(p message.ContentPart) bool { _, ok := p.(CompactionPart); return ok }) {
					t.Errorf("message %s still holds the compaction part", m.ID)
				}
			}
		})
	}
}

// TestCompactHistory_KeepsWhatEveryLaterCompactionKept checks that a call
// stays only when every compaction after it kept its tool, and that each
// compaction leads the prompt after it with a notice.
func TestCompactHistory_KeepsWhatEveryLaterCompactionKept(t *testing.T) {
	early := message.Content{ID: "msg_early", Role: message.RoleAgent, Parts: []message.ContentPart{
		message.TextPart{Text: "Planning."}, callOf("todo", `{}`, "a"), callOf("question", `{}`, "yes"),
	}}
	middle := message.Content{ID: "msg_middle", Role: message.RoleAgent, Parts: []message.ContentPart{
		message.TextPart{Text: "Again."}, callOf("todo", `{}`, "b"), callOf("read", `{}`, "x"),
	}}
	msgs := []message.Content{
		textOf("msg_first", message.RoleUser, "one"), early,
		compaction("msg_compact1", "question", "todo"),
		textOf("msg_second", message.RoleUser, "two"), middle,
		compaction("msg_compact2", "todo"),
		textOf("msg_third", message.RoleUser, "three"),
	}
	got := CompactHistory(msgs)
	if len(got) != 5 {
		t.Fatalf("got %d messages, want the three prompts and two replies", len(got))
	}
	if types := partTypes(got[1]); !slices.Equal(types, []string{"text", "tool:todo"}) {
		t.Errorf("early reply = %v, want the todo call alone, which both compactions kept", types)
	}
	if types := partTypes(got[3]); !slices.Equal(types, []string{"text", "tool:todo"}) {
		t.Errorf("middle reply = %v, want the todo call alone", types)
	}
	for _, i := range []int{2, 4} {
		if text := noticeText(got[i]); text != CompactionNotice+"\n" {
			t.Errorf("prompt %s leads with %q, want the notice", got[i].ID, text)
		}
	}
	if text := message.PartsText(got[0].Parts); text != "one" {
		t.Errorf("first prompt = %q, want it as it was", text)
	}
}

// TestCompactHistory_ReturnsMessagesWithoutACompaction checks that a branch
// without a compaction goes as it is.
func TestCompactHistory_ReturnsMessagesWithoutACompaction(t *testing.T) {
	msgs := []message.Content{textOf("msg_prompt", message.RoleUser, "hi"), toolReply("msg_tools", message.ToolStateCompleted{Input: readInput})}
	if got := CompactHistory(msgs); &got[0] != &msgs[0] || len(got) != len(msgs) {
		t.Error("CompactHistory copied a branch that holds no compaction")
	}
}

// TestCompactable_CountsTheCallsStillSent checks that a compaction counts
// the calls the runs still send, of the tools it does not keep.
func TestCompactable_CountsTheCallsStillSent(t *testing.T) {
	msgs := []message.Content{
		textOf("msg_first", message.RoleUser, "one"),
		{ID: "msg_early", Role: message.RoleAgent, Parts: []message.ContentPart{callOf("read", `{}`, "x"), callOf("todo", `{}`, "a")}},
	}
	if n := Compactable(msgs, []string{"todo"}); n != 1 {
		t.Errorf("Compactable = %d, want the read call", n)
	}
	if n := Compactable(msgs, nil); n != 2 {
		t.Errorf("Compactable keeping nothing = %d, want both calls", n)
	}
	msgs = append(msgs, compaction("msg_compact", "todo"))
	if n := Compactable(msgs, []string{"todo"}); n != 0 {
		t.Errorf("Compactable after a compaction = %d, want none left", n)
	}
	msgs = append(msgs, textOf("msg_second", message.RoleUser, "two"),
		message.Content{ID: "msg_late", Role: message.RoleAgent, Parts: []message.ContentPart{callOf("bash", `{}`, "ok")}})
	if n := Compactable(msgs, []string{"todo"}); n != 1 {
		t.Errorf("Compactable of a later call = %d, want the bash call", n)
	}
}

// TestSessionCompact_StoresACompactionThatRunsSendWithoutTheCalls checks
// that Compact stores a compaction at the head, with the calls it removed
// and the tools it kept, publishes the transcript, and that the next run
// sends the prompts and replies without the calls but the kept ones, with
// the notice before the next prompt.
func TestSessionCompact_StoresACompactionThatRunsSendWithoutTheCalls(t *testing.T) {
	a, gw := newActorTestApp(t, "done")
	a.tools.Register(agent.Tool{Name: "read", Schema: agent.InputSchema{Type: "object"}})
	a.tools.Register(agent.Tool{Name: "todo", Schema: agent.InputSchema{Type: "object"}, KeepOnCompact: true})
	const id message.SessionID = "ses_compact"
	for _, m := range []message.Content{
		textOf("msg_prompt", message.RoleUser, "fix calc"),
		{ID: "msg_calls", Role: message.RoleAgent, Parts: []message.ContentPart{
			message.TextPart{Text: "Reading."},
			callOf("read", `{"path":"calc.go"}`, "package calc"),
			callOf("todo", `{"todos":[]}`, "[no todos]"),
		}},
		textOf("msg_answer", message.RoleAgent, "Fixed."),
	} {
		appendMessage(t, a.sessions, id, &m)
	}

	events := a.Subscribe(t.Context())
	removed, err := a.Session(id).Compact()
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if removed != 1 {
		t.Errorf("Compact removed %d calls, want the read call", removed)
	}
	if ev := <-events; ev.EventType() != TypeSessionLoaded {
		t.Errorf("Compact published %s, want the transcript", ev.EventType())
	}

	branch := branchOf(t, a.sessions, id)
	last := branch[len(branch)-1]
	part, ok := CompactionIn(last.Parts)
	if !ok || last.Role != message.RoleUser {
		t.Fatalf("branch ends with %+v, want the compaction", last)
	}
	if part.DroppedCalls != 1 || !slices.Equal(part.KeptTools, []string{"todo"}) {
		t.Errorf("compaction = %+v, want one call removed and todo kept", part)
	}
	if p := last.ParentID; p == nil || *p != "msg_answer" {
		t.Errorf("compaction parent = %v, want the answer it follows", p)
	}

	if err := a.Session(id).Send(SendInput{Text: "now the tests"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	collectUntilIdle(t, events)
	sent := gw.StreamCalls[0]
	var names []string
	for _, m := range sent {
		for _, p := range m.Content {
			if u, ok := p.(message.ToolUsePart); ok {
				names = append(names, u.Name)
			}
		}
	}
	if !slices.Equal(names, []string{"todo"}) {
		t.Errorf("sent the calls of %v, want todo's alone", names)
	}
	prompt := sent[len(sent)-1]
	var texts []string
	for _, p := range prompt.Content {
		if tp, ok := p.(message.TextPart); ok {
			texts = append(texts, tp.Text)
		}
	}
	if !slices.Equal(texts, []string{CompactionNotice + "\n", "now the tests"}) {
		t.Errorf("sent the prompt's text parts %q, want the notice on a line of its own and then the prompt", texts)
	}
	if !slices.ContainsFunc(sent, func(m agent.Message) bool { return m.TextContent() == "Reading." }) {
		t.Error("the reply's text was not sent")
	}

	if _, err := a.Session(id).Compact(); !errors.Is(err, ErrNothingToCompact) {
		t.Errorf("Compact again = %v, want ErrNothingToCompact", err)
	}
}

// TestSessionCompact_NothingToCompact checks that a transcript without a
// call to remove stores no compaction.
func TestSessionCompact_NothingToCompact(t *testing.T) {
	a, _ := newActorTestApp(t, "done")
	const id message.SessionID = "ses_compact_none"
	appendMessage(t, a.sessions, id, new(textOf("msg_prompt", message.RoleUser, "hi")))
	appendMessage(t, a.sessions, id, new(textOf("msg_reply", message.RoleAgent, "Hello.")))

	if _, err := a.Session(id).Compact(); !errors.Is(err, ErrNothingToCompact) {
		t.Fatalf("Compact = %v, want ErrNothingToCompact", err)
	}
	if n := len(branchOf(t, a.sessions, id)); n != 2 {
		t.Errorf("branch holds %d messages, want no compaction stored", n)
	}
	if _, err := a.Session("ses_compact_missing").Compact(); !errors.Is(err, ErrNothingToCompact) {
		t.Errorf("Compact of a session not stored = %v, want ErrNothingToCompact", err)
	}
}

// TestUndo_UndoesACompactionAndKeepsTheWorkspace checks that an undo right
// after a compaction moves back over the compaction alone, and leaves the
// workspace as it stood when compacted, edits made outside the session
// since the last turn included.
func TestUndo_UndoesACompactionAndKeepsTheWorkspace(t *testing.T) {
	w, worktree := newTestSession(t, "ses_undo_compact")
	w.app.tools = agent.NewTools()
	seedTurn(t, w, worktree, "edit", map[string]string{"a.txt": "v1"})
	appendMessage(t, w.app.sessions, w.id, new(toolReply("msg_tools", message.ToolStateCompleted{Input: readInput, Output: "v1"})))
	if err := os.WriteFile(filepath.Join(worktree, "a.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := w.Compact(); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if _, err := w.Undo(); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if got := readFile(t, worktree, "a.txt"); got != "outside" {
		t.Errorf("a.txt = %q after the undo, want the workspace as it was compacted", got)
	}
	branch := branchOf(t, w.app.sessions, w.id)
	if last := branch[len(branch)-1]; last.ID != "msg_tools" {
		t.Errorf("head = %s after the undo, want the reply the compaction followed", last.ID)
	}
}
