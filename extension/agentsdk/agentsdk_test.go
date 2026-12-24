package agentsdk

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/unaquatic/catalog/gateway"
	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/config"
)

// fake returns a provider whose processes are the fake claude command,
// which logs what it is given to the file whose path it returns.
func fake(t *testing.T) (*Provider, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "claude.log")
	configDir := t.TempDir()
	env := append(os.Environ(), fakeEnv+"=1", fakeLogEnv+"="+logPath, "CLAUDE_CONFIG_DIR="+configDir, "CLAUDECODE=1")
	sessions := NewSessions(Options{Command: os.Args[0], Dir: t.TempDir(), Environ: env, ConfigDir: configDir, StartTimeout: 20 * time.Second})
	t.Cleanup(func() {
		sessions.mu.Lock()
		for _, s := range sessions.sessions {
			if s.Process != nil {
				s.Process.Close()
			}
		}
		sessions.mu.Unlock()
	})
	return &Provider{ID: ProviderID, Sessions: sessions}, logPath
}

// fakeLog returns the lines the fake logged to path.
func fakeLog(t *testing.T, path string) []fakeLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []fakeLine
	for line := range strings.Lines(string(data)) {
		var l fakeLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return out
}

// starts returns the start lines of log.
func starts(log []fakeLine) []fakeLine {
	return slices.DeleteFunc(slices.Clone(log), func(l fakeLine) bool { return l.Kind != "start" })
}

// echoTool is the tool the fake calls.
var echoTool = agent.ToolDefinition{Name: "echo", Description: "Echo text.", InputSchema: agent.InputSchema{
	Type: "object", Properties: map[string]agent.PropertySchema{"text": {Type: "string"}}, Required: []string{"text"},
}}

// ask sends a request of msgs, in conversation session-a, to the model of
// p, and returns the whole response.
func ask(t *testing.T, p *Provider, msgs ...agent.Message) *agent.Response {
	t.Helper()
	resp, err := askErr(t, p, "session-a", msgs...)
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	return resp
}

// askErr sends a request of msgs, in conversation key, to the model of p,
// and returns the whole response or why it failed.
func askErr(t *testing.T, p *Provider, key string, msgs ...agent.Message) (*agent.Response, error) {
	t.Helper()
	all := append([]agent.Message{agent.NewSystemMessage("Be brief.")}, msgs...)
	stream, err := p.Model("model-x").Stream(t.Context(), agent.Request{
		Messages: all, Tools: []agent.ToolDefinition{echoTool}, CacheKey: key, MaxTokens: 4096,
		Reasoning: &agent.Reasoning{Effort: agent.EffortHigh},
	})
	if err != nil {
		return nil, err
	}
	return stream.Collect()
}

// TestStream_Prompts checks that the turns of a conversation go to one
// process, started with the system prompt, the model, the reasoning, the
// output limit and the tools of the request, and without the CLI's own
// tools, settings and slash commands.
func TestStream_Prompts(t *testing.T) {
	p, logPath := fake(t)
	first := ask(t, p, agent.NewUserMessage("hi"))
	if got := first.Message.TextContent(); got != "reply 1 to hi (history 0)" {
		t.Errorf("first reply = %q", got)
	}
	if first.StopReason != agent.StopEndTurn || first.Usage.InputTokens != 10 || first.Usage.OutputTokens != 5 {
		t.Errorf("stop, usage = %q, %+v; want end_turn, 10 in and 5 out", first.StopReason, first.Usage)
	}
	second := ask(t, p, agent.NewUserMessage("hi"), first.Message, agent.NewUserMessage("again"))
	if got := second.Message.TextContent(); got != "reply 2 to again (history 0)" {
		t.Errorf("second reply = %q, want the same process's second turn", got)
	}

	log := fakeLog(t, logPath)
	st := starts(log)
	if len(st) != 1 {
		t.Fatalf("started %d processes, want 1", len(st))
	}
	s := st[0]
	if s.System != "Be brief." || !slices.Equal(s.Tools, []string{"echo"}) {
		t.Errorf("system, tools = %q, %v; want the request's", s.System, s.Tools)
	}
	for _, want := range []string{"--model=model-x", "--tools=", "--setting-sources=", "--disable-slash-commands", "--effort=high", "--strict-mcp-config", "--no-session-persistence"} {
		if !slices.Contains(s.Args, want) {
			t.Errorf("args %v lack %s", s.Args, want)
		}
	}
	if slices.ContainsFunc(s.Args, func(a string) bool { return strings.HasPrefix(a, "--resume") }) {
		t.Errorf("args %v resume a transcript, want none for a new conversation", s.Args)
	}
	if s.Env["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] != "4096" || s.Env["CLAUDECODE"] != "" || s.Env["CLAUDE_CODE_ENTRYPOINT"] != "sdk-go" || s.Env["MCP_TOOL_TIMEOUT"] == "" {
		t.Errorf("env = %v, want the output limit, the SDK's entry point and tool timeout, and no CLAUDECODE", s.Env)
	}
}

