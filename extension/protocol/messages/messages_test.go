package messages

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/unaquatic/catalog/gateway"
	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
)

// eventBody returns server-sent events, each a pair of event type and data.
func eventBody(events ...[2]string) io.ReadCloser {
	var b strings.Builder
	for _, ev := range events {
		b.WriteString("event: " + ev[0] + "\ndata: " + ev[1] + "\n\n")
	}
	return io.NopCloser(strings.NewReader(b.String()))
}

// event returns an event of type typ whose data is fields as JSON.
func event(typ string, fields map[string]any) [2]string {
	fields["type"] = typ
	b, _ := json.Marshal(fields)
	return [2]string{typ, string(b)}
}

// toolStart starts tool_use block index with id and input.
func toolStart(index int, id, input string) [2]string {
	return event("content_block_start", map[string]any{
		"index": index,
		"content_block": map[string]any{
			"type": "tool_use", "id": id, "name": "bash", "input": json.RawMessage(input),
		},
	})
}

// inputDelta streams partial JSON input of block index.
func inputDelta(index int, partial string) [2]string {
	return event("content_block_delta", map[string]any{
		"index": index,
		"delta": map[string]any{"type": "input_json_delta", "partial_json": partial},
	})
}

// blockStop ends block index.
func blockStop(index int) [2]string {
	return event("content_block_stop", map[string]any{"index": index})
}

// signed returns the metadata of a thinking block signed with sig.
func signed(sig string) message.ProtocolMetadata {
	return message.TextMetadata(MetadataKey, SignatureField, sig)
}

// redacted returns the metadata of a redacted_thinking block of data.
func redacted(data string) message.ProtocolMetadata {
	return message.TextMetadata(MetadataKey, RedactedField, data)
}

// Call is a tool call as its stream parts describe it.
type Call struct {
	// ID is that of the call's ToolUseStart.
	ID string
	// Deltas is the input the call's deltas built.
	Deltas string
	// End is the input of the call's ToolUseEnd, and Ends counts them.
	End  string
	Ends int
}

// TestStream_ToolCalls checks that each tool_use block streams its input
// under its own call and ends with all of it when the block stops.
func TestStream_ToolCalls(t *testing.T) {
	stream := eventStream(eventBody(
		event("message_start", map[string]any{"message": map[string]any{"id": "msg_1", "usage": map[string]int{}}}),
		// Input that streams in deltas.
		toolStart(0, "toolu_1", `{}`),
		inputDelta(0, `{"command":`),
		inputDelta(0, `"pwd"}`),
		blockStop(0),
		// Input that comes whole with the block.
		toolStart(1, "toolu_2", `{"command":"ls"}`),
		blockStop(1),
		// No input, for a tool that takes none.
		toolStart(2, "toolu_3", `{}`),
		blockStop(2),
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{}}),
		event("message_stop", map[string]any{}),
	), "provider-b", nil)

	var calls []Call
	find := func(id string) *Call {
		for i := range calls {
			if calls[i].ID == id {
				return &calls[i]
			}
		}
		t.Fatalf("input for call %q, which did not start", id)
		return nil
	}
	for part, err := range stream {
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		switch p := part.(type) {
		case agent.ToolUseStart:
			calls = append(calls, Call{ID: p.ID})
		case agent.ToolUseDelta:
			find(p.ID).Deltas += p.JSON
		case agent.ToolUseEnd:
			c := find(p.ID)
			c.End, c.Ends = string(p.Input), c.Ends+1
		}
	}

	want := []Call{
		{ID: "toolu_1", Deltas: `{"command":"pwd"}`, End: `{"command":"pwd"}`, Ends: 1},
		{ID: "toolu_2", Deltas: `{"command":"ls"}`, End: `{"command":"ls"}`, Ends: 1},
		{ID: "toolu_3", End: `{}`, Ends: 1},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %+v\nwant    %+v", calls, want)
	}
}

