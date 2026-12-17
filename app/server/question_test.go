package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension/tools"
)

// askInput is the input of the question call of newQuestionServer's model.
const askInput = `{"questions":[{"question":"Which database should the cache use?","header":"Cache DB","options":[{"label":"SQLite"},{"label":"In memory"}]}]}`

// toolUseReply returns a streamed Messages reply that calls tool name with
// input.
func toolUseReply(name, input string) string {
	partial, _ := json.Marshal(input)
	return `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":12}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"` + name + `","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + string(partial) + `}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`
}

// newQuestionServer returns a server, as opts sets it up, and its app, whose
// model, provider-b's model-y, calls the built-in question tool with
// askInput on its first request, and replies "Hello there" on the others.
func newQuestionServer(t *testing.T, opts Options) (*httptest.Server, *app.App) {
	t.Helper()
	var calls atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			io.WriteString(w, toolUseReply("question", askInput))
			return
		}
		io.WriteString(w, messagesReply)
	}))
	t.Cleanup(stub.Close)
	_, a := newTestServerWith(t, func(cfg *config.Config) {
		cfg.Provider = map[string]*config.Provider{string(providerB): {BaseURL: stub.URL}}
	}, tools.Selection{Only: []string{"question"}}.Load)
	t.Setenv(keyEnvB, "sk-test")
	ts := httptest.NewServer(New(a, opts).Handler())
	t.Cleanup(ts.Close)
	return ts, a
}

// questionStarted decodes the data of a session.question.started event.
func questionStarted(t *testing.T, data string) app.QuestionRequest {
	t.Helper()
	var ev app.EventQuestionStarted
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return ev.Request
}

// questionEnded decodes the data of a session.question.ended event.
func questionEnded(t *testing.T, data string) app.EventQuestionEnded {
	t.Helper()
	var ev app.EventQuestionEnded
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return ev
}

// TestQuestionAnswer checks that a run's question is streamed and listed,
// that answers that do not fit it, or name no request it waits on, are
// refused, and that one that fits is the call's result.
func TestQuestionAnswer(t *testing.T) {
	ts, _ := newQuestionServer(t, Options{})
	sess := createSession(t, ts)
	events := openEvents(t, fmt.Sprintf("%s/event?session=%s", ts.URL, sess.ID))
	base := fmt.Sprintf("%s/session/%s", ts.URL, sess.ID)
	if status := doJSON(t, "POST", base+"/message", SendRequest{Text: "add a cache"}, nil); status != http.StatusAccepted {
		t.Fatalf("send: status %d", status)
	}

	req := questionStarted(t, awaitSSE(t, events, app.TypeQuestionStarted))
	if len(req.Questions) != 1 || req.Questions[0].Header != "Cache DB" || req.CallID != "toolu_1" {
		t.Fatalf("request = %+v, want the call's question", req)
	}
	var listed []app.QuestionRequest
	if status := doJSON(t, "GET", base+"/question", nil, &listed); status != http.StatusOK || len(listed) != 1 || listed[0].ID != req.ID {
		t.Errorf("GET /question = %d %+v, want the request", status, listed)
	}

	answerURL := fmt.Sprintf("%s/question/%s/answer", base, req.ID)
	if status, e := doError(t, "POST", answerURL, AnswerRequest{Answers: []agent.Answer{{Options: []string{"Redis"}}}}); status != http.StatusBadRequest || e.Code != app.CodeInvalidAnswer {
		t.Errorf("answer naming no option: %d %s, want 400 %s", status, e.Code, app.CodeInvalidAnswer)
	}
	if status, e := doError(t, "POST", base+"/question/que_missing/answer", AnswerRequest{Answers: []agent.Answer{{Text: "x"}}}); status != http.StatusNotFound || e.Code != app.CodeQuestionNotFound {
		t.Errorf("answer to no request: %d %s, want 404 %s", status, e.Code, app.CodeQuestionNotFound)
	}
	if status := doJSON(t, "POST", answerURL, AnswerRequest{Answers: []agent.Answer{{Options: []string{"SQLite"}}}}, nil); status != http.StatusNoContent {
		t.Fatalf("answer: status %d, want 204", status)
	}

	if ended := questionEnded(t, awaitSSE(t, events, app.TypeQuestionEnded)); ended.RequestID != req.ID || ended.Outcome != app.QuestionAnswered {
		t.Errorf("ended = %+v, want answered", ended)
	}
	part := awaitToolEnd(t, events)
	if done, ok := part.State.(message.ToolStateCompleted); !ok || !strings.Contains(done.Output, "- SQLite") {
		t.Errorf("call ended %+v, want completed with the answer", part.State)
	}
	awaitSSE(t, events, app.TypeAgentEnded)
	if status := doJSON(t, "GET", base+"/question", nil, &listed); status != http.StatusOK || len(listed) != 0 {
		t.Errorf("GET /question after the answer = %d %+v, want none", status, listed)
	}
}

// awaitToolEnd reads r up to the next session.part.ended of a tool call, and
// returns the call.
func awaitToolEnd(t *testing.T, r *bufio.Reader) message.ToolPart {
	t.Helper()
	for {
		var ev struct {
			Part message.PartJSON `json:"part"`
		}
		if err := json.Unmarshal([]byte(awaitSSE(t, r, app.TypePartEnded)), &ev); err != nil {
			t.Fatal(err)
		}
		if tp, ok := message.PartFromJSON(ev.Part).(message.ToolPart); ok {
			return tp
		}
	}
}

// TestQuestionDismiss checks that a dismissed question fails its call as
// dismissed, and that a second dismissal finds no request.
func TestQuestionDismiss(t *testing.T) {
	ts, _ := newQuestionServer(t, Options{})
	sess := createSession(t, ts)
	events := openEvents(t, fmt.Sprintf("%s/event?session=%s", ts.URL, sess.ID))
	base := fmt.Sprintf("%s/session/%s", ts.URL, sess.ID)
	if status := doJSON(t, "POST", base+"/message", SendRequest{Text: "add a cache"}, nil); status != http.StatusAccepted {
		t.Fatalf("send: status %d", status)
	}

	req := questionStarted(t, awaitSSE(t, events, app.TypeQuestionStarted))
	dismissURL := fmt.Sprintf("%s/question/%s/dismiss", base, req.ID)
	if status := doJSON(t, "POST", dismissURL, nil, nil); status != http.StatusNoContent {
		t.Fatalf("dismiss: status %d, want 204", status)
	}
	if ended := questionEnded(t, awaitSSE(t, events, app.TypeQuestionEnded)); ended.Outcome != app.QuestionDismissed {
		t.Errorf("ended = %+v, want dismissed", ended)
	}
	if st, ok := awaitToolEnd(t, events).State.(message.ToolStateError); !ok || !strings.HasSuffix(st.Error, "[dismissed]") {
		t.Errorf("call ended %+v, want it failed as dismissed", st)
	}
	if status, e := doError(t, "POST", dismissURL, nil); status != http.StatusNotFound || e.Code != app.CodeQuestionNotFound {
		t.Errorf("second dismiss: %d %s, want 404 %s", status, e.Code, app.CodeQuestionNotFound)
	}
}

// openStream sends a streamed prompt to the session at base in ctx, and
// returns the stream of its run.
func openStream(t *testing.T, ctx context.Context, base string) *bufio.Reader {
	t.Helper()
	body, _ := json.Marshal(SendRequest{Text: "add a cache", Stream: true})
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/message", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("streamed send: status %d", resp.StatusCode)
	}
	return bufio.NewReader(resp.Body)
}

// TestQuestionStreamKeepAlive checks that a streamed run that waits on a
// question sends keepalive comments meanwhile, and goes on to its end once
// another request answers it.
func TestQuestionStreamKeepAlive(t *testing.T) {
	ts, _ := newQuestionServer(t, Options{Heartbeat: 10 * time.Millisecond})
	sess := createSession(t, ts)
	base := fmt.Sprintf("%s/session/%s", ts.URL, sess.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream := openStream(t, ctx, base)

	req := questionStarted(t, awaitSSE(t, stream, app.TypeQuestionStarted))
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if line == ": keepalive\n" {
			break
		}
	}
	answerURL := fmt.Sprintf("%s/question/%s/answer", base, req.ID)
	if status := doJSON(t, "POST", answerURL, AnswerRequest{Answers: []agent.Answer{{Text: "Redis"}}}, nil); status != http.StatusNoContent {
		t.Fatalf("answer: status %d, want 204", status)
	}
	awaitSSE(t, stream, app.TypeQuestionEnded)
	awaitSSE(t, stream, app.TypeAgentEnded)
}

// TestQuestionStreamClientLeaves checks that a client that leaves a streamed
// run while it waits on a question stops the run at once, which ends the
// question as stopped.
func TestQuestionStreamClientLeaves(t *testing.T) {
	ts, a := newQuestionServer(t, Options{})
	sess := createSession(t, ts)
	events := openEvents(t, fmt.Sprintf("%s/event?session=%s", ts.URL, sess.ID))
	base := fmt.Sprintf("%s/session/%s", ts.URL, sess.ID)
	ctx, cancel := context.WithCancel(t.Context())
	stream := openStream(t, ctx, base)

	awaitSSE(t, stream, app.TypeQuestionStarted)
	cancel()
	if ended := questionEnded(t, awaitSSE(t, events, app.TypeQuestionEnded)); ended.Outcome != app.QuestionStopped {
		t.Errorf("ended = %+v, want stopped", ended)
	}
	// The call ends as a stopped command does.
	if st, ok := awaitToolEnd(t, events).State.(message.ToolStateError); !ok || st.Error != "[cancelled]" {
		t.Errorf("call ended %+v, want it failed as [cancelled] alone", st)
	}
	awaitSSE(t, events, app.TypeAgentEnded)
	done := make(chan error, 1)
	go func() { done <- a.Session(sess.ID).Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run still holds the session after its client left")
	}
}

// endBlockingWriter is the response of a streamed run whose client takes
// every write but that of the run's end, session.agent.ended, which waits
// until Release is closed. Ending is closed once that write starts.
type endBlockingWriter struct {
	header  http.Header
	Ending  chan struct{}
	Release chan struct{}
	once    sync.Once
}

func (w *endBlockingWriter) Header() http.Header { return w.header }

func (w *endBlockingWriter) WriteHeader(int) {}

func (w *endBlockingWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), string(app.TypeAgentEnded)) {
		w.once.Do(func() { close(w.Ending) })
		<-w.Release
	}
	return len(p), nil
}

func (w *endBlockingWriter) Flush() {}

// TestStreamClientLeavesStopsItsRunAlone checks that a client that leaves a
// streamed run once the run has let go of the session, as it writes the
// run's end, stops nothing else: not an operation that holds the session
// since.
func TestStreamClientLeavesStopsItsRunAlone(t *testing.T) {
	ts, a, _ := newGenerateServer(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, messagesReply)
	})
	sess := createSession(t, ts)
	body, _ := json.Marshal(SendRequest{Text: "hi", Stream: true})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	req := httptest.NewRequestWithContext(ctx, "POST", "/session/"+string(sess.ID)+"/message", bytes.NewReader(body))
	req.SetPathValue("id", string(sess.ID))
	w := &endBlockingWriter{header: http.Header{}, Ending: make(chan struct{}), Release: make(chan struct{})}
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		New(a, Options{}).handleMessageSend(w, req)
	}()
	defer func() {
		close(w.Release)
		<-handled
	}()

	select {
	case <-w.Ending:
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end")
	}
	// The run has let go of the session; another operation takes it.
	op, opCtx, err := a.Claim(t.Context(), sess.ID)
	if err != nil {
		t.Fatalf("claim the session the run let go of: %v", err)
	}
	defer a.Release(sess.ID, op)
	leave()
	select {
	case <-opCtx.Done():
		t.Fatal("the client that left stopped the operation that holds the session since its run let go of it")
	case <-time.After(200 * time.Millisecond):
	}
}
