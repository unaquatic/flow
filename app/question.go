package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
)

const (
	// TypeQuestionStarted identifies questions that a tool call of a run
	// put to the user, which wait for an answer.
	TypeQuestionStarted EventType = "session.question.started"
	// TypeQuestionEnded identifies questions that stopped waiting: they
	// were answered or dismissed, or their run stopped.
	TypeQuestionEnded EventType = "session.question.ended"
)

var (
	// ErrNoQuestion reports a question request that the session is not
	// waiting on: one it never asked, or one that has ended.
	ErrNoQuestion = errors.New("no such question")
	// ErrInvalidAnswer reports answers that do not fit the questions, as
	// agent.CheckAnswers tells.
	ErrInvalidAnswer = errors.New("invalid answer")
)

// QuestionRequestIDPrefix starts the ID of every QuestionRequest.
const QuestionRequestIDPrefix = "que_"

// QuestionRequest is the questions that a tool call of a run puts to the
// user, which the run waits on until a client answers or dismisses them, as
// Session.Answer and Session.Dismiss do, or the run stops.
type QuestionRequest struct {
	// ID identifies the request, as Session.Answer and Session.Dismiss
	// name it.
	ID string `json:"id"`
	// MessageID identifies the agent message that holds the tool call.
	MessageID message.ID `json:"message_id"`
	// CallID identifies the tool call, as its tool part names it.
	CallID string `json:"call_id"`
	// Questions are the questions, in order, which the answers follow.
	Questions []agent.Question `json:"questions"`
	// AskedAt is when the call asked them.
	AskedAt time.Time `json:"asked_at"`
}

// QuestionOutcome is how a QuestionRequest ended.
type QuestionOutcome string

const (
	// QuestionAnswered is a request a client answered.
	QuestionAnswered QuestionOutcome = "answered"
	// QuestionDismissed is a request a client dismissed without an answer.
	QuestionDismissed QuestionOutcome = "dismissed"
	// QuestionStopped is a request whose run stopped, or whose app closed,
	// before anyone answered it.
	QuestionStopped QuestionOutcome = "stopped"
)

// EventQuestionStarted reports questions a tool call of a run put to the
// user, which the run waits on. It comes after the call's part turned
// running, and is followed by exactly one EventQuestionEnded, before the
// part ends.
type EventQuestionStarted struct {
	EventBase
	// Request is the questions, with the ID that answers them.
	Request QuestionRequest `json:"request"`
}

func (EventQuestionStarted) EventType() EventType { return TypeQuestionStarted }

// EventQuestionEnded reports that a QuestionRequest stopped waiting, as
// Outcome tells, so that clients close what they show of it.
type EventQuestionEnded struct {
	EventBase
	// RequestID identifies the request.
	RequestID string `json:"request_id"`
	// Outcome is how it ended.
	Outcome QuestionOutcome `json:"outcome"`
	// Answers are the answers, one per question, when it was answered.
	Answers []agent.Answer `json:"answers,omitempty"`
}

func (EventQuestionEnded) EventType() EventType { return TypeQuestionEnded }

// QuestionReply is how a client settled a waiting request: with answers, or
// dismissed.
type QuestionReply struct {
	// Answers are the answers, one per question, unless Dismissed.
	Answers []agent.Answer
	// Dismissed reports that the user declined to answer.
	Dismissed bool
}

// WaitingQuestion is a QuestionRequest that a run of Session waits on, and
// the channel its reply goes to.
type WaitingQuestion struct {
	// Session is the session whose run asked.
	Session message.SessionID
	// Request is what the run asked.
	Request QuestionRequest
	// Reply takes one reply, which the client that takes the request from
	// the app's questions, as App.TakeQuestion takes it, sends.
	Reply chan QuestionReply
}

// Asker returns the agent.Asker of the session's runs, which puts the
// questions of their tool calls to the app's clients, as SessionAsker does,
// or nil when the app was made with Options.NoQuestions, so that a question
// fails at once.
func (s Session) Asker() agent.Asker {
	if s.app.noQuestions {
		return nil
	}
	return SessionAsker{Session: s}
}

// SessionAsker puts the questions of a session's run to the app's clients.
// It publishes through Session, the session that runs, so that a run
// streamed with Session.Stream yields its question events, from the run's
// own goroutine.
type SessionAsker struct {
	// Session is the session that runs.
	Session Session
}