// TestStream_ToolCaller checks that the caller of a tool_use block stays
// with its call as protocol metadata and goes back to the API unchanged,
// and that a block without one sends none.
func TestStream_ToolCaller(t *testing.T) {
	direct := `{"type":"direct"}`
	resp, err := eventStream(eventBody(
		event("message_start", map[string]any{"message": map[string]any{"usage": map[string]int{}}}),
		event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{
			"type": "tool_use", "id": "toolu_1", "name": "bash", "input": map[string]any{}, "caller": json.RawMessage(direct),
		}}),
		inputDelta(0, `{"command":"pwd"}`),
		blockStop(0),
		toolStart(1, "toolu_2", `{}`),
		blockStop(1),
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{}}),
		event("message_stop", map[string]any{}),
	), "provider-b", nil).Collect()
	if err != nil {
		t.Fatalf("collect: %v", err)
	}

	want := []message.ContentPart{
		message.ToolUsePart{CallID: "toolu_1", Name: "bash", Input: json.RawMessage(`{"command":"pwd"}`),
			Metadata: message.ProtocolMetadata{MetadataKey: {CallerField: json.RawMessage(direct)}}},
		message.ToolUsePart{CallID: "toolu_2", Name: "bash", Input: json.RawMessage(`{}`)},
	}
	if !reflect.DeepEqual(resp.Message.Content, want) {
		t.Errorf("content = %+v\nwant      %+v", resp.Message.Content, want)
	}

	_, out := ToMessages([]agent.Message{resp.Message})
	blocks, _ := out[0].Content.([]ContentBlock)
	var got []string
	for _, block := range blocks {
		b, _ := json.Marshal(block)
		got = append(got, string(b))
	}
	wantBlocks := []string{
		`{"type":"tool_use","id":"toolu_1","name":"bash","input":{"command":"pwd"},"caller":{"type":"direct"}}`,
		`{"type":"tool_use","id":"toolu_2","name":"bash","input":{}}`,
	}
	if !reflect.DeepEqual(got, wantBlocks) {
		t.Errorf("blocks = %q\nwant     %q", got, wantBlocks)
	}
}

// TestStream_CollectsEveryBlock checks that a response's parts alone carry
// all of it: thinking with its signature, text, and a tool call, in block
// order, with the stop reason and usage.
func TestStream_CollectsEveryBlock(t *testing.T) {
	resp, err := eventStream(eventBody(
		event("message_start", map[string]any{"message": map[string]any{"usage": map[string]int{"input_tokens": 12}}}),
		event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "thinking", "thinking": ""}}),
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": "Need the "}}),
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": "files."}}),
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "signature_delta", "signature": "EqQBCgIYAh"}}),
		blockStop(0),
		event("content_block_start", map[string]any{"index": 1, "content_block": map[string]any{"type": "text", "text": ""}}),
		event("content_block_delta", map[string]any{"index": 1, "delta": map[string]any{"type": "text_delta", "text": "Listing."}}),
		blockStop(1),
		toolStart(2, "toolu_1", `{}`),
		inputDelta(2, `{"command":"ls"}`),
		blockStop(2),
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 30}}),
		event("message_stop", map[string]any{}),
	), "provider-b", nil).Collect()
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	want := []message.ContentPart{
		message.ReasoningPart{Text: "Need the files.", Metadata: signed("EqQBCgIYAh")},
		message.TextPart{Text: "Listing."},
		message.ToolUsePart{CallID: "toolu_1", Name: "bash", Input: json.RawMessage(`{"command":"ls"}`)},
	}
	if !reflect.DeepEqual(resp.Message.Content, want) {
		t.Errorf("content = %+v\nwant      %+v", resp.Message.Content, want)
	}
	if resp.StopReason != agent.StopToolUse || resp.Usage.InputTokens != 12 || resp.Usage.OutputTokens != 30 {
		t.Errorf("stop reason, usage = %q, %+v, want %q with 12 in and 30 out", resp.StopReason, resp.Usage, agent.StopToolUse)
	}
}

// staticAuth authorizes every request with itself.
type staticAuth agent.Authorization

func (a staticAuth) Authorize(context.Context, *agent.Authorization) (agent.Authorization, error) {
	return agent.Authorization(a), nil
}

