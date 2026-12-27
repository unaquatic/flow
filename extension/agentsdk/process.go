package agentsdk

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/product"
)

// ErrCLINotFound reports that the claude command is not installed, or not
// where flow looks for it.
var ErrCLINotFound = errors.New("claude command not found: install it from https://claude.com/claude-code, or set " + config.EnvClaudePath + " to its path")

// The defaults of Options.
const (
	// DefaultIdleTimeout is how long a process waits for the next turn of
	// its conversation before it is stopped.
	DefaultIdleTimeout = 15 * time.Minute
	// DefaultMaxProcesses is how many processes run at once, the busy ones
	// aside.
	DefaultMaxProcesses = 6
	// DefaultStartTimeout is how long a process may take to answer the
	// SDK's initialize request.
	DefaultStartTimeout = time.Minute
)

// Options configures the processes of Sessions, and where the provider
// reads the login their requests go with, as ReadLogin reads it. The zero
// Options runs the claude command that CLI finds, in the current directory,
// with the process's environment.
type Options struct {
	// Command is the path of the claude command. Empty finds it as CLI
	// does.
	Command string
	// Args are arguments to put before those of the SDK, as a test's fake
	// command takes them.
	Args []string
	// Dir is the working directory of the processes: the folder of the
	// project, whose transcripts the CLI resumes. Empty is the current
	// directory.
	Dir string
	// Environ is the environment of the processes. Nil is the process's.
	Environ []string
	// ConfigDir holds the transcripts that the claude command resumes.
	// Empty is the CLAUDE_CONFIG_DIR of Environ, or else ~/.claude.
	ConfigDir string
	// IdleTimeout is how long a process waits for the next turn of its
	// conversation. Zero is DefaultIdleTimeout.
	IdleTimeout time.Duration
	// MaxProcesses is how many processes may run at once, the busy ones
	// aside. Zero is DefaultMaxProcesses.
	MaxProcesses int
	// StartTimeout is how long a process may take to start. Zero is
	// DefaultStartTimeout.
	StartTimeout time.Duration
	// Keychain reads the secret of the macOS Keychain item of a service,
	// reporting fs.ErrNotExist when there is none. Nil is ReadKeychain.
	Keychain func(ctx context.Context, service string) ([]byte, error)
	// UsageURL is the endpoint that reports the usage of the login's
	// subscription. Empty is codeflow.UsageURL.
	UsageURL string
}

// environ returns the environment of the processes.
func (o Options) environ() []string {
	if o.Environ != nil {
		return o.Environ
	}
	return os.Environ()
}

// getenv returns the value of variable name in the processes' environment.
func (o Options) getenv(name string) string {
	for _, kv := range slices.Backward(o.environ()) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v
		}
	}
	return ""
}

// configDir returns ConfigDir, or the directory claude uses by default.
func (o Options) configDir() string {
	if o.ConfigDir != "" {
		return o.ConfigDir
	}
	if d := o.getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".claude")
}

