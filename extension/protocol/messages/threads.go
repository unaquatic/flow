package messages

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/agent/request"
	"github.com/unaquatic/flow/extension/protocol/internal/post"
)

// ThreadsBeta is the beta that turns on message threads: the API keeps a
// conversation for a short time, so that each request after the first
// sends only the messages that are new since the response before it.
const ThreadsBeta = "message-threads-2026-08-12"

// The error codes, in error.details.error_code of an error response, that
// the requests of a thread fail with.
const (
	// ThreadNotFound reports a thread the API can no longer continue, as
	// one that expired.
	ThreadNotFound = "thread_not_found"
	// ThreadAlreadyContinued reports a response that a request continued
	// before.
	ThreadAlreadyContinued = "thread_already_continued"
	// ThreadContinueInFlight reports a response that another request is
	// continuing.
	ThreadContinueInFlight = "thread_continue_in_flight"
	// ThreadFingerprintMismatch reports a fixed field that differs from the
	// value the thread was created with.
	ThreadFingerprintMismatch = "thread_fingerprint_mismatch"
	// ThreadUnsupportedRequest reports a request that uses a feature, or
	// comes from an organization, that threads do not support.
	ThreadUnsupportedRequest = "thread_unsupported_request"
)

// MaxThreadBreakpoints is the most cache_control breakpoints a request of a
// thread may carry, the top-level one included.
const MaxThreadBreakpoints = 4

// ThreadMaxAge is how long after the response that last extended a thread
// Threads tries to continue it: the longest the API keeps one. A thread
// often ends sooner, which the continue request finds out.
const ThreadMaxAge = time.Hour

// ThreadsPerConversation is how many threads Threads keeps for one
// conversation, the newest ones: a conversation's requests may make more
// than one, such as the request that titles a session beside its turns.
const ThreadsPerConversation = 4

// ThreadFixedFields are the body fields that every request of a thread
// sends with the values the request that created it sent, or none of them,
// beside the create-only system and tools, which ThreadCreateOnly names.
var ThreadFixedFields = []string{
	"model", "tool_choice", "thinking", "mcp_servers", "context_management",
	"output_config", "container", "cache_control", "fallbacks",
}

// ThreadCreateOnly are the body fields that only the request that creates
// a thread sends: the thread keeps them.
var ThreadCreateOnly = []string{"system", "tools"}

// Thread is a message thread the API holds: the conversation of the request
// that last extended it, and the response the API stored for it.
type Thread struct {
	// ID is the ID of the response the thread last stored, which the next
	// request continues from.
	ID string
	// Fingerprint identifies the create-only and fixed fields of the
	// thread and its betas, which the requests that continue it keep, as
	// threadFingerprint makes it.
	Fingerprint string
	// Messages are the digests of the request messages the thread holds
	// before its last response, each the SHA-256 of the message's JSON.
	Messages [][sha256.Size]byte
	// Reply identifies the last response, as ReplyDigest makes it of the
	// message that sends the response back.
	Reply string
	// Used is when the API stored the last response.
	Used time.Time
}

// Threads keeps the message threads of the conversations of the clients
// that share it, for each conversation by its key, and the conversations
// whose requests the API took only without one. The Client of each request
// is made anew, so the threads outlive it here. A Threads is safe for
// concurrent use; the zero Threads is ready to use.
type Threads struct {
	// Now returns the current time. Nil is time.Now.
	Now func() time.Time

	mu      sync.Mutex
	threads map[string][]Thread
	// unthreaded holds when the API last refused a thread to each
	// conversation.
	unthreaded map[string]time.Time
}

// NewThreads returns an empty Threads.
func NewThreads() *Threads { return &Threads{} }

