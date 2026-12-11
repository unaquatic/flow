package agentsdk

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/extension/protocol/messages"
	"github.com/unaquatic/flow/internal/sse"
)

// ContinuePrompt is the user turn that a new process takes when the history
// it resumes ends with the results of tool calls rather than with a prompt,
// as when a stopped run goes on: the CLI answers only a turn it is sent.
const ContinuePrompt = "Continue."

// Request is an agent.Request as a process takes it.
type Request struct {
	// Provider is the provider's catalog ID, which errors name.
	Provider string
	// Model is the model's ID, as the CLI takes it.
	Model string
	// Key names the request's conversation: its cache key.
	Key string
	// System is the system prompt: the text of the system messages,
	// joined by blank lines.
	System string
	// Tools are the tools the model may call.
	Tools []agent.ToolDefinition
	// Reasoning sets how much the model reasons.
	Reasoning *agent.Reasoning
	// MaxTokens limits the response's output tokens.
	MaxTokens int
	// Entries are the messages of the conversation but its system
	// messages, each that a Messages request sends.
	Entries []Entry
	// Fingerprint identifies what a process of the conversation is started
	// with: the model, the system prompt, the tools, the reasoning and the
	// output limit.
	Fingerprint string
}

// Entry is one message of a conversation, as flow has it and as a Messages
// request sends it, with flow's names of its tools.
type Entry struct {
	// Message is the message as flow has it.
	Message agent.Message
	// Wire is the message as a Messages request sends it.
	Wire messages.Message
}

// NewRequest returns req, a request to model of provider, as a process
// takes it. The request's body fields and headers, which a catalog variant
// sets, have no place in the CLI's requests, and are left out.
func NewRequest(provider, model string, req agent.Request) *Request {
	r := &Request{Provider: provider, Model: model, Key: req.CacheKey, Tools: req.Tools, Reasoning: req.Reasoning, MaxTokens: req.MaxTokens}
	var system []string
	for _, m := range req.Messages {
		if m.Role == message.RoleSystem {
			for _, p := range m.Content {
				if t, ok := p.(message.TextPart); ok && t.Text != "" {
					system = append(system, t.Text)
				}
			}
			continue
		}
		if _, wire := messages.ToMessages([]agent.Message{m}); len(wire) == 1 {
			r.Entries = append(r.Entries, Entry{Message: m, Wire: wire[0]})
		}
	}
	r.System = strings.Join(system, "\n\n")
	data, _ := json.Marshal(map[string]any{
		"model": model, "system": r.System, "tools": r.Tools, "effort": EffortArgs(r.Reasoning), "max_tokens": r.MaxTokens,
	})
	sum := sha256.Sum256(data)
	r.Fingerprint = hex.EncodeToString(sum[:])
	return r
}

// Digests returns the digests of the request's messages, as
// messages.MessageDigest makes them.
func (r *Request) Digests() [][sha256.Size]byte {
	out := make([][sha256.Size]byte, len(r.Entries))
	for i, e := range r.Entries {
		out[i] = messages.MessageDigest(e.Wire)
	}
	return out
}

// Replay splits the conversation of r for a new process: the history the
// process resumes, as a transcript, and the user turn it is then sent. The
// turn is what follows the last response of the history, but the results
// of that response's tool calls, which go in the history, as the CLI drops
// a call without its result from a transcript; or ContinuePrompt, when
// nothing else follows.
func (r *Request) Replay() (history []messages.Message, prompt any) {
	last := -1
	for i, e := range r.Entries {
		if e.Wire.Role == "assistant" {
			last = i
		}
	}
	for _, e := range r.Entries[:last+1] {
		history = append(history, e.Wire)
	}
	var results, rest []messages.ContentBlock
	for _, e := range r.Entries[last+1:] {
		for _, b := range Blocks(e.Wire) {
			if b.Type == "tool_result" {
				results = append(results, b)
			} else {
				rest = append(rest, b)
			}
		}
	}
	if len(results) > 0 {
		history = append(history, messages.Message{Role: "user", Content: results})
	}
	return history, UserContent(rest)
}

