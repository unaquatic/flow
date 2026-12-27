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
	// Once reports that no request goes on from this one, whose process so
	// stops once it has answered.
	Once bool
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
	r := &Request{Provider: provider, Model: model, Key: req.CacheKey, Once: req.Once, Tools: req.Tools, Reasoning: req.Reasoning, MaxTokens: req.MaxTokens}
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

// TranscriptAge is how long the transcript of a stopped process is kept for
// a new process to resume: the longest the API keeps a prompt cached, after
// which resuming it saves nothing.
const TranscriptAge = time.Hour

// Session is a process of a conversation, and what it holds: the history
// of the request it last answered, and its response.
type Session struct {
	// Key names the conversation.
	Key string
	// Fingerprint is that of the requests the process was started for.
	Fingerprint string
	// Process is the command, nil while it starts.
	Process *Process
	// Transcript is the path of the conversation's transcript, or empty
	// for none.
	Transcript string
	// Replies are the responses that Transcript holds, in order, each of
	// which a new process can resume the conversation after.
	Replies []Reply

	busy bool
	// history are the digests of the messages of the request the process
	// last answered, or was started for, reply identifies its response, as
	// messages.ReplyDigest does, and awaiting are the IDs of the tool calls
	// the response made, whose results the process waits for.
	history  [][sha256.Size]byte
	reply    string
	awaiting []string
	used     time.Time
	// timer stops the process once it is idle for long, and then removes
	// the transcript once it is old.
	timer *time.Timer
}