// TestStream_Request checks that a request's system messages become the
// system blocks, with their cache control, and that its output limit and the
// roles of its other messages reach the API, and that a request without a
// limit sends none, for the API to reject.
func TestStream_Request(t *testing.T) {
	system := agent.Message{Role: message.RoleSystem, Content: []message.ContentPart{
		message.TextPart{Text: "Be brief.", CacheControl: &message.CacheControl{Type: "ephemeral"}},
	}}
	tests := []struct {
		name       string
		system     []agent.Message
		maxTokens  int
		wantSystem any
		wantMax    any
	}{
		{
			name: "system prompt and limit", system: []agent.Message{system}, maxTokens: 64000,
			wantSystem: []any{map[string]any{"type": "text", "text": "Be brief.", "cache_control": map[string]any{"type": "ephemeral"}}},
			wantMax:    float64(64000),
		},
		{name: "neither", wantSystem: nil, wantMax: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
				}
			}))
			defer srv.Close()

			p := New(Init{Auth: staticAuth{Kind: agent.CredentialAPIKey, Token: "key"}, BaseURL: srv.URL})
			stream, err := p.Model("model-x").Stream(t.Context(), agent.Request{
				Messages:  append(tt.system, agent.NewUserMessage("hi"), agent.NewAgentMessage("hello")),
				MaxTokens: tt.maxTokens,
			})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			for range stream {
			}

			var roles []any
			for _, m := range body["messages"].([]any) {
				roles = append(roles, m.(map[string]any)["role"])
			}
			if !reflect.DeepEqual(body["system"], tt.wantSystem) || body["max_tokens"] != tt.wantMax || !reflect.DeepEqual(roles, []any{"user", "assistant"}) {
				t.Errorf("system, max_tokens, roles = %v, %v, %v, want %v, %v, [user assistant]", body["system"], body["max_tokens"], roles, tt.wantSystem, tt.wantMax)
			}
		})
	}
}

// toolsMessage returns a system message holding text, when not empty, and
// then defs, the whole set of tools from it on.
func toolsMessage(text string, defs ...agent.ToolDefinition) agent.Message {
	m := agent.Message{Role: message.RoleSystem}
	if text != "" {
		m.Content = append(m.Content, message.TextPart{Text: text})
	}
	m.Content = append(m.Content, message.ToolSetPart{Tools: defs})
	return m
}

// Tool definitions of the tool change tests.
var (
	readTool    = agent.ToolDefinition{Name: "read", Description: "Read a file.", InputSchema: agent.InputSchema{Type: "object"}}
	readToolNew = agent.ToolDefinition{Name: "read", Description: "Read a file or a folder.", InputSchema: agent.InputSchema{Type: "object"}}
	bashTool    = agent.ToolDefinition{Name: "bash", InputSchema: agent.InputSchema{Type: "object"}}
	grepTool    = agent.ToolDefinition{Name: "grep", InputSchema: agent.InputSchema{Type: "object"}}
)

// changedHistory returns a session whose tools change before its second
// prompt, as the app stores the change: read changes, bash goes and grep
// comes.
func changedHistory() []agent.Message {
	return []agent.Message{
		toolsMessage("Be brief.", bashTool, readTool),
		agent.NewUserMessage("hi"),
		agent.NewAgentMessage("hello"),
		toolsMessage("", grepTool, readToolNew),
		agent.NewUserMessage("again"),
		agent.NewAgentMessage("done"),
	}
}

// TestToolChangeMessages checks that the first set of tools is the
// request's, that a later set becomes a system message after the user turn
// that follows it, defining each tool that is new or changed and removing
// each that is gone, and that the request before the reply ends with that
// message and opens the request after it, so the prefix stays the same.
func TestToolChangeMessages(t *testing.T) {
	msgs := changedHistory()
	system, out, tools, changed, ok := ToolChangeMessages(msgs)
	if !ok || !changed {
		t.Fatalf("changed, ok = %v, %v; want both", changed, ok)
	}
	if len(system) != 1 || system[0].Text != "Be brief." {
		t.Errorf("system = %+v, want the opening text alone", system)
	}
	if !agent.SameTools(tools, []agent.ToolDefinition{bashTool, readTool}) {
		t.Errorf("tools = %+v, want the opening set", tools)
	}
	var roles []string
	for _, m := range out {
		roles = append(roles, m.Role)
	}
	if want := []string{"user", "assistant", "user", "system", "assistant"}; !reflect.DeepEqual(roles, want) {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	newRead, grep := toToolDefs([]agent.ToolDefinition{readToolNew})[0], toToolDefs([]agent.ToolDefinition{grepTool})[0]
	want := []ContentBlock{
		{Type: "tool_addition", Tool: &ToolTarget{Type: "tool_definition", Definition: &grep}},
		{Type: "tool_addition", Tool: &ToolTarget{Type: "tool_definition", Definition: &newRead}},
		{Type: "tool_removal", Tool: &ToolTarget{Type: "tool_reference", Name: "bash"}},
	}
	if got := out[3].Content; !reflect.DeepEqual(got, want) {
		t.Errorf("change = %+v, want %+v", got, want)
	}
	data, err := json.Marshal(out[3])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `{"type":"tool_removal","tool":{"type":"tool_reference","name":"bash"}}`) {
		t.Errorf("change sent as %s, want the removal by reference", data)
	}

	_, before, _, _, ok := ToolChangeMessages(msgs[:len(msgs)-1])
	if !ok || !reflect.DeepEqual(before, out[:len(before)]) || len(before) != len(out)-1 {
		t.Errorf("request before the reply = %+v, want all but the reply of %+v", before, out)
	}
}