// TestStream_ToolCalls checks that a response's tool calls end its stream,
// named by flow's names, and that the request that sends their results
// answers the calls the process waits on, in the same process.
func TestStream_ToolCalls(t *testing.T) {
	p, logPath := fake(t)
	prompt := agent.NewUserMessage("call echo kiwi")
	first := ask(t, p, prompt)
	if first.StopReason != agent.StopToolUse || len(first.Message.Content) != 1 {
		t.Fatalf("first response = %+v, want one tool call", first)
	}
	call := first.Message.Content[0].(message.ToolUsePart)
	if call.Name != "echo" || string(call.Input) != `{"text":"kiwi"}` {
		t.Errorf("call = %s %s, want echo of kiwi", call.Name, call.Input)
	}
	result := agent.Message{Role: message.RoleUser, Content: []message.ContentPart{message.ToolResultPart{ToolUseID: call.CallID, Name: "echo", Text: "KIWI!"}}}
	second := ask(t, p, prompt, first.Message, result)
	if got := second.Message.TextContent(); got != "echo said: KIWI!" {
		t.Errorf("second reply = %q, want the call's result echoed", got)
	}
	if n := len(starts(fakeLog(t, logPath))); n != 1 {
		t.Errorf("started %d processes, want 1", n)
	}
}

// TestStream_Replay checks that a request whose history the process does
// not hold, as after an undo, goes to a new process, which resumes the
// history from a transcript, its tool calls named as the model knows them,
// and is sent the request's last prompt.
func TestStream_Replay(t *testing.T) {
	p, logPath := fake(t)
	ask(t, p, agent.NewUserMessage("hi"))

	call := message.ToolUsePart{CallID: "toolu_old", Name: "echo", Input: json.RawMessage(`{"text":"x"}`)}
	hist := []agent.Message{
		agent.NewUserMessage("earlier"),
		{Role: message.RoleAgent, Content: []message.ContentPart{call}},
		{Role: message.RoleUser, Content: []message.ContentPart{message.ToolResultPart{ToolUseID: "toolu_old", Text: "X"}}},
		agent.NewAgentMessage("done"),
		agent.NewUserMessage("next"),
	}
	resp := ask(t, p, hist...)
	if got := resp.Message.TextContent(); got != "reply 1 to next (history 4)" {
		t.Errorf("reply = %q, want a new process's first turn over 4 resumed messages", got)
	}
	st := starts(fakeLog(t, logPath))
	if len(st) != 2 {
		t.Fatalf("started %d processes, want 2", len(st))
	}
	if !slices.ContainsFunc(st[1].Args, func(a string) bool { return strings.HasPrefix(a, "--resume=") }) {
		t.Errorf("second start's args %v resume no transcript", st[1].Args)
	}
	transcript := string(st[1].Transcript[1])
	if !strings.Contains(transcript, `"name":"`+ModelToolName("echo")+`"`) {
		t.Errorf("transcript's tool call = %s, want it named %s", transcript, ModelToolName("echo"))
	}
	if entries, _ := filepath.Glob(filepath.Join(p.Sessions.Options.ConfigDir, "projects", "*", "*.jsonl")); len(entries) != 0 {
		t.Errorf("transcripts left behind: %v", entries)
	}
}

