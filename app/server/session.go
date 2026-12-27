package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/agent/session"
	"github.com/unaquatic/flow/app"
)

// handleSessionList returns the project's sessions, or with the all query
// set to true those of every project, newest first, each with the worktree
// of its project, as a list of [session.Session] that is empty rather than
// null when there are none.
func (s *Server) handleSessionList(w http.ResponseWriter, r *http.Request) {
	all := false
	if q := r.URL.Query().Get("all"); q != "" {
		var err error
		if all, err = strconv.ParseBool(q); err != nil {
			respondInvalid(w, fmt.Sprintf("all must be true or false, not %q", q))
			return
		}
	}
	list := s.app.Sessions().ListSessions
	if all {
		list = s.app.Sessions().ListAllSessions
	}
	sessions, err := list(r.Context())
	if err != nil {
		respondErr(w, err)
		return
	}
	if sessions == nil {
		sessions = []session.Session{}
	}
	respondJSON(w, http.StatusOK, sessions)
}

func (s *Server) handleSessionCreate(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusCreated, s.app.Sessions().CreateSession(r.Context()))
}

func (s *Server) handleSessionStatus(w http.ResponseWriter, r *http.Request) {
	busy, err := s.app.BusySessions(r.Context())
	if err != nil {
		respondErr(w, err)
		return
	}
	out := make(map[string]SessionStatusInfo, len(busy))
	for id := range busy {
		out[string(id)] = SessionStatusInfo{Type: "busy"}
	}
	respondJSON(w, http.StatusOK, out)
}

func (s *Server) handleSessionGet(w http.ResponseWriter, r *http.Request) {
	sess, err := s.app.Sessions().Session(r.Context(), sessionID(r))
	if err != nil {
		respondSessionErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, sess)
}

// handleSessionUpdate changes the settings of the session that the body
// names, and answers with the session. A body that names none leaves it as
// it is; an empty title clears it.
func (s *Server) handleSessionUpdate(w http.ResponseWriter, r *http.Request) {
	var req SessionUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondInvalid(w, "invalid JSON body")
		return
	}
	id := sessionID(r)
	var sess *session.Session
	var err error
	if req.Title != nil {
		sess, err = s.app.Session(id).SetTitle(*req.Title)
	} else {
		sess, err = s.app.Sessions().Session(r.Context(), id)
	}
	if err != nil {
		respondSessionErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, sess)
}