// TestToolChangeMessages_Unplaced checks the changes a request cannot send
// where they happen: one only an assistant turn comes before, and the
// removal of a tool that the request's tools do not declare, and that a
// session whose tools never change sends none.
func TestToolChangeMessages_Unplaced(t *testing.T) {
	afterReply := []agent.Message{
		toolsMessage("", readTool), agent.NewUserMessage("hi"), agent.NewAgentMessage("hello"), toolsMessage("", grepTool, readTool),
	}
	if _, _, _, _, ok := ToolChangeMessages(afterReply); ok {
		t.Error("placed a change that only a reply comes before")
	}
	added := []agent.Message{
		toolsMessage("", readTool), agent.NewUserMessage("hi"), agent.NewAgentMessage("hello"),
		toolsMessage("", grepTool, readTool), agent.NewUserMessage("again"), agent.NewAgentMessage("done"),
		toolsMessage("", readTool), agent.NewUserMessage("third"),
	}
	if _, _, _, _, ok := ToolChangeMessages(added); ok {
		t.Error("removed by reference a tool that a change defined")
	}
	same := []agent.Message{
		toolsMessage("Be brief.", readTool), agent.NewUserMessage("hi"), agent.NewAgentMessage("hello"),
		agent.NewSystemMessage("Be terse."), agent.NewUserMessage("again"),
	}
	if _, _, tools, changed, ok := ToolChangeMessages(same); !ok || changed || len(tools) != 1 {
		t.Errorf("text alone: tools, changed, ok = %v, %v, %v; want read, false, true", tools, changed, ok)
	}
}

// TestToolChangeMessages_Emptied checks that an empty set withdraws every
// tool the set before it offered.
func TestToolChangeMessages_Emptied(t *testing.T) {
	_, out, _, changed, ok := ToolChangeMessages([]agent.Message{
		toolsMessage("", bashTool, readTool), agent.NewUserMessage("hi"), agent.NewAgentMessage("hello"),
		toolsMessage(""), agent.NewUserMessage("again"),
	})
	if !ok || !changed {
		t.Fatalf("changed, ok = %v, %v; want both", changed, ok)
	}
	want := []ContentBlock{
		{Type: "tool_removal", Tool: &ToolTarget{Type: "tool_reference", Name: "bash"}},
		{Type: "tool_removal", Tool: &ToolTarget{Type: "tool_reference", Name: "read"}},
	}
	if last := out[len(out)-1]; last.Role != "system" || !reflect.DeepEqual(last.Content, want) {
		t.Errorf("last message = %+v, want both tools withdrawn", last)
	}
}

// TestStream_ToolChanges checks that a request that sets ToolChanges sends
// the change in the conversation, the opening tools at its start and the
// beta, that one that does not offers the tools in force there, and that a
// client that caches turns on automatic caching.
func TestStream_ToolChanges(t *testing.T) {
	for _, tt := range []struct {
		name        string
		toolChanges bool
		cache       bool
		wantTools   []string
		wantBeta    bool
		wantRoles   []any
	}{
		{"changes", true, true, []string{"bash", "read"}, true, []any{"user", "assistant", "user", "system", "assistant"}},
		{"tools in force", false, false, []string{"grep", "read"}, false, []any{"user", "assistant", "user", "assistant"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var body map[string]any
			var beta string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				beta = r.Header.Get(BetaHeader)
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
				}
			}))
			defer srv.Close()

			p := New(Init{Auth: staticAuth{Kind: agent.CredentialAPIKey, Token: "key"}, BaseURL: srv.URL, Cache: tt.cache})
			stream, err := p.Model("model-x").Stream(t.Context(), agent.Request{
				Messages: changedHistory(), Tools: []agent.ToolDefinition{grepTool, readToolNew},
				MaxTokens: 1000, ToolChanges: tt.toolChanges,
			})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			for range stream {
			}

			var names []string
			for _, d := range body["tools"].([]any) {
				names = append(names, d.(map[string]any)["name"].(string))
			}
			var roles []any
			for _, m := range body["messages"].([]any) {
				roles = append(roles, m.(map[string]any)["role"])
			}
			if !reflect.DeepEqual(names, tt.wantTools) || !reflect.DeepEqual(roles, tt.wantRoles) {
				t.Errorf("tools, roles = %v, %v; want %v, %v", names, roles, tt.wantTools, tt.wantRoles)
			}
			if got := strings.Contains(beta, InlineToolsBeta); got != tt.wantBeta {
				t.Errorf("beta header %q, want the inline tools beta: %v", beta, tt.wantBeta)
			}
			if _, got := body["cache_control"]; got != tt.cache {
				t.Errorf("cache_control = %v, want it set: %v", body["cache_control"], tt.cache)
			}
		})
	}
}

