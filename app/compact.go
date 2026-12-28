package app

import (
	"errors"
	"slices"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/extension"
)

// TypeCompaction identifies a CompactionPart.
const TypeCompaction message.ContentType = "compaction"

// CompactionNotice is the text that stands for a compaction in what the runs
// after it send: it leads the prompt that follows the compaction, so that
// the model knows why the tool calls it made before are gone.
const CompactionNotice = "[earlier tool calls were removed to save context]"

// ErrNothingToCompact reports that a compaction would remove no tool call:
// those the session's runs still send are all of tools a compaction keeps.
var ErrNothingToCompact = errors.New("nothing to compact")

// CompactionPart marks where a session was compacted. It is the first part of
// a user message of its own, which Session.Compact stores and which holds no
// prompt: the runs after it send none of the tool calls of the agent
// messages before it, input or output, but those of the tools Kept names, as
// CompactHistory leaves them out. The messages stay stored whole, so the
// transcript shows them, and a move back over the compaction sends them
// again. It is message.Metadata: no provider is sent it.
type CompactionPart struct {
	// ID identifies the part.
	ID message.PartID `json:"id,omitempty"`
	// DroppedCalls counts the tool calls the compaction dropped: those the
	// runs still sent, as the compactions before it left them, of tools
	// KeptTools does not name.
	DroppedCalls int `json:"dropped_calls"`
	// KeptTools names the tools whose calls the compaction kept, those that
	// set agent.Tool.KeepOnCompact as it was stored, sorted.
	KeptTools []string `json:"kept_tools,omitempty"`
}

func init() { message.RegisterPart[CompactionPart](TypeCompaction) }

// PartType returns TypeCompaction.
func (CompactionPart) PartType() message.ContentType { return TypeCompaction }

// PartID returns the part's ID.
func (p CompactionPart) PartID() message.PartID { return p.ID }

// WithID returns a copy of the part with its ID replaced by id.
func (p CompactionPart) WithID(id message.PartID) CompactionPart {
	p.ID = id
	return p
}

// Metadata marks the part as message.Metadata.
func (CompactionPart) Metadata() {}

// CompactionIn returns the CompactionPart among parts, those of a message,
// and reports whether they hold one, which makes the message a compaction.
func CompactionIn(parts []message.ContentPart) (CompactionPart, bool) {
	return message.LastPart[CompactionPart](parts)
}

// compactionOf returns the CompactionPart of m, and reports whether m is a
// compaction: a user message that holds one.
func compactionOf(m message.Content) (CompactionPart, bool) {
	if m.Role != message.RoleUser {
		return CompactionPart{}, false
	}
	return CompactionIn(m.Parts)
}

// CompactHistory returns msgs, a branch of a session from its root, as the
// runs of the session send it. Each compaction leaves out the tool calls of
// the agent messages before it but those of the tools it kept, so a call
// stays only when every compaction after it kept its tool. A reasoning part
// that led to no part left after it in its message goes too, as a provider
// may refuse reasoning without the output it led to, and so does a message
// left with nothing to send but metadata. A compaction itself becomes
// CompactionNotice, at the start of the next prompt after it, or in a user
// message of its own, with the compaction's ID, when a reply comes first or
// nothing follows. The messages before the first compaction and their parts
// are copied where they change, never changed. It returns msgs itself when
// they hold no compaction.
func CompactHistory(msgs []message.Content) []message.Content {
	// keeps[i] holds the tools whose calls msgs[i] keeps, or is nil when no
	// compaction follows msgs[i].
	keeps := make([]map[string]bool, len(msgs))
	var keep map[string]bool
	for i, m := range slices.Backward(msgs) {
		p, ok := compactionOf(m)
		if !ok {
			keeps[i] = keep
			continue
		}
		next := make(map[string]bool, len(p.KeptTools))
		for _, name := range p.KeptTools {
			if keep == nil || keep[name] {
				next[name] = true
			}
		}
		keep = next
	}
	if keep == nil {
		return msgs
	}

	out := make([]message.Content, 0, len(msgs))
	// notice is the compaction whose notice the next prompt is to lead
	// with, or nil.
	var notice *message.Content
	for i, m := range msgs {
		if _, ok := compactionOf(m); ok {
			notice = &msgs[i]
			continue
		}
		if keeps[i] != nil && m.Role == message.RoleAgent {
			parts := compactParts(m.Parts, keeps[i])
			if !slices.ContainsFunc(parts, sends) {
				continue
			}
			m.Parts = parts
		}
		switch {
		case notice == nil || m.Role == message.RoleSystem:
			// A change of tools stored before the next prompt comes before
			// the prompt, so it leaves the notice to the prompt.
		case m.Role == message.RoleUser:
			m.Parts = slices.Concat([]message.ContentPart{noticePart(*notice, CompactionNotice+"\n")}, m.Parts)
			notice = nil
		default:
			out = append(out, noticeMessage(*notice))
			notice = nil
		}
		out = append(out, m)
	}
	if notice != nil {
		out = append(out, noticeMessage(*notice))
	}
	return out
}