// now returns the current time, as Now reports it.
func (t *Threads) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// Take removes from conversation key the thread whose conversation msgs,
// the messages of a request, go on, and returns it with the index of the
// first message of msgs that is new to it. msgs go on a thread when the
// fingerprints match and msgs hold the thread's messages, then the reply it
// stored, as ReplyDigest identifies it, then at least one more message, the
// first a user turn. It reports false when no thread of key matches. The
// caller continues the thread or loses it: the API continues each response
// once.
func (t *Threads) Take(key, fingerprint string, msgs []Message) (Thread, int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	digests := make([][sha256.Size]byte, 0, len(msgs))
	for _, m := range msgs {
		digests = append(digests, MessageDigest(m))
	}
	for i, th := range slices.Backward(t.threads[key]) {
		n := len(th.Messages)
		if th.Fingerprint != fingerprint || len(msgs) < n+2 || !slices.Equal(digests[:n], th.Messages) {
			continue
		}
		reply, next := msgs[n], msgs[n+1]
		if reply.Role != Role(message.RoleAgent) || ReplyDigest(reply) != th.Reply || next.Role != Role(message.RoleUser) {
			continue
		}
		t.threads[key] = slices.Delete(t.threads[key], i, i+1)
		return th, n + 1, true
	}
	return Thread{}, 0, false
}

// Put keeps th as a thread of conversation key, its newest, dropping its
// oldest past ThreadsPerConversation.
func (t *Threads) Put(key string, th Thread) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	if t.threads == nil {
		t.threads = make(map[string][]Thread)
	}
	ths := append(t.threads[key], th)
	t.threads[key] = ths[max(0, len(ths)-ThreadsPerConversation):]
}

// Unthread records that the API refused a thread to conversation key, so
// that its requests go without one for ThreadMaxAge.
func (t *Threads) Unthread(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unthreaded == nil {
		t.unthreaded = make(map[string]time.Time)
	}
	t.unthreaded[key] = t.now()
	delete(t.threads, key)
}

// Unthreaded reports whether the API refused a thread to conversation key
// within ThreadMaxAge.
func (t *Threads) Unthreaded(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	_, ok := t.unthreaded[key]
	return ok
}

// Len returns how many threads Threads keeps for conversation key.
func (t *Threads) Len(key string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	return len(t.threads[key])
}

// prune drops the threads and refusals older than ThreadMaxAge. t.mu is
// held.
func (t *Threads) prune() {
	cutoff := t.now().Add(-ThreadMaxAge)
	for key, ths := range t.threads {
		ths = slices.DeleteFunc(ths, func(th Thread) bool { return th.Used.Before(cutoff) })
		if len(ths) == 0 {
			delete(t.threads, key)
		} else {
			t.threads[key] = ths
		}
	}
	maps.DeleteFunc(t.unthreaded, func(_ string, at time.Time) bool { return at.Before(cutoff) })
}

// MessageDigest returns the SHA-256 of m as the request sends it, in JSON.
func MessageDigest(m Message) [sha256.Size]byte {
	data, err := json.Marshal(m)
	if err != nil {
		// A message that does not encode fails the request anyway; its
		// digest matches none.
		return [sha256.Size]byte{}
	}
	return sha256.Sum256(data)
}

// ReplyDigest identifies the response that m, an assistant message of a
// request, sends back: the text of its text blocks and the IDs of its tool
// calls, in order. Its reasoning is left out, as the stream of a response
// gives it in parts that the request may send back otherwise. Summary.Reply
// identifies the response the same way as it streams.
func ReplyDigest(m Message) string {
	var b strings.Builder
	switch c := m.Content.(type) {
	case string:
		b.WriteString(c)
	case []ContentBlock:
		for _, blk := range c {
			writeDigest(&b, blk.Type, blk.Text, blk.ID)
		}
	}
	return b.String()
}

// writeDigest adds a block of type typ, of text or of tool call id, to the
// digest b builds, as ReplyDigest and Summary.Reply write it.
func writeDigest(b *strings.Builder, typ, text, id string) {
	switch typ {
	case "text":
		b.WriteString(text)
	case "tool_use":
		b.WriteString("\x00tool_use:" + id + "\x00")
	}
}

// Continuable reports whether the API stores a response that stopped for
// reason, so that a thread goes on from it: one that ended its turn or
// made tool calls. A response the output limit cut off may end in a tool
// call cut short, which the API does not store, and a refused one is not
// to be continued.
func Continuable(reason string) bool {
	switch reason {
	case "end_turn", "tool_use", "stop_sequence":
		return true
	}
	return false
}

