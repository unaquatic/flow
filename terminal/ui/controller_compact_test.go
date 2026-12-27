package ui

import (
	"errors"
	"slices"
	"testing"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/app"
)

// compactionMsg returns a stored compaction that removed n tool calls.
func compactionMsg(id, parent message.ID, n int) message.Content {
	m := message.Content{ID: id, Role: message.RoleUser, Parts: []message.ContentPart{app.CompactionPart{DroppedCalls: n}}}
	if parent != "" {
		m.ParentID = &parent
	}
	return m
}

// TestCompactCommand checks that /compact asks the UI to compact the
// session, unless its transcript is empty or a run is in progress, and that
// the UI's report of the compaction shows only its failures.
func TestCompactCommand(t *testing.T) {
	s, _ := newTestService(t)
	s.NewSession()
	if got, want := toasts(s.HandleSubmit("/compact")), []string{"Nothing to compact"}; !slices.Equal(got, want) {
		t.Errorf("/compact on a new session = %q, want %q", got, want)
	}

	s.state.Messages = append(s.state.Messages, userText("u1", "hi"), agentText("a1", "hello"))
	if out := s.HandleSubmit("/compact"); !slices.Contains(out, UIEvent(EventCompactRequested{})) {
		t.Errorf("/compact = %#v, want the compaction requested", out)
	}
	s.state.Running = true
	if got, want := toasts(s.HandleCompact()), []string{"A run is already in progress"}; !slices.Equal(got, want) {
		t.Errorf("/compact during a run = %q, want %q", got, want)
	}
	s.state.Running = false

	for _, tt := range []struct {
		err  error
		want []string
	}{
		{nil, nil},
		{app.ErrNothingToCompact, []string{"Nothing to compact"}},
		{app.ErrBusy, []string{"A run is already in progress"}},
		{errors.New("disk full"), []string{"compact failed: disk full"}},
	} {
		if got := toasts(s.CompleteCompact(tt.err)); !slices.Equal(got, tt.want) {
			t.Errorf("CompleteCompact(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

// TestLoadMessages_Compaction checks that a loaded compaction is a notice
// that counts the calls it removed, keeps its message's ID and role, and
// leaves the reply before it the end of its turn.
func TestLoadMessages_Compaction(t *testing.T) {
	s := &Service{state: &UIState{}}
	s.LoadMessages([]app.Message{
		{Content: treeMsg("u1", "", message.RoleUser, "hi")},
		{Content: treeMsg("a1", "u1", message.RoleAgent, "hello")},
		{Content: compactionMsg("c1", "a1", 1)},
		{Content: treeMsg("u2", "c1", message.RoleUser, "next")},
	})
	msgs := s.state.Messages
	c := msgs[2]
	if c.Notice == nil || c.Notice.Text != "Compacted 1 tool call" || c.ID != "c1" || c.Role != message.RoleUser {
		t.Errorf("compaction = %+v, want a notice of the call it removed", c)
	}
	if !msgs[1].EndsTurn {
		t.Error("the reply before the compaction does not end its turn")
	}
	if n := s.MessageCount(); n != 3 {
		t.Errorf("MessageCount = %d, want the compaction left out", n)
	}
}

// TestLastPrompt_Compaction checks that an undo right after a compaction,
// which moves back over the compaction alone, puts no prompt back in the
// input, while one after a later prompt puts that prompt back.
func TestLastPrompt_Compaction(t *testing.T) {
	compacted := ChatMessageOf(compactionMsg("c1", "a1", 3))
	msgs := []ChatMessage{userText("u1", "fix calc"), agentText("a1", "Fixed."), compacted}
	if got := LastPrompt(msgs); got != "" {
		t.Errorf("LastPrompt after a compaction = %q, want none", got)
	}
	msgs = append(msgs, userText("u2", "now the tests"))
	if got := LastPrompt(msgs); got != "now the tests" {
		t.Errorf("LastPrompt after a later prompt = %q, want it", got)
	}
}

// TestTree_Compaction checks that a compaction's tree row counts the calls
// it removed, holds no prompt, and that choosing it moves the session to it
// rather than before it, as choosing a prompt does; and that the session's
// prompts leave it out.
func TestTree_Compaction(t *testing.T) {
	msgs := []message.Content{
		treeMsg("u1", "", message.RoleUser, "hi"),
		treeMsg("a1", "u1", message.RoleAgent, "hello"),
		compactionMsg("c1", "a1", 214),
		treeMsg("u2", "c1", message.RoleUser, "next"),
	}
	e := NewTreeEntry(msgs[2])
	if !e.Compaction || e.Text != "214 tool calls" || e.Prompt != "" {
		t.Errorf("entry = %+v, want a compaction of 214 calls without a prompt", e)
	}

	s := &Service{state: &UIState{}}
	s.OpenTree(app.Tree{Messages: msgs, Head: "u2"})
	selectID(t, s.state.Tree, "c1")
	if got, want := s.ChooseTreeRow(), []UIEvent{EventBannerHide{}, EventTreeMoveRequested{MessageID: "c1"}}; !sameEvents(got, want) {
		t.Errorf("events = %#v, want a move to the compaction", got)
	}

	if got := slices.Collect(Prompts(msgs)); !slices.Equal(got, []string{"hi", "next"}) {
		t.Errorf("Prompts = %q, want the prompts without the compaction", got)
	}
}