// compactParts returns parts, those of an agent message before a
// compaction, without the tool calls of the tools keep does not hold, and
// without each reasoning part that no part left after it, but metadata and
// other reasoning, follows. The slice is new.
func compactParts(parts []message.ContentPart, keep map[string]bool) []message.ContentPart {
	out := make([]message.ContentPart, 0, len(parts))
	// led reports whether a part left after the one at hand sends more than
	// reasoning.
	led := false
	for _, p := range slices.Backward(parts) {
		switch v := p.(type) {
		case message.ToolPart:
			if !keep[v.Name] {
				continue
			}
		case message.ToolUsePart:
			if !keep[v.Name] {
				continue
			}
		case message.ToolResultPart:
			if !keep[v.Name] {
				continue
			}
		case message.ReasoningPart:
			if !led {
				continue
			}
		}
		if _, ok := p.(message.ReasoningPart); !ok && sends(p) {
			led = true
		}
		out = append(out, p)
	}
	slices.Reverse(out)
	return out
}

// sends reports whether p goes to a provider: whether it is no
// message.Metadata.
func sends(p message.ContentPart) bool {
	_, meta := p.(message.Metadata)
	return !meta
}

// noticePart returns the text part of text, CompactionNotice as it is sent,
// that stands for compaction c, with the ID of c's CompactionPart, so that
// each request sends the same part. The notice that leads a prompt ends in a
// line break, as a model reads the text parts of a message back to back, so
// that the prompt's text starts a line of its own.
func noticePart(c message.Content, text string) message.TextPart {
	p, _ := CompactionIn(c.Parts)
	return message.TextPart{ID: p.ID, Text: text}
}

// noticeMessage returns the user message of CompactionNotice alone that
// stands for compaction c, with c's ID and creation time.
func noticeMessage(c message.Content) message.Content {
	return message.Content{
		ID:        c.ID,
		ParentID:  c.ParentID,
		Role:      message.RoleUser,
		Parts:     []message.ContentPart{noticePart(c, CompactionNotice)},
		CreatedAt: c.CreatedAt,
	}
}

// Compactable counts the tool calls of msgs, a branch of a session from its
// root, that a compaction at its end, which keeps the tools kept names,
// would remove: those the runs still send, as CompactHistory leaves them, of
// the other tools.
func Compactable(msgs []message.Content, kept []string) int {
	n := 0
	for _, m := range CompactHistory(msgs) {
		if m.Role != message.RoleAgent {
			continue
		}
		for _, p := range m.Parts {
			if tp, ok := p.(message.ToolPart); ok && !slices.Contains(kept, tp.Name) {
				n++
			}
		}
	}
	return n
}

// Compact compacts the session where its head rests, and reports how many
// tool calls it removed. It stores a compaction below the head, a user
// message of a CompactionPart, as a prompt is stored, so that the runs after
// it send none of the tool calls before it but those of the tools that set
// agent.Tool.KeepOnCompact, as CompactHistory leaves them out. No model is
// asked anything. The extension.PromptHook of each extension adds to the
// compaction as to a prompt, so that a move back over it, such as an undo,
// leaves the workspace as it stood then. The transcript is published again
// once the compaction is stored.
//
// It stores nothing, and reports ErrNothingToCompact, when it would remove
// no call, and the errors of an undo, such as ErrBusy, when it cannot hold
// the session, or ErrOtherProject.
func (s Session) Compact() (int, error) {
	var removed int
	_, err := s.change(func() (MoveResult, error) {
		var err error
		removed, err = s.compact()
		return MoveResult{}, err
	})
	return removed, err
}

// compact stores a compaction below the session's head, as Compact
// describes, and reports how many tool calls it removed. The caller holds
// the session.
func (s Session) compact() (int, error) {
	branch, err := s.app.sessions.Branch(s.ctx, s.id)
	if err != nil {
		return 0, err
	}
	kept := s.app.KeptTools()
	n := Compactable(branch, kept)
	if n == 0 {
		return 0, ErrNothingToCompact
	}
	msg := message.Content{
		ID:    message.NewID(),
		Role:  message.RoleUser,
		Parts: []message.ContentPart{CompactionPart{ID: message.NewPartID(), DroppedCalls: n, KeptTools: kept}},
	}
	sink := agent.PartSink{
		Start: func(message.ContentPart) {},
		End:   func(part message.ContentPart) { msg.Parts = append(msg.Parts, part) },
	}
	p := extension.Prompt{SessionID: s.id, MessageID: msg.ID}
	for hook := range extension.Hooks[extension.PromptHook](s.app.extensions) {
		hook.OnPrompt(s.ctx, p, sink)
	}
	if err := s.app.sessions.AppendMessage(s.ctx, s.id, &msg); err != nil {
		return 0, err
	}
	s.Logger().Info("session compacted", "message", msg.ID, "dropped_calls", n, "kept_tools", kept)
	return n, nil
}