// controls returns reasoning controls with an effort control listing
// levels, and a token budget of at least lo tokens when lo is positive.
func controls(lo int, levels ...string) gateway.Reasoning {
	c := gateway.Reasoning{}
	for _, l := range levels {
		c.Efforts = append(c.Efforts, gateway.Effort(l))
	}
	if lo > 0 {
		c.Budget = &gateway.Budget{Min: lo}
	}
	return c
}

// The reasoning controls that models have, as the catalog lists them.
var (
	// budgetOnly takes a token budget alone.
	budgetOnly = controls(1024)
	// budgetEffort takes a budget and efforts up to high.
	budgetEffort = controls(1024, "low", "medium", "high")
	// budgetMax takes a budget and efforts up to max.
	budgetMax = controls(1024, "low", "medium", "high", "max")
	// effortMax takes efforts up to max alone.
	effortMax = controls(0, "low", "medium", "high", "xhigh", "max")
	// effortMaxOff is effortMax whose reasoning can be turned off, by the
	// effort none.
	effortMaxOff = func() gateway.Reasoning {
		c := controls(0, "none", "low", "medium", "high", "xhigh", "max")
		c.Mandatory = new(false)
		return c
	}()
)

// TestAdaptiveThinking checks that a model thinks adaptively when its effort
// control lists max, whether or not it takes a budget too, and that one that
// takes a budget alone, or an effort without max, does not.
func TestAdaptiveThinking(t *testing.T) {
	tests := []struct {
		name    string
		options gateway.Reasoning
		want    bool
	}{
		{"budget alone", budgetOnly, false},
		{"budget and effort", budgetEffort, false},
		{"budget and effort max", budgetMax, true},
		{"effort max", effortMax, true},
	}
	for _, tt := range tests {
		if got := AdaptiveThinking(tt.options); got != tt.want {
			t.Errorf("AdaptiveThinking(%s) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestSetReasoning checks what each model's controls send at a level: the
// level as the effort, with adaptive thinking, which interleaves by itself,
// also on a model that takes a budget but thinks adaptively, or extended
// thinking at the level's budget, which leaves room for the answer and
// interleaves between tool calls; and nothing without a level, as for a
// model that lists no effort levels.
func TestSetReasoning(t *testing.T) {
	summarized := func(m map[string]any) map[string]any { m["display"] = "summarized"; return m }
	interleaved := map[string]string{BetaHeader: "interleaved-thinking-2025-05-14"}
	// at returns the reasoning of a model with options at level, as Stream
	// sets it.
	at := func(level agent.ReasoningEffort, options gateway.Reasoning) *agent.Reasoning {
		return agent.ReasoningFor(gateway.Offering{Reasoning: &options}, level)
	}
	tests := []struct {
		name         string
		reasoning    *agent.Reasoning
		maxTokens    int
		wantThinking any
		wantEffort   any
		wantHeaders  map[string]string
	}{
		{name: "nil"},
		{name: "no level", reasoning: at("", effortMax)},
		{name: "budget alone lists no levels", reasoning: at("high", budgetOnly)},
		{
			name: "budget", reasoning: at("medium", budgetEffort), maxTokens: 64000,
			wantThinking: summarized(map[string]any{"type": "enabled", "budget_tokens": 8192}),
			wantEffort:   map[string]any{"effort": "medium"},
			wantHeaders:  interleaved,
		},
		{
			name: "budget cut to leave room", reasoning: at("high", budgetEffort), maxTokens: 4096,
			wantThinking: summarized(map[string]any{"type": "enabled", "budget_tokens": 3072}),
			wantEffort:   map[string]any{"effort": "high"},
			wantHeaders:  interleaved,
		},
		{
			name: "no room for a budget", reasoning: at("low", budgetEffort), maxTokens: 1500,
			wantEffort: map[string]any{"effort": "low"},
		},
		{
			name: "adaptive though it takes a budget", reasoning: at("max", budgetMax), maxTokens: 128000,
			wantThinking: summarized(map[string]any{"type": "adaptive"}),
			wantEffort:   map[string]any{"effort": "max"},
		},
		{
			name: "effort", reasoning: at("xhigh", effortMax),
			wantThinking: summarized(map[string]any{"type": "adaptive"}),
			wantEffort:   map[string]any{"effort": "xhigh"},
		},
		{
			name: "off", reasoning: at("none", effortMaxOff),
			wantThinking: map[string]any{"type": "disabled"},
		},
		{name: "off where reasoning cannot be turned off", reasoning: at("none", effortMax)},
		{
			name: "effort flow does not know", reasoning: at("xxxhigh", controls(0, "low", "high", "max", "xxxhigh")),
			wantThinking: summarized(map[string]any{"type": "adaptive"}),
			wantEffort:   map[string]any{"effort": "xxxhigh"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := map[string]any{}
			headers := SetReasoning(body, tt.reasoning, tt.maxTokens)
			if !reflect.DeepEqual(body["thinking"], tt.wantThinking) || !reflect.DeepEqual(body["output_config"], tt.wantEffort) {
				t.Errorf("thinking, output_config = %v, %v, want %v, %v", body["thinking"], body["output_config"], tt.wantThinking, tt.wantEffort)
			}
			if !reflect.DeepEqual(headers, tt.wantHeaders) {
				t.Errorf("headers = %v, want %v", headers, tt.wantHeaders)
			}
		})
	}
}

// TestStream_Mode checks that a mode's body fields and headers reach the
// API beside the provider's own.
func TestStream_Mode(t *testing.T) {
	var body map[string]any
	var header http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
	}))
	defer srv.Close()

	p := New(Init{Auth: staticAuth{Kind: agent.CredentialAPIKey, Token: "key"}, BaseURL: srv.URL})
	stream, err := p.Model("model-a").Stream(t.Context(), agent.Request{
		Messages:  []agent.Message{agent.NewUserMessage("hi")},
		MaxTokens: 64000,
		Reasoning: &agent.Reasoning{Effort: "high", Controls: effortMax},
		Body:      map[string]any{"speed": "fast"},
		Headers:   map[string]string{BetaHeader: "fast-mode-2026-02-01"},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range stream {
	}
	if body["speed"] != "fast" || body["model"] != "model-a" || body["output_config"] == nil {
		t.Errorf("body = %v, want speed fast beside the model and effort", body)
	}
	if got := header.Get(BetaHeader); got != "fast-mode-2026-02-01" {
		t.Errorf("%s = %q", BetaHeader, got)
	}
	if got := header.Get("x-api-key"); got != "key" {
		t.Errorf("x-api-key = %q, want key", got)
	}
}

// TestStream_RedactedThinking checks that a redacted_thinking block, which
// comes whole, becomes a reasoning part whose metadata holds the encrypted
// reasoning, in its place among the other blocks.
func TestStream_RedactedThinking(t *testing.T) {
	resp, err := eventStream(eventBody(
		event("message_start", map[string]any{"message": map[string]any{"usage": map[string]int{}}}),
		event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "thinking", "thinking": ""}}),
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": "Plan."}}),
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "signature_delta", "signature": "sig"}}),
		blockStop(0),
		event("content_block_start", map[string]any{"index": 1, "content_block": map[string]any{"type": "redacted_thinking", "data": "EmwKAhgB"}}),
		blockStop(1),
		toolStart(2, "toolu_1", `{"command":"ls"}`),
		blockStop(2),
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{}}),
		event("message_stop", map[string]any{}),
	), "provider-b", nil).Collect()
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := []message.ContentPart{
		message.ReasoningPart{Text: "Plan.", Metadata: signed("sig")},
		message.ReasoningPart{Metadata: redacted("EmwKAhgB")},
		message.ToolUsePart{CallID: "toolu_1", Name: "bash", Input: json.RawMessage(`{"command":"ls"}`)},
	}
	if !reflect.DeepEqual(resp.Message.Content, want) {
		t.Errorf("content = %+v\nwant      %+v", resp.Message.Content, want)
	}
}

