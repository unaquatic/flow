package ui

import (
	"errors"
	"fmt"

	"github.com/unaquatic/flow/app"
)

// CompactTag names a compaction in the session tree.
var CompactTag = Tag(string(CommandCompact))

// CompactedText returns what the transcript shows for a compaction that
// removed n tool calls, such as "Compacted 214 tool calls".
func CompactedText(n int) string {
	return "Compacted " + ToolCalls(n)
}

// ToolCalls counts n tool calls, such as "214 tool calls", as the session
// tree's row of a compaction that removed them shows them after its tag.
func ToolCalls(n int) string {
	if n == 1 {
		return "1 tool call"
	}
	return fmt.Sprintf("%d tool calls", n)
}

// HandleCompact runs /compact: it asks the UI to compact the active session,
// as app.Session.Compact does, so that its runs no longer send the tool
// calls of its transcript, or says why it cannot: while a run is in
// progress, and when the transcript is empty.
func (s *Service) HandleCompact() []UIEvent {
	if s.Streaming() {
		return s.ShowToast("A run is already in progress")
	}
	if _, ok := s.ActiveSession(); !ok || s.MessageCount() == 0 {
		return s.ShowToast("Nothing to compact")
	}
	return []UIEvent{EventCompactRequested{}}
}

// CompleteCompact reports how a compaction went, given err, the error it
// failed with, or nil. A compaction that succeeded shows in the transcript it
// published again, as the notice of its message, so it adds nothing.
func (s *Service) CompleteCompact(err error) []UIEvent {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, app.ErrNothingToCompact):
		return s.ShowToast("Nothing to compact")
	case errors.Is(err, app.ErrBusy):
		return s.ShowToast("A run is already in progress")
	}
	return s.ShowErrorToast(fmt.Sprintf("compact failed: %v", err))
}