// Blocks returns the blocks of m, a message of a request, a text block for
// the text of its compact form.
func Blocks(m messages.Message) []messages.ContentBlock {
	switch c := m.Content.(type) {
	case string:
		return []messages.ContentBlock{{Type: "text", Text: c}}
	case []messages.ContentBlock:
		return c
	}
	return nil
}

// UserContent returns the content of a user turn of blocks: the text of a
// lone text block, the blocks, or ContinuePrompt for none.
func UserContent(blocks []messages.ContentBlock) any {
	switch {
	case len(blocks) == 0:
		return ContinuePrompt
	case len(blocks) == 1 && blocks[0].Type == "text" && blocks[0].CacheControl == nil:
		return blocks[0].Text
	}
	return blocks
}

// Next is what a request sends a process that holds the history before
// it: the results of the tool calls the process waits on, or a new user
// turn.
type Next struct {
	// Results answer the calls of the process's last response.
	Results []message.ToolResultPart
	// Prompt is the user turn's content, a string or blocks, when there
	// are no Results.
	Prompt any
}

// Session is a process of a conversation, and what it holds: the history
// of the request it last answered, and its response.
type Session struct {
	// Key names the conversation.
	Key string
	// Fingerprint is that of the requests the process was started for.
	Fingerprint string
	// Process is the running command, nil while it starts.
	Process *Process

	busy bool
	// history are the digests of the messages of the request the process
	// last answered, reply identifies its response, as
	// messages.ReplyDigest does, and awaiting are the IDs of the tool calls
	// the response made, whose results the process waits for.
	history  [][sha256.Size]byte
	reply    string
	awaiting []string
	used     time.Time
	idle     *time.Timer
}

// Follow returns what r sends the session's process, and reports whether
// r goes on from what the process holds: r holds the history the process
// last answered, then its response, then the results of each tool call the
// response made, alone, when it made any, or else a new prompt, without
// tool results.
func (s *Session) Follow(r *Request) (Next, bool) {
	n := len(s.history)
	if len(r.Entries) < n+2 || !slices.Equal(r.Digests()[:n], s.history) {
		return Next{}, false
	}
	reply := r.Entries[n]
	if reply.Wire.Role != "assistant" || messages.ReplyDigest(reply.Wire) != s.reply {
		return Next{}, false
	}
	var results []message.ToolResultPart
	var rest []messages.ContentBlock
	for _, e := range r.Entries[n+1:] {
		if e.Wire.Role != "user" {
			return Next{}, false
		}
		for _, p := range e.Message.Content {
			if tr, ok := p.(message.ToolResultPart); ok {
				results = append(results, tr)
			}
		}
		for _, b := range Blocks(e.Wire) {
			if b.Type != "tool_result" {
				rest = append(rest, b)
			}
		}
	}
	if len(s.awaiting) > 0 {
		ids := make([]string, len(results))
		for i, tr := range results {
			ids[i] = tr.ToolUseID
		}
		if len(rest) > 0 || !sameSet(ids, s.awaiting) {
			return Next{}, false
		}
		return Next{Results: results}, true
	}
	if len(results) > 0 || len(rest) == 0 {
		return Next{}, false
	}
	return Next{Prompt: UserContent(rest)}, true
}

// sameSet reports whether a and b hold the same strings.
func sameSet(a, b []string) bool {
	a, b = slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))
	return slices.Equal(a, b)
}

// Sessions runs the conversations of the provider's requests, each in a
// process of its own, which it keeps between the requests of the
// conversation. A request goes to an idle process of its conversation whose
// history it goes on from, as Session.Follow finds it, and otherwise to a
// new process, which resumes the request's history from a transcript, as
// Request.Replay splits it. A conversation keeps ProcessesPerConversation
// processes, and all of them together at most Options.MaxProcesses idle
// ones, the oldest stopped first; an idle process stops after
// Options.IdleTimeout. Sessions is safe for concurrent use.
type Sessions struct {
	// Options configures the processes.
	Options Options

	mu       sync.Mutex
	sessions []*Session
}