// TestToMessages_Reasoning checks how reasoning goes back to the API:
// redacted reasoning as redacted_thinking, signed reasoning as thinking,
// unsigned reasoning, as a stop mid-thought leaves it, or reasoning that
// another format signed, as text, and empty unsigned reasoning not at all,
// with a message it empties left out.
func TestToMessages_Reasoning(t *testing.T) {
	agentMessage := func(parts ...message.ContentPart) agent.Message {
		return agent.Message{Role: message.RoleAgent, Content: parts}
	}
	_, out := ToMessages([]agent.Message{
		agent.NewUserMessage("list files"),
		agentMessage(
			message.ReasoningPart{Text: "Plan.", Metadata: signed("sig")},
			message.ReasoningPart{Metadata: redacted("EmwKAhgB")},
			message.ToolUsePart{CallID: "toolu_1", Name: "bash", Input: json.RawMessage(`{}`)},
		),
		{Role: message.RoleUser, Content: []message.ContentPart{message.ToolResultPart{ToolUseID: "toolu_1", Text: "go.mod"}}},
		agentMessage(message.ReasoningPart{Text: "I was thinking abo"}),
		agentMessage(message.ReasoningPart{Text: "Another format's.", Metadata: message.TextMetadata("proto-b", SignatureField, "x")}),
		agentMessage(message.ReasoningPart{Text: "  "}, message.ReasoningPart{}),
		agentMessage(message.ReasoningPart{Metadata: signed("omitted")}, message.TextPart{Text: "Done."}),
		agent.NewUserMessage("go on"),
	})
	// A message's content is its compact string or its blocks, each as JSON.
	var got [][]string
	for _, m := range out {
		blocks, ok := m.Content.([]ContentBlock)
		if !ok {
			b, _ := json.Marshal(m.Content)
			got = append(got, []string{string(b)})
			continue
		}
		var encoded []string
		for _, block := range blocks {
			b, _ := json.Marshal(block)
			encoded = append(encoded, string(b))
		}
		got = append(got, encoded)
	}

	want := [][]string{
		{`"list files"`},
		{
			`{"type":"thinking","thinking":"Plan.","signature":"sig"}`,
			`{"type":"redacted_thinking","data":"EmwKAhgB"}`,
			`{"type":"tool_use","id":"toolu_1","name":"bash","input":{}}`,
		},
		{`{"type":"tool_result","tool_use_id":"toolu_1","content":"go.mod"}`},
		{`{"type":"text","text":"I was thinking abo"}`},
		{`{"type":"text","text":"Another format's."}`},
		// Signed reasoning whose text the model omitted still names it.
		{`{"type":"thinking","thinking":"","signature":"omitted"}`, `{"type":"text","text":"Done."}`},
		{`"go on"`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("messages = %q\nwant       %q", got, want)
	}
}

// TestStream_InterleavedThinking checks that a request with extended
// thinking asks for it to interleave, beside the beta a mode adds, and that
// one with adaptive thinking adds no beta of its own.
func TestStream_InterleavedThinking(t *testing.T) {
	tests := []struct {
		name      string
		reasoning *agent.Reasoning
		want      string
	}{
		{name: "budget", reasoning: &agent.Reasoning{Effort: "medium", Controls: budgetEffort}, want: "interleaved-thinking-2025-05-14,fast-mode-2026-02-01"},
		{name: "adaptive", reasoning: &agent.Reasoning{Effort: "high", Controls: effortMax}, want: "fast-mode-2026-02-01"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var header http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				header = r.Header
			}))
			defer srv.Close()

			p := New(Init{Auth: staticAuth{Kind: agent.CredentialAPIKey, Token: "key"}, BaseURL: srv.URL})
			stream, err := p.Model("model-x").Stream(t.Context(), agent.Request{
				Messages:  []agent.Message{agent.NewUserMessage("hi")},
				MaxTokens: 64000,
				Reasoning: tt.reasoning,
				Headers:   map[string]string{BetaHeader: "fast-mode-2026-02-01"},
			})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			for range stream {
			}
			if got := header.Get(BetaHeader); got != tt.want {
				t.Errorf("%s = %q, want %q", BetaHeader, got, tt.want)
			}
		})
	}
}