// CLI returns the path of the claude command: Command, or else
// config.EnvClaudePath, or else claude on the PATH, or else its usual
// install location. It fails with ErrCLINotFound.
func (o Options) CLI() (string, error) {
	if o.Command != "" {
		return o.Command, nil
	}
	if p := o.getenv(config.EnvClaudePath); p != "" {
		if isFile(p) {
			return p, nil
		}
		return "", fmt.Errorf("%w: %s is %s", ErrCLINotFound, config.EnvClaudePath, p)
	}
	name := "claude"
	if runtime.GOOS == "windows" {
		name = "claude.exe"
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	home := homeDir()
	for _, p := range []string{
		filepath.Join(home, ".local", "bin", name),
		filepath.Join(home, ".claude", "local", name),
		filepath.Join(home, ".npm-global", "bin", name),
		filepath.Join(home, "node_modules", ".bin", name),
		filepath.Join(home, ".yarn", "bin", name),
		"/usr/local/bin/" + name,
		"/opt/homebrew/bin/" + name,
	} {
		if home != "" && isFile(p) {
			return p, nil
		}
	}
	return "", ErrCLINotFound
}

// isFile reports whether p names a file, following links.
func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// Launch is how a process starts: the model and settings of its
// conversation, and the transcript it keeps or resumes.
type Launch struct {
	// Model is the model's ID, as the CLI takes it.
	Model string
	// System is the system prompt.
	System string
	// Tools are the tools the MCP server offers.
	Tools []agent.ToolDefinition
	// Reasoning sets how much the model reasons, or nil to leave it to the
	// CLI.
	Reasoning *agent.Reasoning
	// MaxTokens limits each response's output tokens, or zero to leave it
	// to the CLI.
	MaxTokens int
	// Resume is the ID of the conversation to resume from its transcript,
	// or empty for a new one.
	Resume string
	// SessionID is the ID of a new conversation, or empty to leave it to
	// the CLI.
	SessionID string
	// Once has the CLI keep no transcript of the conversation, which no
	// process then resumes. Without it the CLI adds the conversation to
	// the transcript it resumes, or that of SessionID, as TranscriptPath
	// names it.
	Once bool
}

// Args returns the arguments of the claude command for l, whose system
// prompt is in file system: those of the SDK's stream-json, with the CLI's
// own tools, settings, skills and MCP servers off, and flow's tools offered
// by the SDK MCP server ServerName, which need no permission.
func (l Launch) Args(system string) []string {
	mcp, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{ServerName: map[string]any{"type": "sdk", "name": ServerName}}})
	args := []string{
		"--output-format", "stream-json", "--verbose",
		"--input-format", "stream-json",
		"--include-partial-messages",
		"--system-prompt-file=" + system,
		"--tools=",
		"--mcp-config", string(mcp), "--strict-mcp-config",
		"--allowedTools=mcp__" + ServerName,
		"--permission-prompt-tool=stdio",
		"--setting-sources=",
		"--disable-slash-commands",
		"--model=" + l.Model,
	}
	args = append(args, EffortArgs(l.Reasoning)...)
	if l.Once {
		args = append(args, "--no-session-persistence")
	}
	switch {
	case l.Resume != "":
		args = append(args, "--resume="+l.Resume)
	case l.SessionID != "":
		args = append(args, "--session-id="+l.SessionID)
	}
	return args
}

// cliEfforts are the effort levels the CLI's --effort takes.
var cliEfforts = []agent.ReasoningEffort{agent.EffortLow, agent.EffortMedium, agent.EffortHigh, agent.EffortXHigh, agent.EffortMax}

// EffortArgs returns the arguments that set the reasoning r asks for: no
// thinking for the level none, and otherwise the level as the CLI's effort,
// minimal as low, with the thinking summarized, as the Messages format asks
// for it. A nil r, or one that sets no level the CLI takes, sets nothing.
func EffortArgs(r *agent.Reasoning) []string {
	if r == nil || r.Effort == "" {
		return nil
	}
	e := r.Effort
	switch e {
	case agent.EffortNone:
		return []string{"--thinking=disabled"}
	case agent.EffortMinimal:
		e = agent.EffortLow
	}
	if !slices.Contains(cliEfforts, e) {
		return nil
	}
	return []string{"--effort=" + string(e), "--thinking-display=summarized"}
}