// TestStream_ReplayResults checks that a new process for a history that
// ends with the results of tool calls, as a stopped run that goes on sends
// it, resumes them in the transcript, and is sent ContinuePrompt.
func TestStream_ReplayResults(t *testing.T) {
	p, logPath := fake(t)
	call := message.ToolUsePart{CallID: "toolu_old", Name: "echo", Input: json.RawMessage(`{"text":"x"}`)}
	resp := ask(t, p,
		agent.NewUserMessage("earlier"),
		agent.Message{Role: message.RoleAgent, Content: []message.ContentPart{call}},
		agent.Message{Role: message.RoleUser, Content: []message.ContentPart{message.ToolResultPart{ToolUseID: "toolu_old", Text: message.InterruptedError, IsError: true}}},
	)
	if got := resp.Message.TextContent(); got != "reply 1 to "+ContinuePrompt+" (history 3)" {
		t.Errorf("reply = %q, want the continue prompt over 3 resumed messages", got)
	}
	log := fakeLog(t, logPath)
	if !strings.Contains(string(starts(log)[0].Transcript[2]), `"tool_result"`) {
		t.Errorf("transcript's last message = %s, want the results", starts(log)[0].Transcript[2])
	}
}

// TestStream_Error checks that a turn the CLI ends in failure ends the
// stream with its errors, and stops the process.
func TestStream_Error(t *testing.T) {
	p, _ := fake(t)
	_, err := askErr(t, p, "session-a", agent.NewUserMessage("fail"))
	if re, ok := errors.AsType[*agent.ResponseError](err); !ok || re.Message != "boom" || re.Provider != string(ProviderID) {
		t.Errorf("error = %v, want the result's boom from %s", err, ProviderID)
	}
	if n := p.Sessions.Len(); n != 0 {
		t.Errorf("%d processes left, want none", n)
	}
}

// TestStream_SideRequest checks that a request of a conversation that goes
// on from none of its processes, as the one that titles a session, gets a
// process of its own, and leaves the conversation's turns theirs.
func TestStream_SideRequest(t *testing.T) {
	p, logPath := fake(t)
	first := ask(t, p, agent.NewUserMessage("hi"))
	ask(t, p, agent.NewUserMessage("title this"))
	second := ask(t, p, agent.NewUserMessage("hi"), first.Message, agent.NewUserMessage("again"))
	if got := second.Message.TextContent(); got != "reply 2 to again (history 0)" {
		t.Errorf("turn after the side request = %q, want the first process's second turn", got)
	}
	if n := len(starts(fakeLog(t, logPath))); n != 2 {
		t.Errorf("started %d processes, want 2", n)
	}
}

// TestStream_Once checks that a request that is Once, as those that title a
// session and transform its replies, stops its process once it has answered,
// and that the conversation it is beside goes on in its own, from its first
// turn on, however many there are.
func TestStream_Once(t *testing.T) {
	p, logPath := fake(t)
	once := func(text string) {
		t.Helper()
		stream, err := p.Model("model-x").Stream(t.Context(), agent.Request{
			Messages: []agent.Message{agent.NewSystemMessage("Sum up."), agent.NewUserMessage(text)}, CacheKey: "session-a", Once: true})
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := stream.Collect(); err != nil || resp.Message.TextContent() != "reply 1 to "+text+" (history 0)" {
			t.Fatalf("reply to %q = %+v, %v; want a new process's first", text, resp, err)
		}
	}
	first := ask(t, p, agent.NewUserMessage("hi"))
	const beside = 2 * DefaultMaxProcesses
	for range beside {
		once("title this")
		if n := p.Sessions.Len(); n != 1 {
			t.Fatalf("%d processes left, want the conversation's alone", n)
		}
	}
	second := ask(t, p, agent.NewUserMessage("hi"), first.Message, agent.NewUserMessage("again"))
	if got := second.Message.TextContent(); got != "reply 2 to again (history 0)" {
		t.Errorf("next turn = %q, want the first process's second", got)
	}
	if n := len(starts(fakeLog(t, logPath))); n != 1+beside {
		t.Errorf("started %d processes, want one for the conversation and %d beside it", n, beside)
	}
}

