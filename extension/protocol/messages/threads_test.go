package messages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
)

// threadServer is a Messages API that records the body and beta header of
// each request, and answers the nth with replies[n], or with the last reply
// once they run out.
type threadServer struct {
	t       *testing.T
	replies []threadReply

	mu     sync.Mutex
	bodies []map[string]any
	betas  []string
}

// threadReply is how a threadServer answers one request: with an error
// status and body, or with a response of ID id that says text and stops
// for stop, its usage's iterations of iterations.
type threadReply struct {
	status     int
	body       string
	id         string
	text       string
	stop       string
	iterations []string
}

// ServeHTTP records r and answers it.
func (s *threadServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.t.Errorf("decode request: %v", err)
	}
	s.mu.Lock()
	n := len(s.bodies)
	s.bodies = append(s.bodies, body)
	s.betas = append(s.betas, r.Header.Get(BetaHeader))
	s.mu.Unlock()

	rep := s.replies[min(n, len(s.replies)-1)]
	if rep.status != 0 {
		w.WriteHeader(rep.status)
		w.Write([]byte(rep.body))
		return
	}
	var its []map[string]any
	for _, typ := range rep.iterations {
		its = append(its, map[string]any{"type": typ})
	}
	var b strings.Builder
	for _, ev := range [][2]string{
		event("message_start", map[string]any{"message": map[string]any{"id": rep.id, "usage": map[string]any{"input_tokens": 3}}}),
		event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}}),
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": rep.text}}),
		blockStop(0),
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": rep.stop}, "usage": map[string]any{"output_tokens": 2, "iterations": its}}),
		event("message_stop", map[string]any{}),
	} {
		b.WriteString("event: " + ev[0] + "\ndata: " + ev[1] + "\n\n")
	}
	w.Write([]byte(b.String()))
}

// requests returns the bodies and beta headers of the requests so far.
func (s *threadServer) requests() ([]map[string]any, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.bodies), slices.Clone(s.betas)
}

// threadClient returns a client of srv whose requests share threads.
func threadClient(srv *httptest.Server, threads *Threads) *Client {
	return New(Init{Name: "provider-a", Auth: staticAuth{Kind: agent.CredentialAPIKey, Token: "key"}, BaseURL: srv.URL, Threads: threads})
}

