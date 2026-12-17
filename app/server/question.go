package server

import (
	"encoding/json"
	"net/http"

	"github.com/unaquatic/flow/agent"
)

// handleQuestionList returns the question requests that the session's run
// waits on, as a list of [app.QuestionRequest] that is empty rather than
// null when there are none, as for an idle or unknown session. A client that
// missed their session.question.started events reads them here.
func (s *Server) handleQuestionList(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, s.session(r).Questions())
}

// handleQuestionAnswer answers a question request that the session's run
// waits on, as [app.Session.Answer] does, with 204. A request the session
// does not wait on is answered 404, and answers that do not fit its
// questions 400, which leaves it waiting.
func (s *Server) handleQuestionAnswer(w http.ResponseWriter, r *http.Request) {
	var req AnswerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondInvalid(w, "invalid JSON body")
		return
	}
	if err := s.session(r).Answer(r.PathValue("requestID"), req.Answers); err != nil {
		respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleQuestionDismiss ends a question request that the session's run waits
// on without an answer, as [app.Session.Dismiss] does, with 204, or 404 when
// the session does not wait on it.
func (s *Server) handleQuestionDismiss(w http.ResponseWriter, r *http.Request) {
	if err := s.session(r).Dismiss(r.PathValue("requestID")); err != nil {
		respondErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// AnswerRequest is the body of POST
// /session/{id}/question/{requestID}/answer.
type AnswerRequest struct {
	// Answers are the answers to the request's questions, one per question,
	// in order: the labels of the options picked, one at most unless the
	// question takes several, the text typed, or both. An empty answer, {},
	// leaves its question unanswered.
	Answers []agent.Answer `json:"answers"`
}