// TestStream_RawPredict checks a request as a cloud's raw predict endpoint
// takes it: to the model's streamRawPredict URL with the cloud's access
// token as a bearer token, and a body that names RawPredictVersion and not
// the model.
func TestStream_RawPredict(t *testing.T) {
	var path, auth, version string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, version = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get(VersionHeader)
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, "event: message_stop\ndata: {}\n\n")
	}))
	defer srv.Close()
	p := New(Init{Name: "provider-c", Auth: staticAuth{Kind: agent.CredentialOAuth, Token: "ya29"},
		BaseURL: srv.URL + "/v1/projects/p/locations/global/publishers/lab-b/models", RawPredict: true})
	resp, err := p.Model("model-b@20250929").Stream(t.Context(), agent.Request{Messages: []agent.Message{agent.NewUserMessage("hi")}, MaxTokens: 1000})
	if err != nil {
		t.Fatal(err)
	}
	resp.Collect()
	if path != "/v1/projects/p/locations/global/publishers/lab-b/models/model-b@20250929:streamRawPredict" || auth != "Bearer ya29" || version != "" {
		t.Errorf("request to %s, Authorization %q, %s %q", path, auth, VersionHeader, version)
	}
	if _, ok := body["model"]; ok || body[VersionField] != RawPredictVersion || body["max_tokens"] != float64(1000) {
		t.Errorf("body = %v, want RawPredictVersion and no model", body)
	}
}

