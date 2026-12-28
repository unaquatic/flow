package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/agent/session"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension"
	"github.com/unaquatic/flow/extension/protocol"
	"github.com/unaquatic/flow/extension/snapshot"
)

// newTwoProjectServer returns a server of a fresh app, the ID of a session
// stored in its project, and the ID of one stored in another project of the
// same data directory.
func newTwoProjectServer(t *testing.T) (ts *httptest.Server, own, other message.SessionID) {
	t.Helper()
	var home string
	ts, a := newTestServerWith(t, func(cfg *config.Config) { home = cfg.HomeDir })
	own, other = "ses_own", "ses_other"
	appendMessages(t, a, own, promptMsg("u1", "here"))

	t.Chdir(t.TempDir())
	b, err := app.New(t.Context(), config.NewService(home), app.Options{Extensions: []extension.Load{protocol.Load, snapshot.Load}})
	if err != nil {
		t.Fatal(err)
	}
	appendMessages(t, b, other, promptMsg("u1", "there"))
	b.Close()
	return ts, own, other
}

// TestSessionListAll checks that GET /session lists the project's sessions,
// that with all=true it lists every project's, each with its own worktree,
// and that it refuses an all that is not a boolean.
func TestSessionListAll(t *testing.T) {
	ts, own, other := newTwoProjectServer(t)

	var listed []session.Session
	if status := doJSON(t, "GET", ts.URL+"/session", nil, &listed); status != http.StatusOK || len(listed) != 1 || listed[0].ID != own {
		t.Fatalf("GET /session = %d %+v, want %s alone", status, listed, own)
	}
	if listed[0].Worktree == "" {
		t.Errorf("GET /session: %s has no worktree", own)
	}

	listed = nil
	if status := doJSON(t, "GET", ts.URL+"/session?all=true", nil, &listed); status != http.StatusOK {
		t.Fatalf("GET /session?all=true: status %d", status)
	}
	ids := make([]message.SessionID, 0, len(listed))
	worktrees := map[string]bool{}
	for _, s := range listed {
		ids = append(ids, s.ID)
		worktrees[s.Worktree] = true
	}
	slices.Sort(ids)
	if want := []message.SessionID{other, own}; !slices.Equal(ids, want) || len(worktrees) != 2 || worktrees[""] {
		t.Errorf("GET /session?all=true = %+v, want %v with a worktree each", listed, want)
	}

	if status, got := doError(t, "GET", ts.URL+"/session?all=maybe", nil); status != http.StatusBadRequest || got.Code != app.CodeInvalidRequest {
		t.Errorf("GET /session?all=maybe = %d %+v, want 400 %s", status, got, app.CodeInvalidRequest)
	}
}

// TestOtherProjectSession checks that a session of another project cannot be
// run, compacted or moved, since each would work in the folder of the
// server's own project: the request is refused before it stores anything or
// touches a file. The session can still be read, titled and deleted.
func TestOtherProjectSession(t *testing.T) {
	var home string
	ts, _ := newTestServerWith(t, func(cfg *config.Config) {
		home = cfg.HomeDir
		cfg.Extensions = map[string]json.RawMessage{} // Snapshots are on, as undo needs them.
	})
	own, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(own, "own.txt"), "own")

	// The other project's session holds a turn that changed other.txt, with
	// the snapshots of its folder that a move resets the workspace to.
	other := t.TempDir()
	t.Chdir(other)
	b, err := app.New(t.Context(), config.NewService(home), app.Options{Extensions: []extension.Load{protocol.Load, snapshot.Load}})
	if err != nil {
		t.Fatal(err)
	}
	snap, ok := extension.Find[*snapshot.Extension](b.Extensions())
	if !ok {
		t.Fatal("the other project's app has no snapshot extension")
	}
	track := func(content string) snapshot.SnapshotPart {
		writeFile(t, filepath.Join(other, "other.txt"), content)
		tree, err := snap.Service.Track(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.SnapshotPart{Tree: tree}
	}
	prompt, reply := promptMsg("u1", "there"), replyMsg("a1", "done")
	prompt.Parts = append(prompt.Parts, track("before"))
	reply.Parts = append(reply.Parts, track("after"))
	appendMessages(t, b, "ses_other", prompt, reply)
	b.Close()
	t.Chdir(own)

	base := ts.URL + "/session/ses_other"
	for _, tt := range []struct {
		path string
		body any
	}{
		{"/undo", nil},
		{"/redo", nil},
		{"/checkout", CheckoutRequest{MessageID: "u1"}},
		{"/navigate", NavigateRequest{MessageID: "u1"}},
		{"/branch", BranchSwitchRequest{MessageID: "u1"}},
		{"/compact", nil},
		{"/message", SendRequest{Text: "hi"}},
		{"/message", SendRequest{Text: "hi", Stream: true}},
		{"/continue", nil},
		{"/continue", ContinueRequest{Stream: true}},
	} {
		if status, got := doError(t, "POST", base+tt.path, tt.body); status != http.StatusConflict || got.Code != app.CodeOtherProject {
			t.Errorf("POST %s %+v = %d %+v, want 409 %s", tt.path, tt.body, status, got, app.CodeOtherProject)
		}
	}
	if data, err := os.ReadFile(filepath.Join(own, "own.txt")); err != nil || string(data) != "own" {
		t.Errorf("own.txt = %q, %v; want it as it was", data, err)
	}
	if _, err := os.Stat(filepath.Join(own, "other.txt")); !os.IsNotExist(err) {
		t.Errorf("other.txt is in the server's folder: %v", err)
	}

	var msgs []json.RawMessage
	if status := doJSON(t, "GET", base+"/message", nil, &msgs); status != http.StatusOK || len(msgs) != 2 {
		t.Errorf("GET /message = %d with %d messages, want the 2 stored", status, len(msgs))
	}
	if status := doJSON(t, "PATCH", base, SessionUpdateRequest{Title: new("there")}, nil); status != http.StatusOK {
		t.Errorf("PATCH = %d, want 200", status)
	}
	if status := doJSON(t, "DELETE", base+"/message/a1", nil, nil); status != http.StatusNoContent {
		t.Errorf("DELETE /message/a1 = %d, want 204", status)
	}
	if status := doJSON(t, "DELETE", base, nil, nil); status != http.StatusNoContent {
		t.Errorf("DELETE = %d, want 204", status)
	}
}

// writeFile writes content to the file at path.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