// Shared returns those of the session's Replies that r, whose digests are
// digests, goes on from: the history of each is the start of r's.
func (s *Session) Shared(r *Request, digests [][sha256.Size]byte) []Reply {
	same := 0
	for same < min(len(digests), len(s.history)) && digests[same] == s.history[same] {
		same++
	}
	for i, p := range slices.Backward(s.Replies) {
		if p.Len > same+1 || p.Len > len(r.Entries) {
			continue
		}
		if e := r.Entries[p.Len-1]; e.Wire.Role == "assistant" && messages.ReplyDigest(e.Wire) == p.Digest {
			return s.Replies[:i+1]
		}
	}
	return nil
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
// Request.Replay splits it. The process of a request that is Once stops as
// it has answered. Of the others, at most Options.MaxProcesses stay, the
// least recently used idle ones stopped first; an idle process stops after
// Options.IdleTimeout. Sessions is safe for concurrent use.
//
// The transcript a new process resumes starts with what the CLI kept of the
// conversation in that of an earlier process, through the last response the
// two share, as after an undo. The CLI adds reminders of its own to the
// messages it sends the model, and only its transcript tells them: without
// them the history would differ from its first message on from what the API
// has cached, and be paid for in full again. The CLI so keeps a transcript
// of each conversation, which Sessions removes TranscriptAge after its
// process has stopped, or at Close.
type Sessions struct {
	// Options configures the processes.
	Options Options

	mu sync.Mutex
	// sessions are those whose process runs or starts, and stopped those
	// whose process has stopped and whose transcript is still kept.
	sessions, stopped []*Session
	// removals are the transcripts being removed.
	removals sync.WaitGroup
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
		var err error
		if next, err = s.start(ctx, sess, r); err != nil {
			s.drop(sess)
			return nil, err
		}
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

// start starts the process of sess, a new session for r, resuming r's
// history from a transcript when it has one, and returns what r sends it.
func (s *Sessions) start(ctx context.Context, sess *Session, r *Request) (Next, error) {
	l := Launch{Model: r.Model, System: r.System, Tools: r.Tools, Reasoning: r.Reasoning, MaxTokens: r.MaxTokens, Once: r.Once}
	history, prompt := r.Replay()
	var path string
	var replies []Reply
	switch {
	case len(history) > 0:
		var kept []KeptEntry
		kept, replies = s.kept(r)
		if n := len(replies); n > 0 {
			history = history[replies[n-1].Len:]
		}
		var err error
		if l.Resume, path, err = WriteTranscript(s.Options.configDir(), s.Options.Dir, r.Model, kept, history); err != nil {
			return Next{}, err
		}
	case !r.Once:
		l.SessionID = newID()
		path = TranscriptPath(s.Options.configDir(), s.Options.Dir, l.SessionID)
	}
	if r.Once {
		// No process resumes its transcript, which so goes with its own.
		replies = nil
	}
	s.mu.Lock()
	sess.Transcript, sess.Replies, sess.history = path, slices.Clone(replies), r.Digests()
	s.mu.Unlock()
	p, err := StartProcess(ctx, s.Options, l)
	if err != nil {
		return Next{}, err
	}
	s.mu.Lock()
	sess.Process = p
	s.mu.Unlock()
	return Next{Prompt: prompt}, nil
}

// kept returns what the transcripts of r's conversation hold of its
// history: the entries, through the last response that r goes on from, of
// the one that holds the most, and the responses among them. It returns
// none when no transcript holds any.
func (s *Sessions) kept(r *Request) ([]KeptEntry, []Reply) {
	type source struct {
		path    string
		replies []Reply
	}
	var sources []source
	digests := r.Digests()
	s.mu.Lock()
	for _, sess := range slices.Concat(s.sessions, s.stopped) {
		if sess.Key != r.Key || sess.Fingerprint != r.Fingerprint {
			continue
		}
		if shared := sess.Shared(r, digests); len(shared) > 0 {
			sources = append(sources, source{sess.Transcript, slices.Clone(shared)})
		}
	}
	s.mu.Unlock()
	end := func(replies []Reply) int { return replies[len(replies)-1].Len }
	slices.SortStableFunc(sources, func(a, b source) int { return cmp.Compare(end(b.replies), end(a.replies)) })
	for _, src := range sources {
		if entries, replies := KeptEntries(src.path, src.replies); len(replies) > 0 {
			return entries, replies
		}
	}
	return nil, nil
}

// claim returns the idle session that r goes on from, busy, with what r
// sends it, or a new busy session with no process, reporting it fresh,
// stopping the idle sessions beyond the limit. A request that is Once gets a
// new session, and stops none, as its own does not stay.
func (s *Sessions) claim(r *Request) (*Session, Next, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range slices.Clone(s.sessions) {
		if !sess.busy && (sess.Process == nil || !sess.Process.Alive()) {
			s.stop(sess)
		}
	}
	for _, sess := range s.sessions {
		if r.Once || sess.busy || sess.Key != r.Key || sess.Fingerprint != r.Fingerprint {
			continue
		}
		if next, ok := sess.Follow(r); ok {
			sess.busy = true
			if sess.timer != nil {
				sess.timer.Stop()
			}
			return sess, next, false
		}
	}
	sess := &Session{Key: r.Key, Fingerprint: r.Fingerprint, busy: true}
	s.sessions = append(s.sessions, sess)
	if !r.Once {
		s.evict()
	}
	return sess, Next{}, true
}

// evict stops the idle sessions beyond Options.MaxProcesses, the least
// recently used first. s.mu is held.
func (s *Sessions) evict() {
	idle := slices.DeleteFunc(slices.Clone(s.sessions), func(sess *Session) bool { return sess.busy })
	slices.SortStableFunc(idle, func(a, b *Session) int { return a.used.Compare(b.used) })
	over := len(s.sessions) - cmp.Or(s.Options.MaxProcesses, DefaultMaxProcesses)
	for _, sess := range idle[:min(max(over, 0), len(idle))] {
		s.stop(sess)
	}
}

// stop stops the process of sess, and keeps its transcript for
// TranscriptAge when it holds responses to resume the conversation after.
// s.mu is held.
func (s *Sessions) stop(sess *Session) {
	s.sessions = slices.DeleteFunc(s.sessions, func(o *Session) bool { return o == sess })
	if sess.timer != nil {
		sess.timer.Stop()
	}
	if sess.Process != nil {
		sess.Process.Close()
	}
	if len(sess.Replies) == 0 {
		s.forget(sess)
		return
	}
	s.stopped = append(s.stopped, sess)
	sess.timer = time.AfterFunc(TranscriptAge, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if slices.Contains(s.stopped, sess) {
			s.forget(sess)
		}
	})
}

// forget forgets sess, whose process has been stopped, and removes its
// transcript once the process, which may still write to it, has exited.
// s.mu is held.
func (s *Sessions) forget(sess *Session) {
	s.stopped = slices.DeleteFunc(s.stopped, func(o *Session) bool { return o == sess })
	p, path := sess.Process, sess.Transcript
	s.removals.Go(func() {
		if p != nil {
			p.Exited(2 * CloseTimeout)
		}
		removeTranscript(path)
	})
}

// Close kills the processes and removes the transcripts, when no request is
// in progress and none follows.
func (s *Sessions) Close() {
	s.mu.Lock()
	for _, sess := range slices.Concat(s.sessions, s.stopped) {
		if sess.timer != nil {
			sess.timer.Stop()
		}
		if sess.Process != nil {
			sess.Process.Kill()
		}
		s.forget(sess)
	}
	s.sessions = nil
	s.mu.Unlock()
	s.removals.Wait()
}

// drop stops sess, whose turn could not be sent.
func (s *Sessions) drop(sess *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop(sess)
}

// release makes sess idle once it answered r with reply, waiting on the
// tool calls awaiting, or stops it when r is Once, or ok is false: when the
// response failed, or was cut short, so that what the process holds is not
// known.
func (s *Sessions) release(sess *Session, r *Request, ok bool, reply Reply, awaiting []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || r.Once {
		s.stop(sess)
		return
	}
	sess.busy = false
	sess.history, sess.reply, sess.awaiting = r.Digests(), reply.Digest, awaiting
	if reply.UUID != "" {
		sess.Replies = append(sess.Replies, reply)
	}
	sess.used = time.Now()
	sess.timer = time.AfterFunc(cmp.Or(s.Options.IdleTimeout, DefaultIdleTimeout), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !sess.busy && slices.Contains(s.sessions, sess) {
			s.stop(sess)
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
		uuid     string // of the response's last entry in the transcript
		awaiting []string
	)
	defer func() {
		if summary.StopReason != "tool_use" {
			awaiting = nil
		}
		s.release(sess, r, ok, Reply{Len: len(r.Entries) + 1, Digest: summary.Reply, UUID: uuid}, awaiting)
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
		case "assistant":
			if f.ParentToolUseID == "" {
				uuid = f.UUID
			}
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