// Ask publishes qs, which call asks, as EventQuestionStarted, and waits until
// a client answers or dismisses them, or ctx ends, which ends the request as
// QuestionStopped and returns ctx's error. It publishes EventQuestionEnded
// however the request ends.
func (q SessionAsker) Ask(ctx context.Context, call agent.ToolCallRef, qs []agent.Question) ([]agent.Answer, error) {
	s := q.Session
	w := &WaitingQuestion{
		Session: s.id,
		Request: QuestionRequest{
			ID:        QuestionRequestIDPrefix + string(message.NewID()),
			MessageID: call.MessageID,
			CallID:    call.CallID,
			Questions: slices.Clone(qs),
			AskedAt:   time.Now().UTC(),
		},
		Reply: make(chan QuestionReply, 1),
	}
	s.app.AddQuestion(w)
	s.Logger().Info("question asked", "request", w.Request.ID, "message", call.MessageID, "call", call.CallID, "questions", len(qs))
	s.publish(EventQuestionStarted{EventBase: s.eventBase(), Request: w.Request})

	var r QuestionReply
	var err error
	select {
	case r = <-w.Reply:
	case <-ctx.Done():
		// A client that took the request just now sends its reply, which
		// wins.
		if _, gone := s.app.TakeQuestion(s.id, w.Request.ID, nil); gone != nil {
			r = <-w.Reply
		} else {
			err = ctx.Err()
		}
	}
	ended := EventQuestionEnded{RequestID: w.Request.ID}
	switch {
	case err != nil:
		ended.Outcome = QuestionStopped
	case r.Dismissed:
		ended.Outcome = QuestionDismissed
		err = agent.ErrDismissed
	default:
		ended.Outcome, ended.Answers = QuestionAnswered, r.Answers
	}
	s.Logger().Info("question ended", "request", w.Request.ID, "outcome", ended.Outcome)
	ended.EventBase = s.eventBase()
	s.publish(ended)
	if err != nil {
		return nil, err
	}
	return r.Answers, nil
}

// AddQuestion records w as a question its session's run waits on.
func (a *App) AddQuestion(w *WaitingQuestion) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.questions == nil {
		a.questions = make(map[string]*WaitingQuestion)
	}
	a.questions[w.Request.ID] = w
}

// TakeQuestion removes request id of session from the questions its run
// waits on, and returns it, once check, when not nil, accepts its request,
// for the caller to send the request's reply. It reports ErrNoQuestion when
// the session waits on no such request, as once another client took it, and
// check's error, leaving the request waiting, when check refuses it.
func (a *App) TakeQuestion(session message.SessionID, id string, check func(QuestionRequest) error) (*WaitingQuestion, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w, ok := a.questions[id]
	if !ok || w.Session != session {
		return nil, fmt.Errorf("%w: %s", ErrNoQuestion, id)
	}
	if check != nil {
		if err := check(w.Request); err != nil {
			return nil, err
		}
	}
	delete(a.questions, id)
	return w, nil
}

// Questions returns the question requests the session's run waits on, oldest
// first: none while it waits on none, as when it is idle. A client that
// missed their EventQuestionStarted, as one that subscribes late, reads
// them here.
func (s Session) Questions() []QuestionRequest {
	s.app.mu.Lock()
	defer s.app.mu.Unlock()
	out := []QuestionRequest{}
	for _, w := range s.app.questions {
		if w.Session == s.id {
			out = append(out, w.Request)
		}
	}
	slices.SortFunc(out, func(a, b QuestionRequest) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Answer answers question request id of the session with answers, one per
// question, in order, which the run's tool call then returns; an answer that
// picks nothing leaves its question unanswered. It reports
// ErrNoQuestion when the session waits on no such request, as once another
// client answered it, and ErrInvalidAnswer, leaving the request waiting,
// when answers do not fit its questions, as agent.CheckAnswers tells. It
// does not hold the session, which the waiting run holds.
func (s Session) Answer(id string, answers []agent.Answer) error {
	w, err := s.app.TakeQuestion(s.id, id, func(r QuestionRequest) error {
		if err := agent.CheckAnswers(r.Questions, answers); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidAnswer, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.Reply <- QuestionReply{Answers: slices.Clone(answers)}
	return nil
}

// Dismiss ends question request id of the session without an answer, which
// the run's tool call reports to the model. It reports ErrNoQuestion when the
// session waits on no such request.
func (s Session) Dismiss(id string) error {
	w, err := s.app.TakeQuestion(s.id, id, nil)
	if err != nil {
		return err
	}
	w.Reply <- QuestionReply{Dismissed: true}
	return nil
}