// NewSessions returns the Sessions of processes that opts configures.
func NewSessions(opts Options) *Sessions { return &Sessions{Options: opts} }

// Len returns how many processes run.
func (s *Sessions) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// Stream sends r to a process of its conversation, which it starts when no
// process holds the history r goes on from, and returns the stream of the
// response: the Messages events the CLI relays, as messages.Events folds
// them, with flow's names of the tools. A response that calls tools ends
// at its end, while the process waits for the calls' results, which the
// next request of the conversation sends. A failure to start the process or
// to send the turn fails Stream; a failure of the response ends the stream,
// and stops the process.
func (s *Sessions) Stream(ctx context.Context, r *Request) (agent.StreamResponse, error) {
	sess, next, fresh := s.claim(r)
	if fresh {
		history, prompt := r.Replay()
		l := Launch{Model: r.Model, System: r.System, Tools: r.Tools, Reasoning: r.Reasoning, MaxTokens: r.MaxTokens}
		if len(history) > 0 {
			id, path, err := WriteTranscript(s.Options.configDir(), s.Options.Dir, r.Model, history)
			if err != nil {
				s.drop(sess)
				return nil, err
			}
			l.Resume, l.Transcript = id, path
		}
		p, err := StartProcess(ctx, s.Options, l)
		if err != nil {
			s.drop(sess)
			return nil, err
		}
		s.mu.Lock()
		sess.Process = p
		s.mu.Unlock()
		next = Next{Prompt: prompt}
	}
	if next.Results != nil {
		sess.Process.Deliver(next.Results)
	} else {
		sess.Process.ForgetResults()
		if err := sess.Process.SendUser(next.Prompt); err != nil {
			s.drop(sess)
			return nil, err
		}
	}
	return func(yield func(agent.StreamPart, error) bool) {
		s.run(ctx, sess, r, yield)
	}, nil
}

// claim returns the idle session that r goes on from, busy, with what r
// sends it, or a new busy session with no process, reporting it fresh,
// stopping the idle sessions beyond the limits.
func (s *Sessions) claim(r *Request) (*Session, Next, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = slices.DeleteFunc(s.sessions, func(sess *Session) bool {
		dead := !sess.busy && (sess.Process == nil || !sess.Process.Alive())
		if dead && sess.Process != nil {
			sess.Process.Close()
		}
		return dead
	})
	for _, sess := range s.sessions {
		if sess.busy || sess.Key != r.Key || sess.Fingerprint != r.Fingerprint {
			continue
		}
		if next, ok := sess.Follow(r); ok {
			sess.busy = true
			if sess.idle != nil {
				sess.idle.Stop()
			}
			return sess, next, false
		}
	}
	sess := &Session{Key: r.Key, Fingerprint: r.Fingerprint, busy: true}
	s.sessions = append(s.sessions, sess)
	s.evict(r.Key)
	return sess, Next{}, true
}

// evict stops the idle sessions beyond ProcessesPerConversation of
// conversation key, those that hold the shortest history first, as they
// cost the least to start again, such as one that titled the session, and
// then those of the least recently used first; and then the idle sessions
// beyond Options.MaxProcesses in all, the least recently used first. s.mu is
// held.
func (s *Sessions) evict(key string) {
	idle := func(match func(*Session) bool, order func(a, b *Session) int) []*Session {
		out := slices.DeleteFunc(slices.Clone(s.sessions), func(sess *Session) bool { return sess.busy || !match(sess) })
		slices.SortStableFunc(out, order)
		return out
	}
	byUse := func(a, b *Session) int { return a.used.Compare(b.used) }
	ofKey := func(sess *Session) bool { return sess.Key == key }
	n := len(slices.DeleteFunc(slices.Clone(s.sessions), func(sess *Session) bool { return !ofKey(sess) }))
	for _, sess := range idle(ofKey, func(a, b *Session) int {
		return cmp.Or(cmp.Compare(len(a.history), len(b.history)), byUse(a, b))
	}) {
		if n <= ProcessesPerConversation {
			break
		}
		s.remove(sess)
		n--
	}
	maxProcs := cmp.Or(s.Options.MaxProcesses, DefaultMaxProcesses)
	for _, sess := range idle(func(*Session) bool { return true }, byUse) {
		if len(s.sessions) <= maxProcs {
			break
		}
		s.remove(sess)
	}
}