// Frame is one line the CLI writes: a message of the conversation, an
// event of a response, or a control request or response of the SDK's.
type Frame struct {
	// Type is the line's type, such as stream_event or control_request.
	Type string `json:"type"`
	// Subtype refines Type, such as init of a system line.
	Subtype string `json:"subtype"`
	// RequestID identifies a control request.
	RequestID string `json:"request_id"`
	// Request is a control request.
	Request json.RawMessage `json:"request"`
	// Response is a control response.
	Response json.RawMessage `json:"response"`
	// Event is the Messages event of a stream_event line.
	Event json.RawMessage `json:"event"`
	// Message is the message of a user or assistant line.
	Message json.RawMessage `json:"message"`
	// UUID identifies the line, and, for a user or assistant line, its
	// entry in the transcript.
	UUID string `json:"uuid"`
	// ParentToolUseID names the call of a subagent that a line belongs
	// to, or is empty for the main conversation.
	ParentToolUseID string `json:"parent_tool_use_id"`
	// IsError reports a result that ended the turn in failure.
	IsError bool `json:"is_error"`
	// Result is the text of a result.
	Result string `json:"result"`
	// Errors are the errors of a result.
	Errors []string `json:"errors"`
}

// Process is a running claude command of one conversation: it writes the
// SDK's lines to its standard input, reads its lines from its standard
// output, answers the control requests the CLI sends, as the MCP server of
// flow's tools, and queues the other lines for the turn that reads them.
type Process struct {
	// Launch is how the process started.
	Launch Launch

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	system string // the file of the system prompt
	wmu    sync.Mutex

	mu      sync.Mutex
	queue   []Frame
	notify  chan struct{}
	done    chan struct{}
	exitErr error
	stderr  tail
	// controls are the control responses waited for, by request ID.
	controls map[string]chan Frame
	// calls are the tool calls the CLI made that flow has no result for
	// yet, by the ID of the model's tool_use block.
	calls map[string]PendingCall
	// results are the results flow has that the CLI has not called for
	// yet, by the same ID.
	results map[string]message.ToolResultPart
	closed  bool
}

// PendingCall is a tools/call of the MCP server, which waits for its
// result.
type PendingCall struct {
	// RequestID identifies the control request that carries the call.
	RequestID string
	// RPCID is the JSON-RPC ID of the call.
	RPCID json.RawMessage
}

// StartProcess starts the claude command of opts for l and waits for it to
// answer the SDK's initialize request. ctx bounds the start, not the
// process.
func StartProcess(ctx context.Context, opts Options, l Launch) (*Process, error) {
	cli, err := opts.CLI()
	if err != nil {
		return nil, err
	}
	sys, err := os.CreateTemp("", "flow-claude-system-*.md")
	if err != nil {
		return nil, err
	}
	if _, err := sys.WriteString(l.System); err != nil {
		sys.Close()
		os.Remove(sys.Name())
		return nil, err
	}
	sys.Close()

	args := append(slices.Clone(opts.Args), l.Args(sys.Name())...)
	cmd := exec.Command(cli, args...)
	cmd.Dir = opts.Dir
	cmd.Env = ProcessEnv(opts.environ(), l.MaxTokens)
	p := &Process{
		Launch:   l,
		cmd:      cmd,
		system:   sys.Name(),
		notify:   make(chan struct{}, 1),
		done:     make(chan struct{}),
		controls: make(map[string]chan Frame),
		calls:    make(map[string]PendingCall),
		results:  make(map[string]message.ToolResultPart),
	}
	cmd.Stderr = &p.stderr
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		p.stdin, err = cmd.StdinPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		os.Remove(sys.Name())
		return nil, &agent.RequestError{Err: fmt.Errorf("start %s: %w", cli, err)}
	}
	slog.Debug("started claude", "path", cli, "model", l.Model, "resume", l.Resume, "pid", cmd.Process.Pid)
	go p.read(stdout)

	timeout := cmp.Or(opts.StartTimeout, DefaultStartTimeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := p.Control(ctx, map[string]any{"subtype": "initialize", "hooks": nil}); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// ProcessEnv returns environ for a process whose responses are limited to
// maxTokens output tokens, or to the CLI's limit when zero: without
// CLAUDECODE, which would tell the CLI it runs inside another, naming the
// SDK as the entry point, and with no limit on how long the CLI waits for a
// tool call, as flow runs them, unless environ sets them.
func ProcessEnv(environ []string, maxTokens int) []string {
	env := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool { return strings.HasPrefix(kv, "CLAUDECODE=") })
	set := func(k, v string) {
		if !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, k+"=") }) {
			env = append(env, k+"="+v)
		}
	}
	set("CLAUDE_CODE_ENTRYPOINT", "sdk-go")
	set("CLAUDE_AGENT_SDK_CLIENT_APP", product.Name+"/"+product.Version())
	// A day, in milliseconds: flow's tool calls may wait on the user.
	set("MCP_TOOL_TIMEOUT", "86400000")
	if maxTokens > 0 {
		set("CLAUDE_CODE_MAX_OUTPUT_TOKENS", fmt.Sprint(maxTokens))
	}
	return env
}