// TestEvict checks which idle sessions stop beyond the limit: the least
// recently used, whichever conversation they are of, and no busy one.
func TestEvict(t *testing.T) {
	now := time.Now()
	busy := &Session{Key: "a", busy: true}
	old := &Session{Key: "b", used: now.Add(-time.Hour)}
	branch := &Session{Key: "a", used: now.Add(-time.Minute)}
	main := &Session{Key: "a", used: now}
	fresh := &Session{Key: "a", busy: true}
	s := &Sessions{Options: Options{MaxProcesses: 4}, sessions: []*Session{busy, main, old, branch, fresh}}
	s.evict()
	if want := []*Session{busy, main, branch, fresh}; !slices.Equal(s.sessions, want) {
		t.Errorf("sessions left = %v, want all but the least recently used", s.sessions)
	}
	s.Options.MaxProcesses = 1
	s.evict()
	if want := []*Session{busy, fresh}; !slices.Equal(s.sessions, want) {
		t.Errorf("sessions left = %v, want the busy ones", s.sessions)
	}
}

// TestFollow checks which requests go on from a process's history.
func TestFollow(t *testing.T) {
	req := func(msgs ...agent.Message) *Request {
		return NewRequest("p", "m", agent.Request{Messages: msgs})
	}
	prompt := agent.NewUserMessage("hi")
	reply := agent.NewAgentMessage("hello")
	base := req(prompt)
	s := &Session{history: base.Digests(), reply: "hello"}

	if next, ok := s.Follow(req(prompt, reply, agent.NewUserMessage("more"))); !ok || next.Prompt != "more" {
		t.Errorf("Follow of a new prompt = %+v, %v; want the prompt", next, ok)
	}
	for name, r := range map[string]*Request{
		"regenerated":   req(prompt),
		"edited reply":  req(prompt, agent.NewAgentMessage("other"), agent.NewUserMessage("more")),
		"other history": req(agent.NewUserMessage("hey"), reply, agent.NewUserMessage("more")),
		"stray results": req(prompt, reply, agent.Message{Role: message.RoleUser, Content: []message.ContentPart{message.ToolResultPart{ToolUseID: "x"}}}),
	} {
		if _, ok := s.Follow(r); ok {
			t.Errorf("Follow of %s = ok, want a new process", name)
		}
	}

	s.awaiting = []string{"a", "b"}
	results := func(ids ...string) agent.Message {
		m := agent.Message{Role: message.RoleUser}
		for _, id := range ids {
			m.Content = append(m.Content, message.ToolResultPart{ToolUseID: id, Text: id})
		}
		return m
	}
	if next, ok := s.Follow(req(prompt, reply, results("b", "a"))); !ok || len(next.Results) != 2 {
		t.Errorf("Follow of the awaited results = %+v, %v; want them", next, ok)
	}
	if _, ok := s.Follow(req(prompt, reply, results("a"))); ok {
		t.Error("Follow of some of the awaited results = ok, want a new process")
	}
	if _, ok := s.Follow(req(prompt, reply, agent.NewUserMessage("more"))); ok {
		t.Error("Follow of a prompt in place of the awaited results = ok, want a new process")
	}
}