// TestStream_RateLimited checks that HTTP 429 responses preserve their body
// and remain retryable regardless of credentials or error text.
func TestStream_RateLimited(t *testing.T) {
	const generic = `{"type":"error","error":{"type":"rate_limit_error","message":"Error"},"request_id":"req_1"}`
	const limited = `{"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed your rate limit"}}`
	oauth := staticAuth{Kind: agent.CredentialOAuth, Token: "sk-ant-oat"}
	for _, tt := range []struct {
		name       string
		auth       staticAuth
		rawPredict bool
		reply      string
	}{
		{name: "oauth generic error", auth: oauth, reply: generic},
		{name: "oauth rate limited", auth: oauth, reply: limited},
		{name: "api key", auth: staticAuth{Kind: agent.CredentialAPIKey, Token: "key"}, reply: generic},
		{name: "raw predict", auth: oauth, rawPredict: true, reply: generic},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, tt.reply)
			}))
			defer srv.Close()
			p := New(Init{Name: "provider-b", Auth: tt.auth, BaseURL: srv.URL, RawPredict: tt.rawPredict})
			_, err := p.Model("model-c").Stream(t.Context(), agent.Request{Messages: []agent.Message{agent.NewUserMessage("hi")}, MaxTokens: 1000})
			respErr, ok := errors.AsType[*agent.ResponseError](err)
			if !ok || respErr.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("error = %#v, want a 429 response error", err)
			}
			if want := "provider-b response error (429): " + tt.reply; err.Error() != want {
				t.Errorf("error text = %q, want %q", err.Error(), want)
			}
			if !agent.Classify(err).Retryable {
				t.Errorf("Classify(%v).Retryable = false, want true", err)
			}
		})
	}
}

// TestToMessages_ToolResultAttachments checks that a tool result's text goes
// as its content alone, and that with attachments its content is a text
// block and then an image block for an image and a document block for any
// other file, inline.
func TestToMessages_ToolResultAttachments(t *testing.T) {
	result := message.ToolResultPart{ToolUseID: "c1", Text: "Read image shot.png", Attachments: []message.FilePart{
		{Data: "aW1n", MediaType: "image/png", Filename: "shot.png"},
		{Data: "cGRm", MediaType: "application/pdf", Filename: "spec.pdf"},
	}}
	plain := message.ToolResultPart{ToolUseID: "c2", Text: "ok"}
	_, msgs := ToMessages([]agent.Message{{Role: message.RoleUser, Content: []message.ContentPart{result, plain}}})
	got, err := json.Marshal(msgs[0].Content)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"tool_result","tool_use_id":"c1","content":[` +
		`{"type":"text","text":"Read image shot.png"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aW1n"}},` +
		`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"cGRm"}}]},` +
		`{"type":"tool_result","tool_use_id":"c2","content":"ok"}]`
	if string(got) != want {
		t.Errorf("content =\n%s\nwant\n%s", got, want)
	}
}

// TestToMessages_PromptFiles checks that the files a prompt attaches follow
// its text, as tool results send theirs: an image block for an image and a
// document block for any other file, inline.
func TestToMessages_PromptFiles(t *testing.T) {
	_, msgs := ToMessages([]agent.Message{{Role: message.RoleUser, Content: []message.ContentPart{
		message.TextPart{Text: "compare"},
		message.FilePart{Data: "aW1n", MediaType: "image/png", Filename: "shot.png"},
		message.FilePart{Data: "cGRm", MediaType: "application/pdf", Filename: "spec.pdf"},
	}}})
	got, err := json.Marshal(msgs[0].Content)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"text","text":"compare"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aW1n"}},` +
		`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"cGRm"}}]`
	if string(got) != want {
		t.Errorf("content =\n%s\nwant\n%s", got, want)
	}
}
