package ui_test

import (
	"testing"
	"time"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/flow/extension/transform"
	transformui "github.com/unaquatic/flow/extension/transform/ui"
	"github.com/unaquatic/flow/terminal/ui"
)

// These tests show what the transform extension shows: the transformed text
// of a reply, under the reply's own.

// transformedReply returns reply a1, which ends a turn, and the text the
// transform extension added to it.
func transformedReply() ui.ChatMessage {
	msg := ui.AgentText("a1", "Fixed the divide-by-zero check.")
	msg.Parts = append(msg.Parts,
		message.UsagePart{ID: "a1-usage", Usage: message.Usage{InputTokens: 10}},
		transform.TransformPart{ID: "a1-transform", Text: "Dividing by zero now returns an **error** instead of crashing.\n\n- The tests pass."},
	)
	msg.Worked, msg.EndsTurn = 39*time.Second, true
	return msg
}

// TestTransformFrames draws a reply and its transformed text, each with its
// marker, as the text it is, above the turn's footer: the same whether the
// text comes with a stored reply or is added to one already shown.
func TestTransformFrames(t *testing.T) {
	stored := ui.NewInlineTestUI(t, transformui.New())
	stored.AddMessage(ui.UserText("u1", "fix the divide test"))
	stored.AddMessage(transformedReply())
	ui.AssertTranscriptFrames(t, stored, "agent_transform", 40, 14)

	added := ui.NewInlineTestUI(t, transformui.New())
	added.AddMessage(ui.UserText("u1", "fix the divide test"))
	whole := transformedReply()
	first := whole
	first.Parts = whole.Parts[:1]
	added.AddMessage(first)
	added.Bubble("a1").SetSegmentParts("a1", whole.Parts)
	ui.AssertTranscriptFrames(t, added, "agent_transform", 40, 14)
}

// TestTransformErrorFrames draws the error of a transform that failed, under
// the reply it was to add to, as the error of a failed reply shows, led by
// the extension's name, above a footer that names no failure.
func TestTransformErrorFrames(t *testing.T) {
	u := ui.NewInlineTestUI(t, transformui.New())
	u.AddMessage(ui.UserText("u1", "fix the divide test"))
	msg := ui.AgentText("a1", "Fixed the divide-by-zero check.")
	msg.Error = &app.Error{Code: app.CodeProviderError, Message: "provider-a response error (529)",
		Provider: "provider-a", Status: 529, Body: `{"error":"overloaded"}`}
	msg.ErrorFrom = transform.Name
	msg.Worked, msg.EndsTurn = 39*time.Second, true
	u.AddMessage(msg)
	ui.AssertTranscriptFrames(t, u, "agent_transform_error", 60, 14)
}

// TestTransformTreeEntry checks that the session tree lists what the
// extension added to a reply, a message of its own there, by its text.
func TestTransformTreeEntry(t *testing.T) {
	msg := message.Content{ID: "t1", Role: message.RoleAgent, Type: message.TypeAddition,
		Parts: []message.ContentPart{transform.TransformPart{ID: "p1", Text: "It **works**."}}}
	if got := ui.NewTreeEntry(msg, transformui.New()).Text; got != "It works." {
		t.Errorf("tree lists %q, want the transformed text as plain text", got)
	}
}

// TestTransformExport checks that /export writes the transformed text under
// the reply's own, and that /copy copies the reply's own alone.
func TestTransformExport(t *testing.T) {
	msgs := []ui.ChatMessage{transformedReply()}
	want := "# Tests\n\n## Agent\n\nFixed the divide-by-zero check.\n\nDividing by zero now returns an **error** instead of crashing.\n\n- The tests pass.\n"
	if got := ui.TranscriptMarkdown("Tests", msgs, []ui.Extension{transformui.New()}); got != want {
		t.Errorf("TranscriptMarkdown =\n%s\nwant\n%s", got, want)
	}
	if got, _ := ui.LastReply(msgs); got != "Fixed the divide-by-zero check." {
		t.Errorf("LastReply = %q, want the reply's own text", got)
	}
}