// TestReplay checks how a request's conversation splits into the history a
// new process resumes and the turn it is sent.
func TestReplay(t *testing.T) {
	call := message.ToolUsePart{CallID: "c1", Name: "echo", Input: json.RawMessage(`{}`)}
	result := message.ToolResultPart{ToolUseID: "c1", Text: "r"}
	tests := []struct {
		name        string
		msgs        []agent.Message
		wantHistory int
		wantPrompt  any
	}{
		{"first prompt", []agent.Message{agent.NewUserMessage("hi")}, 0, "hi"},
		{"later prompt", []agent.Message{agent.NewUserMessage("hi"), agent.NewAgentMessage("yo"), agent.NewUserMessage("more")}, 2, "more"},
		{"results", []agent.Message{
			agent.NewUserMessage("hi"),
			{Role: message.RoleAgent, Content: []message.ContentPart{call}},
			{Role: message.RoleUser, Content: []message.ContentPart{result}},
		}, 3, ContinuePrompt},
		{"results and a prompt", []agent.Message{
			agent.NewUserMessage("hi"),
			{Role: message.RoleAgent, Content: []message.ContentPart{call}},
			{Role: message.RoleUser, Content: []message.ContentPart{result}},
			agent.NewUserMessage("more"),
		}, 3, "more"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			history, prompt := NewRequest("p", "m", agent.Request{Messages: tt.msgs}).Replay()
			if len(history) != tt.wantHistory || prompt != tt.wantPrompt {
				t.Errorf("Replay = %d messages, %v; want %d, %v", len(history), prompt, tt.wantHistory, tt.wantPrompt)
			}
		})
	}
}

// TestPathKey checks that project keys are named as the CLI names them,
// whatever the platform the test runs on: the reference keys of ASCII paths
// are those of the Agent SDK's own function, a Windows path keeps its drive
// letter, and a character beyond the Basic Multilingual Plane counts as its
// two UTF-16 units, as JavaScript counts it.
func TestPathKey(t *testing.T) {
	long := "/projects/" + strings.Repeat("a", 220) + "/end"
	for p, want := range map[string]string{
		"/Users/x/my.proj":   "-Users-x-my-proj",
		`C:\Users\x\my.proj`: "C--Users-x-my-proj",
		long:                 "-projects-" + strings.Repeat("a", 190) + "-g4t2uq",
		"/é/😀":               "-----",
	} {
		if got := PathKey(p); got != want {
			t.Errorf("PathKey(%q) = %q, want %q", p, got, want)
		}
	}
}

// TestProjectKey checks that ProjectKey keys a folder by its absolute path
// with its links resolved, as the CLI finds it from its working directory:
// a temporary folder lies under a link on macOS.
func TestProjectKey(t *testing.T) {
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if got, want := ProjectKey("."), PathKey(real); got != want {
		t.Errorf("ProjectKey(%q) in %s = %q, want %q", ".", dir, got, want)
	}
}

// TestEffortArgs checks the arguments that set the reasoning of a request.
func TestEffortArgs(t *testing.T) {
	for _, tt := range []struct {
		r    *agent.Reasoning
		want []string
	}{
		{nil, nil},
		{&agent.Reasoning{Effort: agent.EffortNone}, []string{"--thinking=disabled"}},
		{&agent.Reasoning{Effort: agent.EffortMinimal}, []string{"--effort=low", "--thinking-display=summarized"}},
		{&agent.Reasoning{Effort: agent.EffortXHigh}, []string{"--effort=xhigh", "--thinking-display=summarized"}},
		{&agent.Reasoning{Effort: "turbo"}, nil},
	} {
		if got := EffortArgs(tt.r); !slices.Equal(got, tt.want) {
			t.Errorf("EffortArgs(%+v) = %v, want %v", tt.r, got, tt.want)
		}
	}
}