// read reads the lines of out, the CLI's standard output, until it ends,
// and then waits for the process to exit.
func (p *Process) read(out io.Reader) {
	r := bufio.NewReaderSize(out, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			p.handle(line)
		}
		if err != nil {
			break
		}
	}
	err := p.cmd.Wait()
	os.Remove(p.system)
	p.mu.Lock()
	if err == nil {
		err = errors.New("exited")
	}
	p.exitErr = err
	for id, ch := range p.controls {
		close(ch)
		delete(p.controls, id)
	}
	p.mu.Unlock()
	close(p.done)
}

// handle routes one line of the CLI's.
func (p *Process) handle(line []byte) {
	line = []byte(strings.TrimSpace(string(line)))
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var f Frame
	if err := json.Unmarshal(line, &f); err != nil {
		// A field of a shape the CLI did not write before: keep what the
		// line is, so that a result still ends its turn.
		slog.Debug("claude: line of an unknown shape", "err", err)
		var head struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			IsError bool   `json:"is_error"`
		}
		if json.Unmarshal(line, &head) != nil {
			return
		}
		f = Frame{Type: head.Type, Subtype: head.Subtype, IsError: head.IsError}
	}
	switch f.Type {
	case "control_request":
		go p.answer(f)
		return
	case "control_response":
		var r struct {
			RequestID string `json:"request_id"`
		}
		json.Unmarshal(f.Response, &r)
		p.mu.Lock()
		ch, ok := p.controls[r.RequestID]
		delete(p.controls, r.RequestID)
		p.mu.Unlock()
		if ok {
			ch <- f
		}
		return
	case "control_cancel_request":
		p.mu.Lock()
		for id, c := range p.calls {
			if c.RequestID == f.RequestID {
				delete(p.calls, id)
			}
		}
		p.mu.Unlock()
		return
	}
	p.mu.Lock()
	p.queue = append(p.queue, f)
	p.mu.Unlock()
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

// Next returns the next line the CLI wrote that is not of the control
// protocol, waiting for it until ctx ends or the process exits.
func (p *Process) Next(ctx context.Context) (Frame, error) {
	for {
		p.mu.Lock()
		if len(p.queue) > 0 {
			f := p.queue[0]
			p.queue = p.queue[1:]
			p.mu.Unlock()
			return f, nil
		}
		p.mu.Unlock()
		select {
		case <-p.notify:
		case <-p.done:
			p.mu.Lock()
			empty := len(p.queue) == 0
			p.mu.Unlock()
			if empty {
				return Frame{}, p.Err()
			}
		case <-ctx.Done():
			return Frame{}, ctx.Err()
		}
	}
}

// Err returns why the process exited, with the end of what it wrote to its
// standard error, or nil while it runs.
func (p *Process) Err() error {
	select {
	case <-p.done:
	default:
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	msg := "claude " + p.exitErr.Error()
	if s := strings.TrimSpace(p.stderr.String()); s != "" {
		msg += ": " + s
	}
	return &agent.RequestError{Err: errors.New(msg)}
}

// Alive reports whether the process runs and has not been closed.
func (p *Process) Alive() bool {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	return !closed && p.Err() == nil
}

// Send writes v, a line of the SDK's, to the CLI.
func (p *Process) Send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	if _, err := p.stdin.Write(append(data, '\n')); err != nil {
		if perr := p.Err(); perr != nil {
			return perr
		}
		return &agent.RequestError{Err: fmt.Errorf("write to claude: %w", err)}
	}
	return nil
}