// remove stops sess and forgets it. s.mu is held.
func (s *Sessions) remove(sess *Session) {
	s.sessions = slices.DeleteFunc(s.sessions, func(o *Session) bool { return o == sess })
	if sess.idle != nil {
		sess.idle.Stop()
	}
	if sess.Process != nil {
		sess.Process.Close()
	}
}

// drop stops sess and forgets it.
func (s *Sessions) drop(sess *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(sess)
}

// release makes sess idle once it answered r, whose response reply
// identifies, waiting on the tool calls awaiting, or stops it when ok is
// false: when the response failed, or was cut short, so that what the
// process holds is not known.
func (s *Sessions) release(sess *Session, r *Request, ok bool, reply string, awaiting []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		s.remove(sess)
		return
	}
	sess.busy = false
	sess.history, sess.reply, sess.awaiting = r.Digests(), reply, awaiting
	sess.used = time.Now()
	sess.idle = time.AfterFunc(cmp.Or(s.Options.IdleTimeout, DefaultIdleTimeout), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !sess.busy && slices.Contains(s.sessions, sess) {
			s.remove(sess)
		}
	})
}

// run streams the response of the turn sess was sent for r to yield, and
// then releases sess.
func (s *Sessions) run(ctx context.Context, sess *Session, r *Request, yield func(agent.StreamPart, error) bool) {
	var (
		ok       bool
		stopped  bool
		summary  messages.Summary
		awaiting []string
	)
	defer func() {
		if summary.StopReason != "tool_use" {
			awaiting = nil
		}
		s.release(sess, r, ok, summary.Reply, awaiting)
	}()
	ev := &messages.Events{Name: r.Provider, ToolName: ToolName, OnStop: func(sm messages.Summary) { stopped, summary = true, sm }}
	emit := func(p agent.StreamPart, err error) bool {
		if start, isStart := p.(agent.ToolUseStart); isStart {
			awaiting = append(awaiting, start.ID)
		}
		return yield(p, err)
	}
	for {
		f, err := sess.Process.Next(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		switch f.Type {
		case "stream_event":
			if f.ParentToolUseID != "" {
				continue
			}
			var head struct {
				Type string `json:"type"`
			}
			json.Unmarshal(f.Event, &head)
			if ev.Handle(sse.Event{Type: head.Type, Data: string(f.Event)}, emit) {
				continue
			}
			switch {
			case !stopped:
				// An error event, or a consumer that stopped reading.
			case summary.StopReason == "tool_use":
				// The process waits for the calls' results.
				ok = true
			default:
				ok = finish(ctx, sess.Process)
			}
			return
		case "result":
			// The turn ended with no response, as when the CLI fails.
			if f.IsError || f.Subtype != "success" {
				yield(nil, ResultError(r.Provider, f))
				return
			}
			ok = true
			yield(agent.Stop{Reason: agent.StopEndTurn}, nil)
			return
		}
	}
}

// finish reads p's lines until the result that ends the turn whose last
// response has ended, and reports whether the turn ended there, without
// failing: a response the CLI goes on to, as it may after one the output
// limit cut off, is not one the conversation's history holds.
func finish(ctx context.Context, p *Process) bool {
	for {
		f, err := p.Next(ctx)
		if err != nil {
			return false
		}
		switch f.Type {
		case "result":
			return !f.IsError
		case "stream_event":
			if f.ParentToolUseID == "" {
				return false
			}
		}
	}
}

// ResultError returns the error of a result line f that ended a turn in
// failure, which provider's requests made: the errors it names, or its
// text.
func ResultError(provider string, f Frame) error {
	msg := cmp.Or(strings.Join(f.Errors, "; "), f.Result, f.Subtype, "the turn ended without a response")
	return &agent.ResponseError{Provider: provider, Message: msg}
}

// newID returns a new random ID.
func newID() string { return uuid.New().String() }