// TestCLI checks where Options.CLI finds the claude command.
func TestCLI(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := (Options{Environ: []string{config.EnvClaudePath + "=" + bin}}).CLI(); got != bin || err != nil {
		t.Errorf("CLI with %s = %q, %v; want %s", config.EnvClaudePath, got, err, bin)
	}
	if _, err := (Options{Environ: []string{config.EnvClaudePath + "=" + bin + ".missing"}}).CLI(); !errors.Is(err, ErrCLINotFound) {
		t.Errorf("CLI with a missing %s = %v, want ErrCLINotFound", config.EnvClaudePath, err)
	}
	if got, _ := (Options{Command: "/x/claude"}).CLI(); got != "/x/claude" {
		t.Errorf("CLI with Command = %q", got)
	}
}

// TestWithProvider checks that the provider is added to the catalog with
// the models of SourceProvider, without their variants and endpoints, and
// that the catalog it is given is left as it was.
func TestWithProvider(t *testing.T) {
	ep := &gateway.Endpoint{Format: gateway.FormatAnthropicMessages, API: "https://lab-a.example/v1"}
	c := &gateway.Catalog{
		Models: map[gateway.ModelID]gateway.Model{"lab-a/model-a": {ID: "lab-a/model-a", Providers: []gateway.ProviderID{SourceProvider, "zz"}}},
		Providers: map[gateway.ProviderID]gateway.Provider{SourceProvider: {ID: SourceProvider, Models: map[gateway.ModelID]gateway.Offering{
			"lab-a/model-a": {Name: "Model A", ProviderOptions: gateway.ProviderOptions{ID: "model-a", Endpoint: ep, Body: map[string]any{"x": 1}},
				Variants: map[string]gateway.Variant{"fast": {Tier: gateway.TierFast}}},
		}}},
	}
	out := WithProvider(c)
	p, ok := out.Providers[ProviderID]
	if !ok || p.Endpoint.Format != Format || p.Endpoint.API == "" {
		t.Fatalf("provider = %+v, %v; want one of %s", p, ok, Format)
	}
	off := p.Models["lab-a/model-a"]
	if off.ProviderOptions.ID != "model-a" || off.ProviderOptions.Endpoint != nil || off.ProviderOptions.Body != nil || off.Variants != nil {
		t.Errorf("offering = %+v, want model-a alone", off)
	}
	if got := out.Models["lab-a/model-a"].Providers; !slices.Equal(got, []gateway.ProviderID{SourceProvider, ProviderID, "zz"}) {
		t.Errorf("model's providers = %v, want %s among them, in order", got, ProviderID)
	}
	if _, ok := c.Providers[ProviderID]; ok || len(c.Models["lab-a/model-a"].Providers) != 2 {
		t.Error("WithProvider changed the catalog it was given")
	}
	if WithProvider(out) != out {
		t.Error("WithProvider of a catalog with the provider made a copy, want it as it is")
	}

	e := New(Options{})
	if e.Catalog(c) != e.Catalog(c) {
		t.Error("Catalog of the same catalog made it again")
	}
	if _, ok := e.Dial(ProviderID, gateway.Endpoint{Format: gateway.FormatAnthropicMessages, API: "x"}, nil); ok {
		t.Error("Dial took an endpoint of another format")
	}
	if prov, ok := e.Dial(ProviderID, p.Endpoint, nil); !ok || prov.Name() != string(ProviderID) {
		t.Errorf("Dial of the provider's endpoint = %v, %v", prov, ok)
	}
}

// TestProcessEnv checks the environment of a process.
func TestProcessEnv(t *testing.T) {
	env := ProcessEnv([]string{"CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=mine", "HOME=/h"}, 100)
	for _, want := range []string{"CLAUDE_CODE_ENTRYPOINT=mine", "HOME=/h", "CLAUDE_CODE_MAX_OUTPUT_TOKENS=100"} {
		if !slices.Contains(env, want) {
			t.Errorf("env %v lacks %s", env, want)
		}
	}
	if slices.Contains(env, "CLAUDECODE=1") {
		t.Errorf("env %v keeps CLAUDECODE", env)
	}
}