func (s *Server) handleSessionDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteSession(r.Context(), sessionID(r)); err != nil {
		respondSessionErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleMessageList returns the messages on the session's active branch, with
// their positions at forks. Unknown sessions, new ones among them, produce an
// empty list.
func (s *Server) handleMessageList(w http.ResponseWriter, r *http.Request) {
	msgs, err := s.session(r).Messages()
	if err != nil {
		respondErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, msgs)
}

func (s *Server) handleMessageSend(w http.ResponseWriter, r *http.Request) {
	var req SendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondInvalid(w, "invalid JSON body")
		return
	}
	if req.Text == "" {
		respondInvalid(w, "text must not be empty")
		return
	}
	id := message.NewID()
	input := app.SendInput{Text: req.Text, Model: req.Model, MessageID: id}
	if req.Stream {
		s.streamSend(w, r, input)
		return
	}
	if err := s.session(r).Send(input); err != nil {
		respondSessionErr(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, SendResponse{MessageID: id})
}

// handleContinue starts a run that picks up from where the transcript ends,
// without a new prompt, as [app.Session.Continue] describes. It answers 202
// at once, or streams the run's events when the request asks to. An empty
// transcript is answered 409.
func (s *Server) handleContinue(w http.ResponseWriter, r *http.Request) {
	var req ContinueRequest
	if err := decodeOptional(r, &req); err != nil {
		respondInvalid(w, "invalid JSON body")
		return
	}
	if req.Stream {
		s.streamRun(w, r, s.session(r).ContinueStream(req.Model))
		return
	}
	if err := s.session(r).Continue(req.Model); err != nil {
		respondSessionErr(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// handleMessageGet returns one message. Its position at a fork is known only
// while it is on the session's active branch.
func (s *Server) handleMessageGet(w http.ResponseWriter, r *http.Request) {
	m, err := s.session(r).Message(message.ID(r.PathValue("messageID")))
	if err != nil {
		respondSessionErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, m)
}

// handleMessageDelete removes a message and every message below it. It is
// refused while the session has an operation in progress.
func (s *Server) handleMessageDelete(w http.ResponseWriter, r *http.Request) {
	err := s.session(r).DeleteMessage(message.ID(r.PathValue("messageID")))
	if err != nil {
		respondSessionErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	s.session(r).Stop()
	w.WriteHeader(http.StatusNoContent)
}

// handleCompact compacts the session where its head rests, as
// app.Session.Compact does, and reports how many tool calls it dropped.
func (s *Server) handleCompact(w http.ResponseWriter, r *http.Request) {
	dropped, err := s.session(r).Compact()
	if err != nil {
		respondSessionErr(w, err)
		return
	}
	respondJSON(w, http.StatusOK, CompactResponse{DroppedCalls: dropped})
}

func (s *Server) handleUndo(w http.ResponseWriter, r *http.Request) {
	moved, err := s.session(r).Undo()
	respondCheckout(w, moved, err)
}

func (s *Server) handleRedo(w http.ResponseWriter, r *http.Request) {
	moved, err := s.session(r).Redo()
	respondCheckout(w, moved, err)
}

func (s *Server) handleCheckout(w http.ResponseWriter, r *http.Request) {
	var req CheckoutRequest
	if err := decodeOptional(r, &req); err != nil {
		respondInvalid(w, "invalid request body")
		return
	}
	moved, err := s.session(r).Checkout(req.MessageID)
	respondCheckout(w, moved, err)
}

// respondCheckout writes a checkout outcome or its mapped failure status. A
// move that changed no file reports an empty list rather than null.
func respondCheckout(w http.ResponseWriter, moved app.MoveResult, err error) {
	if err != nil {
		respondSessionErr(w, err)
		return
	}
	files := moved.Files
	if files == nil {
		files = []app.FileDiff{}
	}
	respondJSON(w, http.StatusOK, CheckoutResponse{Files: files, Checkout: moved.Checkout})
}

// decodeOptional decodes the JSON body of r, which may be left out, into v.
// A body that is empty, however it is sent, leaves v as it is.
func decodeOptional(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// session returns a handle on the session named by the request's path.
func (s *Server) session(r *http.Request) app.Session {
	return s.app.Session(sessionID(r))
}

// sessionID returns the session ID in the request's path.
func sessionID(r *http.Request) message.SessionID {
	return message.SessionID(r.PathValue("id"))
}

// SendRequest is the body of POST /session/{id}/message.
type SendRequest struct {
	// Text is the user prompt.
	Text string `json:"text"`
	// Model is the model to answer with, in "provider/model:option:effort"
	// format, such as "provider-a/lab-a/model-a:fast:high", leaving out the option
	// and the level it does not set. The level is one the catalog lists for the
	// model; a model that names none runs at its default level, the
	// catalog's or else medium, where the catalog lists it for the model. Empty selects the default
	// model, as GET /config reports it.
	Model string `json:"model,omitempty"`
	// Stream answers with the run's events as server-sent events, framed as
	// GET /event frames them, ending once the run has ended, instead of
	// answering 202 at once. Leaving the request early stops the run.
	Stream bool `json:"stream,omitempty"`
}

// ContinueRequest is the body of POST /session/{id}/continue, which may be
// left out.
type ContinueRequest struct {
	// Model is the model to answer with, in the format of
	// SendRequest.Model. Empty selects the default model, as GET /config
	// reports it.
	Model string `json:"model,omitempty"`
	// Stream answers with the run's events as server-sent events, as
	// SendRequest.Stream does.
	Stream bool `json:"stream,omitempty"`
}

// SendResponse acknowledges a queued prompt.
type SendResponse struct {
	// MessageID identifies the queued user message.
	MessageID message.ID `json:"message_id"`
}

// CheckoutRequest names the history point to move to.
type CheckoutRequest struct {
	// MessageID is the first message to hide. Empty selects the latest state.
	MessageID message.ID `json:"message_id,omitempty"`
}

// CompactResponse reports the outcome of POST /session/{id}/compact.
type CompactResponse struct {
	// DroppedCalls counts the tool calls the compaction dropped from what
	// the session's runs send.
	DroppedCalls int `json:"dropped_calls"`
}

// CheckoutResponse reports the outcome of a checkout.
type CheckoutResponse struct {
	// Files contains workspace changes made by the move.
	Files []app.FileDiff `json:"files"`
	// Checkout names what the move checked out, such as the hash of the
	// workspace snapshot it reset the workspace to, or is omitted when it
	// checked out nothing.
	Checkout string `json:"checkout,omitempty"`
}

// SessionStatusInfo is the status returned for one session. Idle sessions are
// not returned.
type SessionStatusInfo struct {
	// Type is "busy".
	Type string `json:"type"`
}

// SessionUpdateRequest is the body of PATCH /session/{id}, which changes the
// settings it names and leaves the others as they are.
type SessionUpdateRequest struct {
	// Title replaces the session title when present. An empty title clears
	// it.
	Title *string `json:"title,omitempty"`
}
