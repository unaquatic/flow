// Package ui shows transformed replies in the terminal UI, as the terminal
// side of the transform extension: each as text of its reply, under the
// reply's own, with a marker of its own.
package ui

import (
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/extension/transform"
	"github.com/unaquatic/flow/terminal/ui"
)

// Extension shows the transform.TransformPart of a reply as its text. It
// implements ui.TextExtension.
type Extension struct{}

var _ ui.TextExtension = (*Extension)(nil)

// New returns the extension. It shows the parts of stored replies whether or
// not the settings now turn the transform extension on.
func New() *Extension { return &Extension{} }

// NewPartView returns nil: PartText shows the parts.
func (*Extension) NewPartView(message.ContentPart, ui.ViewHost) ui.PartView { return nil }

// NewSegmentView returns nil: the extension shows nothing under the parts of
// a message.
func (*Extension) NewSegmentView(ui.ChatMessage, ui.ViewHost) ui.SegmentView { return nil }

// PartText returns the text of part when it is a transform.TransformPart.
func (*Extension) PartText(part message.ContentPart) (string, bool) {
	p, ok := part.(transform.TransformPart)
	return p.Text, ok
}