// send streams one request of msgs to c, with threads on and the cache key
// of session-a, and returns the reply's text.
func send(t *testing.T, c *Client, msgs ...agent.Message) string {
	t.Helper()
	stream, err := c.Model("model-x").Stream(t.Context(), agent.Request{
		Messages: msgs, MaxTokens: 1000, CacheKey: "session-a",
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	resp, err := stream.Collect()
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return resp.Message.TextContent()
}

// threadOf returns the thread field of body, or nil when it has none.
func threadOf(body map[string]any) map[string]any {
	th, _ := body["thread"].(map[string]any)
	return th
}

// roles returns the role of each message of body.
func roles(body map[string]any) []string {
	var out []string
	msgs, _ := body["messages"].([]any)
	for _, m := range msgs {
		out = append(out, m.(map[string]any)["role"].(string))
	}
	return out
}

// TestThread_CreateThenContinue checks that the first request of a
// conversation creates a thread with the whole conversation, its system
// prompt and tools, under the beta, and that the next sends only its new
// message, without the system prompt and tools, continuing from the first
// response's ID.
func TestThread_CreateThenContinue(t *testing.T) {
	s := &threadServer{t: t, replies: []threadReply{
		{id: "msg_1", text: "hello", stop: "end_turn"},
		{id: "msg_2", text: "fine", stop: "end_turn"},
	}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := threadClient(srv, NewThreads())

	system := agent.NewSystemMessage("Be brief.")
	reply := send(t, c, system, agent.NewUserMessage("hi"))
	send(t, c, system, agent.NewUserMessage("hi"), agent.NewAgentMessage(reply), agent.NewUserMessage("how are you?"))

	bodies, betas := s.requests()
	if len(bodies) != 2 {
		t.Fatalf("got %d requests, want 2", len(bodies))
	}
	if th := threadOf(bodies[0]); th["type"] != "create" || bodies[0]["system"] == nil || !slices.Equal(roles(bodies[0]), []string{"user"}) {
		t.Errorf("first request: thread %v, system %v, roles %v; want a create with the system prompt and the prompt", th, bodies[0]["system"], roles(bodies[0]))
	}
	th := threadOf(bodies[1])
	if th["type"] != "continue" || th["previous_message_id"] != "msg_1" {
		t.Errorf("second request's thread = %v, want a continue from msg_1", th)
	}
	if _, ok := bodies[1]["system"]; ok {
		t.Errorf("second request sends system %v, want none", bodies[1]["system"])
	}
	if got := roles(bodies[1]); !slices.Equal(got, []string{"user"}) {
		t.Errorf("second request's roles = %v, want the new prompt alone", got)
	}
	for i, b := range betas {
		if !strings.Contains(b, ThreadsBeta) {
			t.Errorf("request %d beta header = %q, want %s", i, b, ThreadsBeta)
		}
	}
}

// TestThread_Replay checks that a continue request that the API answers
// with an error code of a lost thread goes again as a create request with
// the whole conversation, whose response the next request continues.
func TestThread_Replay(t *testing.T) {
	for _, code := range []string{ThreadNotFound, ThreadAlreadyContinued, ThreadContinueInFlight} {
		t.Run(code, func(t *testing.T) {
			status := http.StatusBadRequest
			if code == ThreadNotFound {
				status = http.StatusNotFound
			}
			s := &threadServer{t: t, replies: []threadReply{
				{id: "msg_1", text: "hello", stop: "end_turn"},
				{status: status, body: `{"type":"error","error":{"type":"not_found_error","message":"gone","details":{"error_code":"` + code + `"}}}`},
				{id: "msg_2", text: "fine", stop: "end_turn"},
				{id: "msg_3", text: "bye", stop: "end_turn"},
			}}
			srv := httptest.NewServer(s)
			defer srv.Close()
			c := threadClient(srv, NewThreads())

			hist := []agent.Message{agent.NewUserMessage("hi")}
			hist = append(hist, agent.NewAgentMessage(send(t, c, hist...)), agent.NewUserMessage("again"))
			hist = append(hist, agent.NewAgentMessage(send(t, c, hist...)), agent.NewUserMessage("bye"))
			send(t, c, hist...)

			bodies, _ := s.requests()
			var got []string
			for _, b := range bodies {
				th := threadOf(b)
				got = append(got, th["type"].(string)+":"+strings.Join(roles(b), ","))
			}
			want := []string{"create:user", "continue:user", "create:user,assistant,user", "continue:user"}
			if !slices.Equal(got, want) {
				t.Errorf("requests = %v, want %v", got, want)
			}
			if prev := threadOf(bodies[3])["previous_message_id"]; prev != "msg_2" {
				t.Errorf("last request continues %v, want msg_2, the replay's response", prev)
			}
		})
	}
}

// TestThread_RetryKeepsThread checks that a continue request the API
// refuses before the model runs, as when it is overloaded, leaves the
// thread for the retry to continue.
func TestThread_RetryKeepsThread(t *testing.T) {
	s := &threadServer{t: t, replies: []threadReply{
		{id: "msg_1", text: "hello", stop: "end_turn"},
		{status: 529, body: `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`},
		{id: "msg_2", text: "fine", stop: "end_turn"},
	}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := threadClient(srv, NewThreads())

	hist := []agent.Message{agent.NewUserMessage("hi")}
	hist = append(hist, agent.NewAgentMessage(send(t, c, hist...)), agent.NewUserMessage("again"))
	if _, err := c.Model("model-x").Stream(t.Context(), agent.Request{Messages: hist, MaxTokens: 1000, CacheKey: "session-a"}); err == nil {
		t.Fatal("Stream of the overloaded request succeeded")
	}
	send(t, c, hist...)

	bodies, _ := s.requests()
	if th := threadOf(bodies[2]); th["type"] != "continue" || th["previous_message_id"] != "msg_1" {
		t.Errorf("retry's thread = %v, want a continue from msg_1", th)
	}
}

// TestThread_Unsupported checks that a request the API refuses a thread
// goes again without one, and that the conversation's later requests send
// none.
func TestThread_Unsupported(t *testing.T) {
	s := &threadServer{t: t, replies: []threadReply{
		{status: http.StatusBadRequest, body: `{"type":"error","error":{"type":"invalid_request_error","message":"thread: unsupported","details":{"error_code":"thread_unsupported_request","unsupported":["hipaa"]}}}`},
		{id: "msg_1", text: "hello", stop: "end_turn"},
	}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	threads := NewThreads()
	c := threadClient(srv, threads)

	hist := []agent.Message{agent.NewUserMessage("hi")}
	hist = append(hist, agent.NewAgentMessage(send(t, c, hist...)), agent.NewUserMessage("again"))
	send(t, c, hist...)

	bodies, betas := s.requests()
	if len(bodies) != 3 {
		t.Fatalf("got %d requests, want 3", len(bodies))
	}
	for i, b := range bodies[1:] {
		if th := threadOf(b); th != nil || strings.Contains(betas[i+1], ThreadsBeta) {
			t.Errorf("request %d after the refusal: thread %v, beta %q; want neither", i+1, th, betas[i+1])
		}
	}
	if got := roles(bodies[2]); !slices.Equal(got, []string{"user", "assistant", "user"}) {
		t.Errorf("last request's roles = %v, want the whole conversation", got)
	}
	if !threads.Unthreaded(ThreadKey("provider-a", srv.URL, "session-a")) {
		t.Error("conversation not recorded as unthreaded")
	}
}

// TestThread_Once checks that a request that is Once, as one that transforms
// a reply with another model, goes without a thread, and that the
// conversation it is beside goes on in its own.
func TestThread_Once(t *testing.T) {
	s := &threadServer{t: t, replies: []threadReply{
		{id: "msg_1", text: "hello", stop: "end_turn"},
		{id: "msg_2", text: "transformed", stop: "end_turn"},
		{id: "msg_3", text: "more", stop: "end_turn"},
	}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := threadClient(srv, NewThreads())

	hist := []agent.Message{agent.NewUserMessage("hi")}
	hist = append(hist, agent.NewAgentMessage(send(t, c, hist...)), agent.NewUserMessage("again"))
	stream, err := c.Model("model-y").Stream(t.Context(), agent.Request{
		Messages: []agent.Message{agent.NewUserMessage("hello")}, MaxTokens: 1000, CacheKey: "session-a", Once: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Collect(); err != nil {
		t.Fatal(err)
	}
	send(t, c, hist...)

	bodies, betas := s.requests()
	if len(bodies) != 3 {
		t.Fatalf("got %d requests, want 3", len(bodies))
	}
	if th := threadOf(bodies[1]); th != nil || strings.Contains(betas[1], ThreadsBeta) {
		t.Errorf("request that is Once: thread %v, beta %q; want neither", th, betas[1])
	}
	if th := threadOf(bodies[2]); th["type"] != "continue" || th["previous_message_id"] != "msg_1" {
		t.Errorf("conversation's next thread = %v, want a continue from msg_1", th)
	}
}

// TestThread_NotContinued checks the responses and requests that make the
// next request create a thread rather than continue one: a response that
// a fallback model wrote, or that stopped for a reason the API does not
// store, and a request whose system prompt or history changed.
func TestThread_NotContinued(t *testing.T) {
	tests := []struct {
		name  string
		first threadReply
		// next returns the second request's messages, after the first's
		// reply.
		next func(reply string) []agent.Message
	}{
		{
			name:  "refusal",
			first: threadReply{id: "msg_1", text: "no", stop: "refusal"},
			next: func(reply string) []agent.Message {
				return []agent.Message{agent.NewUserMessage("hi"), agent.NewAgentMessage(reply), agent.NewUserMessage("again")}
			},
		},
		{
			name:  "fallback model",
			first: threadReply{id: "msg_1", text: "hello", stop: "end_turn", iterations: []string{"message", "fallback_message"}},
			next: func(reply string) []agent.Message {
				return []agent.Message{agent.NewUserMessage("hi"), agent.NewAgentMessage(reply), agent.NewUserMessage("again")}
			},
		},
		{
			name:  "cut off",
			first: threadReply{id: "msg_1", text: "hello", stop: "max_tokens"},
			next: func(reply string) []agent.Message {
				return []agent.Message{agent.NewUserMessage("hi"), agent.NewAgentMessage(reply), agent.NewUserMessage("again")}
			},
		},
		{
			name:  "system prompt changed",
			first: threadReply{id: "msg_1", text: "hello", stop: "end_turn"},
			next: func(reply string) []agent.Message {
				return []agent.Message{agent.NewSystemMessage("Be terse."), agent.NewUserMessage("hi"), agent.NewAgentMessage(reply), agent.NewUserMessage("again")}
			},
		},
		{
			name:  "reply differs",
			first: threadReply{id: "msg_1", text: "hello", stop: "end_turn"},
			next: func(string) []agent.Message {
				return []agent.Message{agent.NewUserMessage("hi"), agent.NewAgentMessage("edited"), agent.NewUserMessage("again")}
			},
		},
		{
			name:  "history differs",
			first: threadReply{id: "msg_1", text: "hello", stop: "end_turn"},
			next: func(reply string) []agent.Message {
				return []agent.Message{agent.NewUserMessage("hey"), agent.NewAgentMessage(reply), agent.NewUserMessage("again")}
			},
		},
		{
			name:  "regenerated",
			first: threadReply{id: "msg_1", text: "hello", stop: "end_turn"},
			next:  func(string) []agent.Message { return []agent.Message{agent.NewUserMessage("hi")} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &threadServer{t: t, replies: []threadReply{tt.first, {id: "msg_2", text: "ok", stop: "end_turn"}}}
			srv := httptest.NewServer(s)
			defer srv.Close()
			c := threadClient(srv, NewThreads())

			reply := send(t, c, agent.NewUserMessage("hi"))
			send(t, c, tt.next(reply)...)

			bodies, _ := s.requests()
			if th := threadOf(bodies[1]); th["type"] != "create" {
				t.Errorf("second request's thread = %v, want a create", th)
			}
		})
	}
}

// TestThread_ToolCalls checks that a conversation goes on a thread across
// a reply's tool calls: the request that answers them sends their results
// alone.
func TestThread_ToolCalls(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		calls++
		evs := []any{}
		if calls == 1 {
			if threadOf(body)["type"] != "create" {
				t.Errorf("first request's thread = %v, want a create", threadOf(body))
			}
			evs = append(evs,
				event("message_start", map[string]any{"message": map[string]any{"id": "msg_1", "usage": map[string]any{}}}),
				toolStart(0, "toolu_1", "{}"), inputDelta(0, `{"command":"ls"}`), blockStop(0),
				event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]any{}}),
				event("message_stop", map[string]any{}),
			)
		} else {
			th := threadOf(body)
			msgs := body["messages"].([]any)
			if th["type"] != "continue" || th["previous_message_id"] != "msg_1" || len(msgs) != 1 {
				t.Errorf("second request: thread %v, %d messages; want a continue from msg_1 with the results alone", th, len(msgs))
			}
			evs = append(evs,
				event("message_start", map[string]any{"message": map[string]any{"id": "msg_2", "usage": map[string]any{}}}),
				event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{}}),
				event("message_stop", map[string]any{}),
			)
		}
		for _, ev := range evs {
			e := ev.([2]string)
			w.Write([]byte("event: " + e[0] + "\ndata: " + e[1] + "\n\n"))
		}
	}))
	defer srv.Close()
	c := threadClient(srv, NewThreads())

	stream, err := c.Model("model-x").Stream(t.Context(), agent.Request{
		Messages: []agent.Message{agent.NewUserMessage("list")}, MaxTokens: 1000, CacheKey: "session-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := stream.Collect()
	if err != nil {
		t.Fatal(err)
	}
	call := resp.Message.Content[0].(message.ToolUsePart)
	hist := []agent.Message{
		agent.NewUserMessage("list"),
		{Role: message.RoleAgent, Content: []message.ContentPart{call}},
		{Role: message.RoleUser, Content: []message.ContentPart{message.ToolResultPart{ToolUseID: call.CallID, Text: "a.go"}}},
	}
	send(t, c, hist...)
	if calls != 2 {
		t.Errorf("got %d requests, want 2", calls)
	}
}

// TestThread_Off checks that the request of a client without Threads, and
// one that names no conversation, send no thread, nor the beta.
func TestThread_Off(t *testing.T) {
	for _, tt := range []struct {
		name    string
		threads *Threads
		key     string
	}{
		{"client without threads", nil, "session-a"},
		{"no conversation", NewThreads(), ""},
	} {
		s := &threadServer{t: t, replies: []threadReply{{id: "msg_1", text: "hello", stop: "end_turn"}}}
		srv := httptest.NewServer(s)
		stream, err := threadClient(srv, tt.threads).Model("model-x").Stream(t.Context(), agent.Request{
			Messages: []agent.Message{agent.NewUserMessage("hi")}, MaxTokens: 1000, CacheKey: tt.key,
		})
		if err != nil {
			t.Fatal(err)
		}
		for range stream {
		}
		srv.Close()
		bodies, betas := s.requests()
		if threadOf(bodies[0]) != nil || strings.Contains(betas[0], ThreadsBeta) {
			t.Errorf("%s: request sends thread %v and beta %q, want neither", tt.name, threadOf(bodies[0]), betas[0])
		}
	}
}

// TestThreads_KeepsSeveral checks that a conversation keeps a thread for
// each of its chains of requests, such as its turns and the request that
// titles it, and that a request continues the one its history goes on.
func TestThreads_KeepsSeveral(t *testing.T) {
	threads := NewThreads()
	key := "conversation"
	turn := []Message{{Role: "user", Content: "hi"}}
	title := []Message{{Role: "user", Content: "title this"}}
	digests := func(msgs []Message) (out [][32]byte) {
		for _, m := range msgs {
			out = append(out, MessageDigest(m))
		}
		return out
	}
	threads.Put(key, Thread{ID: "msg_turn", Fingerprint: "fp", Messages: digests(turn), Reply: "hello", Used: time.Now()})
	threads.Put(key, Thread{ID: "msg_title", Fingerprint: "fp2", Messages: digests(title), Reply: "Greeting", Used: time.Now()})

	next := append(slices.Clone(turn), Message{Role: "assistant", Content: "hello"}, Message{Role: "user", Content: "more"})
	th, n, ok := threads.Take(key, "fp", next)
	if !ok || th.ID != "msg_turn" || n != 2 {
		t.Fatalf("Take = %v, %d, %v; want msg_turn from message 2", th.ID, n, ok)
	}
	if _, _, ok := threads.Take(key, "fp", next); ok {
		t.Error("Take found the thread again, want it taken")
	}
	if got := threads.Len(key); got != 1 {
		t.Errorf("Len = %d, want the title's thread left", got)
	}
}

// TestThreads_Expire checks that threads, and refusals of a thread, are
// dropped ThreadMaxAge after their last use, and that a conversation keeps
// no more than ThreadsPerConversation threads.
func TestThreads_Expire(t *testing.T) {
	now := time.Now()
	threads := &Threads{Now: func() time.Time { return now }}
	for i := range ThreadsPerConversation + 2 {
		threads.Put("a", Thread{ID: string(rune('a' + i)), Used: now})
	}
	if got := threads.Len("a"); got != ThreadsPerConversation {
		t.Errorf("Len = %d, want %d", got, ThreadsPerConversation)
	}
	threads.Unthread("b")
	now = now.Add(ThreadMaxAge + time.Second)
	if got := threads.Len("a"); got != 0 {
		t.Errorf("Len after ThreadMaxAge = %d, want 0", got)
	}
	if threads.Unthreaded("b") {
		t.Error("Unthreaded after ThreadMaxAge = true, want false")
	}
}

// TestThreadErrors checks how the errors of a thread's requests are told
// apart.
func TestThreadErrors(t *testing.T) {
	notFound := &agent.ResponseError{StatusCode: 404, Message: "not found", ResponseBody: `{"error":{"type":"not_found_error","details":{"error_code":"thread_not_found"}}}`}
	unsupported := &agent.ResponseError{StatusCode: 400, Message: "thread: too many", ResponseBody: `{"error":{"details":{"error_code":"thread_unsupported_request"}}}`}
	uncoded := &agent.ResponseError{StatusCode: 400, Message: "thread: previous_message_id is required", ResponseBody: `{"error":{"type":"invalid_request_error"}}`}
	other := &agent.ResponseError{StatusCode: 400, Message: "max_tokens: too large", ResponseBody: `{"error":{"type":"invalid_request_error"}}`}
	missing := &agent.ResponseError{StatusCode: 404, Message: "model: not found", ResponseBody: `{"error":{"type":"not_found_error","message":"model: not found"}}`}

	if !ThreadReplayable(notFound) || ThreadReplayable(missing) || ThreadReplayable(unsupported) {
		t.Error("ThreadReplayable: want a lost thread alone, not a missing model")
	}
	if !ThreadUnsupported(unsupported) || !ThreadUnsupported(uncoded) || ThreadUnsupported(other) || ThreadUnsupported(notFound) {
		t.Error("ThreadUnsupported: want refusals of the thread alone")
	}
}

// TestThread_Breakpoints checks that a request with more cache_control
// breakpoints than a thread takes goes without one.
func TestThread_Breakpoints(t *testing.T) {
	cc := &message.CacheControl{Type: "ephemeral"}
	var parts []message.ContentPart
	for range MaxThreadBreakpoints + 1 {
		parts = append(parts, message.TextPart{Text: "x", CacheControl: cc})
	}
	s := &threadServer{t: t, replies: []threadReply{{id: "msg_1", text: "hello", stop: "end_turn"}}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	send(t, threadClient(srv, NewThreads()), agent.Message{Role: message.RoleUser, Content: parts})
	bodies, _ := s.requests()
	if threadOf(bodies[0]) != nil {
		t.Errorf("thread = %v, want none", threadOf(bodies[0]))
	}
}
