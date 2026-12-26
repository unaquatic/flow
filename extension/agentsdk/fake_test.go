package agentsdk

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"uuid"
)

// The variables that make the test binary act as the claude command, and
// name the file it logs what it is given to.
const (
	fakeEnv    = "FLOW_FAKE_CLAUDE"
	fakeLogEnv = "FLOW_FAKE_CLAUDE_LOG"
)

// TestMain runs the tests, or acts as the claude command when fakeEnv is
// set, as the tests run it.
func TestMain(m *testing.M) {
	if os.Getenv(fakeEnv) != "" {
		os.Exit(fakeClaude(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeLine is one line of the fake's log.
type fakeLine struct {
	// Kind is start, user, tool_result, or request.
	Kind string `json:"kind"`
	// PID is the fake's process ID.
	PID int `json:"pid"`
	// Args are the arguments of a start.
	Args []string `json:"args,omitempty"`
	// System is the system prompt of a start.
	System string `json:"system,omitempty"`
	// Tools are the names of the tools that tools/list returned at a start.
	Tools []string `json:"tools,omitempty"`
	// Transcript are the messages of the transcript a start resumed.
	Transcript []json.RawMessage `json:"transcript,omitempty"`
	// Env are the variables of a start that the tests check.
	Env map[string]string `json:"env,omitempty"`
	// Content is the content of a user turn, or the result of a tool call.
	Content json.RawMessage `json:"content,omitempty"`
	// Request is what a request sends the model: the messages of the
	// conversation, and the reminders the CLI adds to them.
	Request []string `json:"request,omitempty"`
}

// fakeConversation is the conversation of a fakeClaude, as its transcript
// holds it.
type fakeConversation struct {
	// ID identifies it.
	ID string
	// Path is that of its transcript, or empty to keep none.
	Path string
	// Sent is what its next request sends the model, by entry.
	Sent []string
	// Reminded reports that Sent holds the CLI's reminder.
	Reminded bool

	parent *string
}

// Read reads the transcript the conversation resumes and returns its
// messages.
func (c *fakeConversation) Read(path string) ([]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var msgs []json.RawMessage
	for line := range strings.Lines(string(data)) {
		var e struct {
			UUID       string          `json:"uuid"`
			SessionID  string          `json:"sessionId"`
			Message    json.RawMessage `json:"message"`
			Attachment json.RawMessage `json:"attachment"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, err
		}
		if e.SessionID != c.ID {
			return nil, fmt.Errorf("entry of conversation %q in that of %q", e.SessionID, c.ID)
		}
		c.parent = &e.UUID
		if e.Message != nil {
			msgs = append(msgs, e.Message)
			c.Sent = append(c.Sent, fakeSent(e.Message))
		} else {
			c.Sent = append(c.Sent, string(e.Attachment))
			c.Reminded = true
		}
	}
	return msgs, nil
}

// Add adds an entry of type typ to the conversation, whose field holds v,
// and returns its UUID.
func (c *fakeConversation) Add(typ, field string, v any) string {
	id := uuid.New().String()
	data, _ := json.Marshal(v)
	if field == "message" {
		c.Sent = append(c.Sent, fakeSent(data))
	} else {
		c.Sent = append(c.Sent, string(data))
	}
	if c.Path != "" {
		line, _ := json.Marshal(map[string]any{"type": typ, "uuid": id, "parentUuid": c.parent, "sessionId": c.ID, field: json.RawMessage(data)})
		os.MkdirAll(filepath.Dir(c.Path), 0o700)
		if f, err := os.OpenFile(c.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			// A record of the CLI's own, which is no entry, comes first.
			fmt.Fprintf(f, "{\"type\":\"queue-operation\",\"sessionId\":%q}\n%s\n", c.ID, line)
			f.Close()
		}
	}
	c.parent = &id
	return id
}

// fakeSent returns message, of a transcript, as a request sends it: its role
// and content alone.
func fakeSent(message json.RawMessage) string {
	var m struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	json.Unmarshal(message, &m)
	data, _ := json.Marshal(m)
	return string(data)
}

// fakeClaude acts as the claude command run with args, in the stream-json
// of the SDK, as the real one writes it, and returns its exit code. It
// answers each user turn as its text says:
//
//   - "call echo WORD" calls the tool echo of the MCP server with text WORD,
//     before the response's message_stop, as the CLI does, and once it has
//     the result, answers "echo said: RESULT";
//   - "fail" ends the turn with an error result;
//   - "cut" ends the output in the middle of the response;
//   - any other text is answered "reply N to TEXT (history M)", where N
//     counts the process's turns and M the messages it resumed.
//
// It keeps a transcript of the conversation, unless told not to, and adds a
// reminder, which only the transcript tells, to the first message it is sent
// in a conversation that holds none.
func fakeClaude(args []string) int {
	logf, err := os.OpenFile(os.Getenv(fakeLogEnv), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer logf.Close()
	logLine := func(l fakeLine) {
		l.PID = os.Getpid()
		data, _ := json.Marshal(l)
		logf.Write(append(data, '\n'))
	}
	flag := func(name string) string {
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, name+"="); ok {
				return v
			}
		}
		return ""
	}

	out := bufio.NewWriter(os.Stdout)
	emit := func(v any) {
		data, _ := json.Marshal(v)
		out.Write(append(data, '\n'))
		out.Flush()
	}
	in := make(chan map[string]any)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(nil, 64<<20)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				in <- m
			}
		}
		close(in)
	}()
	var backlog []map[string]any
	// response waits for the control response to request id, keeping the
	// lines that come before it.
	response := func(id string) map[string]any {
		for m := range in {
			if m["type"] == "control_response" {
				r := m["response"].(map[string]any)
				if r["request_id"] == id {
					resp, _ := r["response"].(map[string]any)
					return resp
				}
				continue
			}
			backlog = append(backlog, m)
		}
		os.Exit(3)
		return nil
	}
	mcp := func(id string, msg map[string]any) map[string]any {
		emit(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "mcp_message", "server_name": ServerName, "message": msg}})
		resp := response(id)
		r, _ := resp["mcp_response"].(map[string]any)
		return r
	}

	// Start: initialize, then the MCP server's tools.
	init := <-in
	if init["type"] != "control_request" {
		return 4
	}
	mcp("m0", map[string]any{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}})
	mcp("m1", map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	list := mcp("m2", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	var tools []string
	if res, ok := list["result"].(map[string]any); ok {
		for _, t := range res["tools"].([]any) {
			tools = append(tools, t.(map[string]any)["name"].(string))
		}
	}
	emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": init["request_id"], "response": map[string]any{"commands": []any{}}}})

	start := fakeLine{Kind: "start", Args: args, Tools: tools, Env: map[string]string{}}
	for _, k := range []string{"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_MAX_OUTPUT_TOKENS", "CLAUDECODE", "MCP_TOOL_TIMEOUT"} {
		start.Env[k] = os.Getenv(k)
	}
	if data, err := os.ReadFile(flag("--system-prompt-file")); err == nil {
		start.System = string(data)
	}
	cwd, _ := os.Getwd()
	conv := &fakeConversation{ID: flag("--session-id")}
	if id := flag("--resume"); id != "" {
		conv.ID = id
		if start.Transcript, err = conv.Read(TranscriptPath(os.Getenv("CLAUDE_CONFIG_DIR"), cwd, id)); err != nil {
			fmt.Fprintln(os.Stderr, "no transcript:", err)
			return 5
		}
	}
	if !slices.Contains(args, "--no-session-persistence") {
		conv.Path = TranscriptPath(os.Getenv("CLAUDE_CONFIG_DIR"), cwd, conv.ID)
	}
	logLine(start)
	// say adds a message of the assistant's to the conversation, as the
	// block it is, and tells of it.
	say := func(block map[string]any) {
		msg := map[string]any{"role": "assistant", "content": []any{block}}
		id := conv.Add("assistant", "message", msg)
		emit(map[string]any{"type": "assistant", "message": msg, "parent_tool_use_id": nil, "uuid": id})
	}
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": "fake", "tools": tools})

	stream := func(event map[string]any) {
		emit(map[string]any{"type": "stream_event", "event": event, "parent_tool_use_id": nil, "session_id": "fake"})
	}
	text := func(id, s string) {
		stream(map[string]any{"type": "message_start", "message": map[string]any{"id": id, "usage": map[string]any{"input_tokens": 10}}})
		stream(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		stream(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": s}})
		say(map[string]any{"type": "text", "text": s})
		stream(map[string]any{"type": "content_block_stop", "index": 0})
		stream(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": 5}})
		stream(map[string]any{"type": "message_stop"})
		emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": s})
	}

	turn := 0
	for {
		var m map[string]any
		if len(backlog) > 0 {
			m, backlog = backlog[0], backlog[1:]
		} else {
			var ok bool
			if m, ok = <-in; !ok {
				return 0
			}
		}
		if m["type"] != "user" {
			continue
		}
		turn++
		content := m["message"].(map[string]any)["content"]
		raw, _ := json.Marshal(content)
		logLine(fakeLine{Kind: "user", Content: raw})
		conv.Add("user", "message", map[string]any{"role": "user", "content": content})
		if !conv.Reminded {
			conv.Add("attachment", "attachment", map[string]any{"type": "environment", "cwd": cwd})
			conv.Reminded = true
		}
		logLine(fakeLine{Kind: "request", Request: conv.Sent})
		said := userText(content)
		switch {
		case strings.HasPrefix(said, "call echo "):
			useID := fmt.Sprintf("toolu_fake_%d", turn)
			stream(map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_%d_a", turn), "usage": map[string]any{"input_tokens": 10}}})
			stream(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": useID, "name": ModelToolName("echo"), "input": map[string]any{}}})
			arg, _ := json.Marshal(map[string]string{"text": strings.TrimPrefix(said, "call echo ")})
			stream(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(arg)}})
			say(map[string]any{"type": "tool_use", "id": useID, "name": ModelToolName("echo"), "input": json.RawMessage(arg)})
			callID := fmt.Sprintf("call_%d", turn)
			emit(map[string]any{"type": "control_request", "request_id": callID, "request": map[string]any{"subtype": "mcp_message", "server_name": ServerName, "message": map[string]any{
				"jsonrpc": "2.0", "id": 10 + turn, "method": "tools/call",
				"params": map[string]any{"name": "echo", "arguments": json.RawMessage(arg), "_meta": map[string]any{"claudecode/toolUseId": useID}},
			}}})
			stream(map[string]any{"type": "content_block_stop", "index": 0})
			stream(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]any{"output_tokens": 7}})
			stream(map[string]any{"type": "message_stop"})
			resp := response(callID)
			r, _ := resp["mcp_response"].(map[string]any)
			result, _ := json.Marshal(r["result"])
			logLine(fakeLine{Kind: "tool_result", Content: result})
			var got struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			json.Unmarshal(result, &got)
			var b strings.Builder
			for _, c := range got.Content {
				b.WriteString(c.Text)
			}
			emit(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": useID}}}, "parent_tool_use_id": nil})
			conv.Add("user", "message", map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": useID, "content": got.Content}}})
			logLine(fakeLine{Kind: "request", Request: conv.Sent})
			text(fmt.Sprintf("msg_%d_b", turn), "echo said: "+b.String())
		case said == "cut":
			stream(map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_cut", "usage": map[string]any{"input_tokens": 10}}})
			return 6
		case said == "fail":
			emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "errors": []string{"boom"}})
		default:
			text(fmt.Sprintf("msg_%d", turn), fmt.Sprintf("reply %d to %s (history %d)", turn, said, len(start.Transcript)))
		}
	}
}

// userText returns the text of the content of a user turn.
func userText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, b := range c {
			if blk, ok := b.(map[string]any); ok && blk["type"] == "text" {
				parts = append(parts, blk["text"].(string))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}