// ThreadErrorCode returns the error code of a failed request of a thread,
// error.details.error_code of the error response err reports, or "" when
// it has none.
func ThreadErrorCode(err error) string {
	re, ok := errors.AsType[*agent.ResponseError](err)
	if !ok || re.ResponseBody == "" {
		return ""
	}
	var body struct {
		Error struct {
			Details struct {
				ErrorCode string `json:"error_code"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(re.ResponseBody), &body) != nil {
		return ""
	}
	return body.Error.Details.ErrorCode
}

// ThreadReplayable reports whether a request that continued a thread and
// failed with err goes again as one that creates a thread, with the whole
// conversation: the API no longer has the thread, or cannot continue the
// response the request continued.
func ThreadReplayable(err error) bool {
	switch ThreadErrorCode(err) {
	case ThreadNotFound, ThreadAlreadyContinued, ThreadContinueInFlight, ThreadFingerprintMismatch:
		return true
	}
	return false
}

// ThreadUnsupported reports whether the API refused a request with err for
// its thread, so that it goes again without one: with the code of an
// unsupported request, or as a bad request about its thread that names no
// code.
func ThreadUnsupported(err error) bool {
	if ThreadErrorCode(err) == ThreadUnsupportedRequest {
		return true
	}
	re, ok := errors.AsType[*agent.ResponseError](err)
	return ok && re.StatusCode == http.StatusBadRequest && ThreadErrorCode(err) == "" &&
		strings.HasPrefix(strings.ToLower(re.Message), "thread")
}

// threadFingerprint returns the fingerprint of a request whose body is body
// and whose betas, in its beta header, are betas: its create-only and
// fixed fields, and its betas as a set, which every request of a thread
// keeps.
func threadFingerprint(body map[string]any, betas string) string {
	fields := make(map[string]any, len(ThreadFixedFields)+len(ThreadCreateOnly)+1)
	for _, k := range slices.Concat(ThreadFixedFields, ThreadCreateOnly) {
		if v, ok := body[k]; ok {
			fields[k] = v
		}
	}
	var set []string
	for b := range strings.SplitSeq(betas, ",") {
		if b = strings.TrimSpace(b); b != "" {
			set = append(set, b)
		}
	}
	slices.Sort(set)
	fields["betas"] = slices.Compact(set)
	data, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	return string(data)
}

// breakpoints returns how many cache_control breakpoints body carries: the
// top-level one, and those of its system and message blocks.
func breakpoints(body map[string]any) int {
	n := 0
	if _, ok := body["cache_control"]; ok {
		n++
	}
	system, _ := body["system"].([]ContentBlock)
	for _, b := range system {
		if b.CacheControl != nil {
			n++
		}
	}
	msgs, _ := body["messages"].([]Message)
	for _, m := range msgs {
		blocks, _ := m.Content.([]ContentBlock)
		for _, b := range blocks {
			if b.CacheControl != nil {
				n++
			}
		}
	}
	return n
}

// ThreadPlan is how one request goes in a message thread: the body that
// creates a thread, and the thread it continues, when there is one.
type ThreadPlan struct {
	// Threads keeps the threads of the request's conversation.
	Threads *Threads
	// Key identifies the request's conversation.
	Key string
	// Fingerprint is the request's, as threadFingerprint makes it.
	Fingerprint string
	// Body is the request's body, without a thread, which the request
	// sends as it is when the API refuses it a thread.
	Body map[string]any
	// Messages are the request's messages, the whole conversation.
	Messages []Message
	// Continued is the thread the request continues, or nil when it
	// creates one.
	Continued *Thread
	// New is the index in Messages of the first message new to Continued.
	New int
}

// PlanThread returns how a request of conversation key, whose body is
// body and whose beta header holds betas, goes in a thread of threads: on
// the thread of key that its conversation goes on, as Threads.Take finds
// it, or in a new one. It returns nil, for the request to go without a
// thread, when the API refused one to the conversation, or when the
// request carries more cache_control breakpoints than a thread takes.
func PlanThread(threads *Threads, key string, body map[string]any, betas string) *ThreadPlan {
	if threads == nil || key == "" || threads.Unthreaded(key) || breakpoints(body) > MaxThreadBreakpoints {
		return nil
	}
	msgs, _ := body["messages"].([]Message)
	p := &ThreadPlan{Threads: threads, Key: key, Fingerprint: threadFingerprint(body, betas), Body: body, Messages: msgs}
	if th, n, ok := threads.Take(key, p.Fingerprint, msgs); ok {
		p.Continued, p.New = &th, n
	}
	return p
}

// CreateBody returns the body of the request that creates a thread: Body,
// with every message, and a thread of type create.
func (p *ThreadPlan) CreateBody() map[string]any {
	body := maps.Clone(p.Body)
	body["thread"] = map[string]any{"type": "create"}
	return body
}

// ContinueBody returns the body of the request that continues p.Continued:
// Body with the messages new to the thread alone, without the create-only
// fields, and a thread of type continue from the thread's last response.
func (p *ThreadPlan) ContinueBody() map[string]any {
	body := maps.Clone(p.Body)
	for _, k := range ThreadCreateOnly {
		delete(body, k)
	}
	body["messages"] = p.Messages[p.New:]
	body["thread"] = map[string]any{"type": "continue", "previous_message_id": p.Continued.ID}
	return body
}

// Send sends the request of p for provider name, at url, by client, with
// the headers h, which it adds ThreadsBeta to: as one that continues
// p.Continued, when there is one, or creates a thread. A continue request
// the API can no longer take, as ThreadReplayable finds it, goes again as a
// create request with the whole conversation. A request the API refuses a
// thread, as ThreadUnsupported finds it, goes again as Body alone, and its
// conversation goes without a thread from then on, as Threads.Unthread
// records. A continue request the API refuses for another reason, before
// the model runs, gives p.Continued back to p.Threads, for a retry to
// continue. The stream it returns records the thread the response extends,
// once message_stop ends it, as Record does.
func (p *ThreadPlan) Send(ctx context.Context, client *http.Client, name, url string, h http.Header) (agent.StreamResponse, error) {
	threaded := h.Clone()
	request.AddHeaders(threaded, map[string]string{BetaHeader: ThreadsBeta})
	continuing := p.Continued != nil
	for {
		body := p.CreateBody()
		if continuing {
			body = p.ContinueBody()
		}
		resp, err := post.JSON(ctx, client, name, url, threaded, body)
		switch {
		case err == nil:
			return eventStream(resp.Body, name, p.Record), nil
		case continuing && ThreadReplayable(err):
			slog.Debug("message thread lost; replaying the conversation", "provider", name, "code", ThreadErrorCode(err))
			continuing = false
		case ThreadUnsupported(err):
			slog.Info("message thread refused; sending the conversation without one", "provider", name, "code", ThreadErrorCode(err))
			p.Threads.Unthread(p.Key)
			resp, err := post.JSON(ctx, client, name, url, h, p.Body)
			if err != nil {
				return nil, err
			}
			return eventStream(resp.Body, name, nil), nil
		default:
			if _, answered := errors.AsType[*agent.ResponseError](err); answered && continuing {
				// The API refused the request before the model ran, so the
				// thread is as it was, for a retry to continue.
				p.Threads.Put(p.Key, *p.Continued)
			}
			return nil, err
		}
	}
}

// Record keeps the thread that the response s sums up extends, for the
// next request of the conversation to continue: unless a fallback model
// wrote it, or it stopped for a reason the API does not store, as
// Continuable finds it.
func (p *ThreadPlan) Record(s Summary) {
	if s.ID == "" || s.Fallback || !Continuable(s.StopReason) {
		return
	}
	digests := make([][sha256.Size]byte, 0, len(p.Messages))
	for _, m := range p.Messages {
		digests = append(digests, MessageDigest(m))
	}
	p.Threads.Put(p.Key, Thread{
		ID:          s.ID,
		Fingerprint: p.Fingerprint,
		Messages:    digests,
		Reply:       s.Reply,
		Used:        p.Threads.now(),
	})
}

// ThreadKey returns the key of the conversation that a request of provider
// name, to base URL baseURL, names by cacheKey, or "" when it names none.
func ThreadKey(name, baseURL, cacheKey string) string {
	if cacheKey == "" {
		return ""
	}
	return cmp.Or(name, "-") + "\x00" + baseURL + "\x00" + cacheKey
}
