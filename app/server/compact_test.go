package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/unaquatic/flow/agent/message"
)

// TestCompact checks that POST /session/{id}/compact compacts the session,
// reports the tool calls it dropped, and that the stored compaction reads
// back as a message of a compaction part; and that compacting again finds
// nothing to drop.
func TestCompact(t *testing.T) {
	ts, a := newTestServerApp(t)
	sess := createSession(t, ts)
	call := message.ToolPart{CallID: "call_1", Name: "bash", State: message.ToolStateCompleted{
		Input: json.RawMessage(`{"command":"go test ./..."}`), Output: "ok",
	}}
	appendMessages(t, a, sess.ID, promptMsg("u1", "run the tests"),
		message.Content{ID: "a1", Role: message.RoleAgent, Parts: []message.ContentPart{message.TextPart{Text: "They pass."}, call}})

	url := ts.URL + "/session/" + string(sess.ID) + "/compact"
	var got CompactResponse
	if status := doJSON(t, "POST", url, nil, &got); status != http.StatusOK || got.DroppedCalls != 1 {
		t.Fatalf("compact = %d %+v, want 200 and one call dropped", status, got)
	}

	var msgs []struct {
		Role  string `json:"role"`
		Parts []struct {
			Type         string `json:"type"`
			DroppedCalls int    `json:"dropped_calls"`
		} `json:"parts"`
	}
	if status := doJSON(t, "GET", ts.URL+"/session/"+string(sess.ID)+"/message", nil, &msgs); status != http.StatusOK {
		t.Fatalf("messages status = %d", status)
	}
	last := msgs[len(msgs)-1]
	if len(msgs) != 3 || last.Role != "user" || len(last.Parts) == 0 || last.Parts[0].Type != "compaction" || last.Parts[0].DroppedCalls != 1 {
		t.Errorf("messages end with %+v, want the compaction", last)
	}

	if status := doJSON(t, "POST", url, nil, nil); status != http.StatusConflict {
		t.Errorf("compact again = %d, want %d", status, http.StatusConflict)
	}
}