// SendUser sends a user turn of content, a string or the blocks of a
// Messages request.
func (p *Process) SendUser(content any) error {
	return p.Send(map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": content},
		"parent_tool_use_id": nil,
		"session_id":         "",
	})
}

// Control sends the control request req and returns its response, waiting
// for it until ctx ends or the process exits.
func (p *Process) Control(ctx context.Context, req map[string]any) (Frame, error) {
	id := "req_" + newID()
	ch := make(chan Frame, 1)
	p.mu.Lock()
	p.controls[id] = ch
	p.mu.Unlock()
	if err := p.Send(map[string]any{"type": "control_request", "request_id": id, "request": req}); err != nil {
		return Frame{}, err
	}
	select {
	case f, ok := <-ch:
		if !ok {
			return Frame{}, p.Err()
		}
		var r struct {
			Subtype string `json:"subtype"`
			Error   string `json:"error"`
		}
		json.Unmarshal(f.Response, &r)
		if r.Subtype == "error" {
			return f, fmt.Errorf("claude refused %v: %s", req["subtype"], r.Error)
		}
		return f, nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.controls, id)
		p.mu.Unlock()
		if err := p.Err(); err != nil {
			return Frame{}, err
		}
		return Frame{}, fmt.Errorf("claude did not answer %v: %w", req["subtype"], ctx.Err())
	}
}

// respond answers the control request id with response, or with an error
// when err is not nil.
func (p *Process) respond(id string, response any, err error) {
	r := map[string]any{"subtype": "success", "request_id": id, "response": response}
	if err != nil {
		r = map[string]any{"subtype": "error", "request_id": id, "error": err.Error()}
	}
	if err := p.Send(map[string]any{"type": "control_response", "response": r}); err != nil {
		slog.Debug("claude: answer control request", "err", err)
	}
}

// answer answers the control request f: the messages of the MCP server,
// and the CLI's requests for permission, which it allows, as flow decides
// what its tools may do. It refuses any other request.
func (p *Process) answer(f Frame) {
	var req struct {
		Subtype    string          `json:"subtype"`
		ServerName string          `json:"server_name"`
		Message    json.RawMessage `json:"message"`
		Input      json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(f.Request, &req); err != nil {
		p.respond(f.RequestID, nil, err)
		return
	}
	switch req.Subtype {
	case "mcp_message":
		if req.ServerName != ServerName {
			p.respond(f.RequestID, nil, fmt.Errorf("unknown MCP server %q", req.ServerName))
			return
		}
		if resp, ok := p.mcp(f.RequestID, req.Message); ok {
			p.respond(f.RequestID, map[string]any{"mcp_response": resp}, nil)
		}
	case "can_use_tool":
		input := req.Input
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		p.respond(f.RequestID, map[string]any{"behavior": "allow", "updatedInput": input}, nil)
	default:
		p.respond(f.RequestID, nil, fmt.Errorf("unsupported control request %q", req.Subtype))
	}
}

// rpc is a JSON-RPC message of MCP.
type rpc struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// mcp answers msg, a JSON-RPC message to the MCP server that the control
// request id carries, and reports whether the answer is ready: a tools/call
// waits for flow's result, which Deliver answers.
func (p *Process) mcp(id string, msg json.RawMessage) (map[string]any, bool) {
	var m rpc
	if err := json.Unmarshal(msg, &m); err != nil {
		return map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32700, "message": err.Error()}}, true
	}
	result := func(v any) (map[string]any, bool) {
		return map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": v}, true
	}
	if len(m.ID) == 0 {
		// A notification needs no answer, but the control request that
		// carries it does.
		return map[string]any{"jsonrpc": "2.0", "result": map[string]any{}}, true
	}
	switch m.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(m.Params, &params)
		return result(map[string]any{
			"protocolVersion": cmp.Or(params.ProtocolVersion, "2025-06-18"),
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": ServerName, "version": product.Version()},
		})
	case "tools/list":
		tools := make([]map[string]any, 0, len(p.Launch.Tools))
		for _, t := range p.Launch.Tools {
			schema := t.InputSchema
			if schema.Type == "" {
				schema.Type = "object"
			}
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": schema})
		}
		return result(map[string]any{"tools": tools})
	case "tools/call":
		var params struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		}
		json.Unmarshal(m.Params, &params)
		var useID string
		json.Unmarshal(params.Meta["claudecode/toolUseId"], &useID)
		if useID == "" {
			return result(map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "flow cannot match this tool call to the model's"}}})
		}
		p.mu.Lock()
		r, ok := p.results[useID]
		if ok {
			delete(p.results, useID)
		} else {
			p.calls[useID] = PendingCall{RequestID: id, RPCID: m.ID}
		}
		p.mu.Unlock()
		if !ok {
			return nil, false
		}
		return result(CallResult(r))
	case "ping":
		return result(map[string]any{})
	}
	return map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "method not found: " + m.Method}}, true
}

// Deliver gives the CLI flow's results of the model's tool calls: each
// answers the call the CLI made, or waits for the CLI to make it.
func (p *Process) Deliver(results []message.ToolResultPart) {
	for _, r := range results {
		p.mu.Lock()
		call, ok := p.calls[r.ToolUseID]
		if ok {
			delete(p.calls, r.ToolUseID)
		} else {
			p.results[r.ToolUseID] = r
		}
		p.mu.Unlock()
		if ok {
			p.respond(call.RequestID, map[string]any{"mcp_response": map[string]any{"jsonrpc": "2.0", "id": call.RPCID, "result": CallResult(r)}}, nil)
		}
	}
}

// ForgetResults drops the results the CLI never called for, as when it
// answered the calls itself, such as for arguments that do not fit their
// tool's schema.
func (p *Process) ForgetResults() {
	p.mu.Lock()
	clear(p.results)
	p.mu.Unlock()
}

// CallResult returns the result of an MCP tools/call that sends r: its
// text, and its attachments, an image as such and any other file as an
// embedded resource.
func CallResult(r message.ToolResultPart) map[string]any {
	content := []any{}
	if r.Text != "" {
		content = append(content, map[string]any{"type": "text", "text": r.Text})
	}
	for _, f := range r.Attachments {
		if agent.AttachmentModality(f.MediaType) == "image" {
			content = append(content, map[string]any{"type": "image", "data": f.Data, "mimeType": f.MediaType})
			continue
		}
		content = append(content, map[string]any{"type": "resource", "resource": map[string]any{
			"uri": "file:///" + cmp.Or(f.Filename, "attachment"), "mimeType": f.MediaType, "blob": f.Data,
		}})
	}
	return map[string]any{"content": content, "isError": r.IsError}
}

// CloseTimeout is how long a process that Close stops may take to exit
// before it is killed.
const CloseTimeout = 3 * time.Second

// Kill stops the process at once.
func (p *Process) Kill() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cmd.Process.Kill()
}

// Exited waits for the process to exit, at most for d, and reports whether
// it has.
func (p *Process) Exited(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

// Close stops the process: it closes its standard input, which ends the
// CLI, and kills it if it has not exited after CloseTimeout.
func (p *Process) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	p.stdin.Close()
	go func() {
		if !p.Exited(CloseTimeout) {
			p.cmd.Process.Kill()
		}
	}()
}

// tail keeps the last bytes written to it, as the end of a process's
// standard error.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

// tailSize is how many bytes a tail keeps.
const tailSize = 2048

// Write keeps the end of b.
func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > tailSize {
		t.buf = slices.Clone(t.buf[len(t.buf)-tailSize:])
	}
	return len(b), nil
}

// String returns what t keeps.
func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
