package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/unaquatic/catalog/gateway/gatewaytest"
	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/agenttest"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension/protocol/protocoltest"
	"github.com/unaquatic/flow/extension/skills"
	"github.com/unaquatic/flow/extension/transform"
)

// TestPromptText checks that the prompt is the arguments, joined by spaces,
// and what standard input holds, a blank line below them, and that a blank
// prompt fails.
func TestPromptText(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		stdin io.Reader
		want  string
		err   error
	}{
		{name: "arguments", args: []string{"fix", "the tests"}, want: "fix the tests"},
		{name: "standard input", stdin: strings.NewReader("diff --git a/x b/x\n"), want: "diff --git a/x b/x\n"},
		{name: "both", args: []string{"review this"}, stdin: strings.NewReader("+ added\n"), want: "review this\n\n+ added\n"},
		{name: "blank input", args: []string{"hi"}, stdin: strings.NewReader(" \n"), want: "hi"},
		{name: "nothing", err: errNoPrompt},
		{name: "blank", args: []string{" "}, stdin: strings.NewReader("\n"), err: errNoPrompt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := promptText(tt.args, tt.stdin)
			if !errors.Is(err, tt.err) || got != tt.want {
				t.Errorf("promptText = %q, %v; want %q, %v", got, err, tt.want, tt.err)
			}
		})
	}
}

// TestOutputFormat checks the names --format takes, in any case, and that
// it refuses others.
func TestOutputFormat(t *testing.T) {
	for in, want := range map[string]OutputFormat{"text": OutputText, "JSON": OutputJSON, " json ": OutputJSON} {
		var f OutputFormat
		if err := f.UnmarshalText([]byte(in)); err != nil || f != want {
			t.Errorf("format %q = %q, %v; want %q", in, f, err, want)
		}
	}
	var f OutputFormat
	if err := f.UnmarshalText([]byte("yaml")); err == nil {
		t.Errorf("format yaml = %q, want an error", f)
	}
}

// runEvents returns the events of a run that answers a prompt with two
// agent messages: one that streams a text part in two chunks beside its
// reasoning, and one that says "Done." on a line of its own.
func runEvents() []app.Event {
	const sid message.SessionID = "ses_run"
	base := app.EventBase{SessionID: sid}
	change := func(id message.ID, part message.ContentPart) app.PartChange {
		return app.PartChange{EventBase: base, MessageID: id, Part: part}
	}
	prompt := message.TextPart{ID: "prt_prompt", Text: "fix the tests"}
	thinking := message.ReasoningPart{ID: "prt_think", Text: "Looking."}
	first, second := message.TextPart{ID: "prt_1", Text: "Fixed"}, message.TextPart{ID: "prt_2", Text: "Done.\n"}
	grown := first
	grown.Text = "Fixed the tests."
	msg := func(id message.ID, role message.Role, parts ...message.ContentPart) app.Message {
		return app.Message{Content: message.Content{ID: id, Role: role, Parts: parts}}
	}
	return []app.Event{
		app.EventAgentStarted{EventBase: base},
		app.EventMessageStarted{EventBase: base, Message: msg("msg_prompt", message.RoleUser, prompt)},
		app.EventMessageEnded{EventBase: base, Message: msg("msg_prompt", message.RoleUser, prompt)},
		app.EventMessageStarted{EventBase: base, Message: msg("msg_1", message.RoleAgent)},
		app.EventPartStarted{PartChange: change("msg_1", thinking)},
		app.EventPartEnded{PartChange: change("msg_1", thinking)},
		app.EventPartStarted{PartChange: change("msg_1", first)},
		app.EventPartUpdated{PartChange: change("msg_1", grown)},
		app.EventPartEnded{PartChange: change("msg_1", grown)},
		app.EventMessageEnded{EventBase: base, Message: msg("msg_1", message.RoleAgent, thinking, grown), Finish: agent.StopToolUse},
		app.EventMessageStarted{EventBase: base, Message: msg("msg_2", message.RoleAgent)},
		app.EventPartStarted{PartChange: change("msg_2", second)},
		app.EventPartEnded{PartChange: change("msg_2", second)},
		app.EventMessageEnded{EventBase: base, Message: msg("msg_2", message.RoleAgent, second), Finish: agent.StopEndTurn},
		app.EventAgentEnded{EventBase: base},
	}
}

// TestRunPrinterText checks that text output is the last agent message's
// text alone, written once the run has finished, without the prompt, the
// reasoning, or the text of the steps before it.
func TestRunPrinterText(t *testing.T) {
	var out strings.Builder
	p := NewRunPrinter(&out, OutputText)
	for _, ev := range runEvents() {
		if err := p.Print(ev); err != nil {
			t.Fatal(err)
		}
	}
	if out.Len() != 0 {
		t.Errorf("output during the run = %q, want none", out.String())
	}
	if err := p.WriteAnswer(); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "Done.\n"; got != want {
		t.Errorf("text output = %q, want %q", got, want)
	}
}

// TestWriteAnswer checks that the answer ends with a line break, which it
// gains when it has none, and that a run without one writes nothing.
func TestWriteAnswer(t *testing.T) {
	for answer, want := range map[string]string{"Done.": "Done.\n", "Done.\n": "Done.\n", "": ""} {
		var out strings.Builder
		p := NewRunPrinter(&out, OutputText)
		p.Answer = answer
		if err := p.WriteAnswer(); err != nil || out.String() != want {
			t.Errorf("answer %q wrote %q, %v; want %q", answer, out.String(), err, want)
		}
	}
}

// TestRunPrinterJSON checks that JSON output is each event on a line of its
// own, an object with its type first and then the members the HTTP API
// streams it with.
func TestRunPrinterJSON(t *testing.T) {
	var out strings.Builder
	p := NewRunPrinter(&out, OutputJSON)
	events := runEvents()
	for _, ev := range events {
		if err := p.Print(ev); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != len(events) {
		t.Fatalf("JSON output has %d lines, want %d:\n%s", len(lines), len(events), out.String())
	}
	for i, line := range lines {
		ev := events[i]
		prefix := `{"type":"` + string(ev.EventType()) + `","session_id":"ses_run",`
		if !strings.HasPrefix(line, prefix) {
			t.Errorf("line %d = %s, want it to start with %s", i, line, prefix)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d is no JSON object: %v", i, err)
		}
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		var want map[string]any
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		want["type"] = string(ev.EventType())
		if g, w := mustJSON(t, got), mustJSON(t, want); g != w {
			t.Errorf("line %d = %s, want %s", i, g, w)
		}
	}
	if got, want := p.Answer, "Done.\n"; got != want {
		t.Errorf("answer = %q, want %q", got, want)
	}
}

// mustJSON returns v as JSON, whose object members are sorted.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// newRunTestApp returns an app over a new data directory, in a new working
// directory, whose default model is test-model of the mock provider, which
// answers every request with answer. The test ends by closing it.
func newRunTestApp(t *testing.T, answer string) (*app.App, *agenttest.Gateway) {
	t.Helper()
	settings := `{"default_provider":"mock","default_model":"test-model","snapshot":false,"catalog_source":"http://127.0.0.1:1"}`
	a, gw, _ := newRunTestAppWith(t, answer, settings, app.Options{})
	return a, gw
}

// newRunTestAppWith returns an app as newRunTestApp does, over a data
// directory, which it returns too, whose config file holds settings, with
// the other parts opts gives.
func newRunTestAppWith(t *testing.T, answer, settings string, opts app.Options) (*app.App, *agenttest.Gateway, string) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv(keyEnv, "")
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, config.FileName), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	gatewaytest.WriteCache(t, home, protocoltest.FromAPI(t,
		`{"provider-a":{"id":"provider-a","format":"responses","env":["`+keyEnv+`"],"models":{}}}`))
	gw := &agenttest.Gateway{StreamFunc: func() (agent.StreamResponse, error) { return agenttest.TextResponse(answer), nil }}
	opts.Providers = agenttest.NewProviders(t, gw)
	a, err := app.New(t.Context(), config.NewService(home), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, gw, home
}

// skillRun sends prompt in a printed run with options o, in a project whose
// .agents/skills holds review, and a home directory that holds no skills,
// and returns the system message and the prompt of the request the gateway
// saw, and the path of review's SKILL.md.
func skillRun(t *testing.T, o RunOptions, prompt string) (system, sent agent.Message, path string) {
	t.Helper()
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("USERPROFILE", user)
	settings := `{"default_provider":"mock","default_model":"test-model","catalog_source":"http://127.0.0.1:1",` +
		`"extensions":{"snapshot":{"enabled":false},"titling":{"enabled":false}}}`
	a, gw, _ := newRunTestAppWith(t, "Reviewed.", settings, o.AppOptions())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(wd, skills.Dir, "review", skills.File)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: review\ndescription: Review code.\n---\n\nRun scripts/check.sh.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := runPrompt(t.Context(), &out, a, o, prompt); err != nil {
		t.Fatal(err)
	}
	if len(gw.StreamCalls) != 1 || len(gw.StreamCalls[0]) != 2 {
		t.Fatalf("gateway saw %+v, want one request of the system message and the prompt", gw.StreamCalls)
	}
	return gw.StreamCalls[0][0], gw.StreamCalls[0][1], path
}

// TestRunSkill checks that a printed run lists the project's skills in the
// system prompt of its new session, and that a prompt that invokes one sends
// the model one text of its instructions in the command's place and then
// what the prompt asks.
func TestRunSkill(t *testing.T) {
	system, prompt, path := skillRun(t, RunOptions{Format: OutputText}, "/skill:review check main.go")
	if !strings.Contains(system.TextContent(), "<location>"+path+"</location>") {
		t.Errorf("system message = %q, want it to list review", system.TextContent())
	}
	want := skills.Block{Body: "Run scripts/check.sh.", Args: "check main.go"}.Text()
	if len(prompt.Content) != 1 || prompt.TextContent() != want {
		t.Errorf("prompt sent = %+v, want one text, %q", prompt.Content, want)
	}
}

// TestRunNoSkills checks that with --no-skills a printed run lists no skills
// in the system prompt of its new session, and sends a prompt that would
// invoke one as it is typed, without the skill's instructions.
func TestRunNoSkills(t *testing.T) {
	system, prompt, _ := skillRun(t, RunOptions{Format: OutputText, NoSkills: true}, "/skill:review check main.go")
	if text := system.TextContent(); strings.Contains(text, "<"+skills.ListingTag+">") {
		t.Errorf("system message = %q, want no skills listed", text)
	}
	if len(prompt.Content) != 1 || prompt.Content[0].(message.TextPart).Text != "/skill:review check main.go" {
		t.Errorf("prompt sent = %+v, want its text alone", prompt.Content)
	}
}

// TestRunAppOptions checks that the app a printed run starts on, with the
// options its flags give, leaves the AGENTS.md files out of a new session's
// system prompt with --no-context-files, holds --system-instruction's text
// and then --instructions's in it, offers the model the built-in tools
// --tools names but for those --exclude-tools names, even one flow offers no
// model by default, and stops the run once the model has answered
// --max-steps times, printing the answer it got to and telling of the flag.
func TestRunAppOptions(t *testing.T) {
	o := RunOptions{
		Format: OutputText, SystemInstruction: new("You are a poet."), NoContextFiles: true, Instructions: "Answer in haiku.", MaxSteps: 2,
		Tools: []string{"read", "grep", "bash"}, ExcludeTools: []string{"bash"},
	}
	settings := `{"default_provider":"mock","default_model":"test-model","catalog_source":"http://127.0.0.1:1",` +
		`"extensions":{"snapshot":{"enabled":false},"titling":{"enabled":false},"skills":{"enabled":false}}}`
	a, gw, home := newRunTestAppWith(t, "", settings, o.AppOptions())
	if err := os.WriteFile(filepath.Join(home, app.InstructionsFile), []byte("Call me Sam."), 0o644); err != nil {
		t.Fatal(err)
	}
	gw.StreamFunc = func() (agent.StreamResponse, error) {
		return agenttest.Stream(
			agent.TextDelta{Text: "Still looking."},
			agent.ToolUseStart{ID: "c1", Name: "read"},
			agent.ToolUseEnd{ID: "c1", Input: json.RawMessage(`{"path":"missing.txt"}`)},
			agent.Stop{Reason: agent.StopToolUse},
		), nil
	}
	answer := filepath.Join(t.TempDir(), "answer.txt")
	o.Output = answer

	var out strings.Builder
	err := runPrompt(t.Context(), &out, a, o, "read it")
	if e, ok := errors.AsType[*agent.MaxStepsError](err); !ok || e.Steps != 2 || !strings.Contains(err.Error(), "--max-steps") {
		t.Errorf("run that calls tools forever: err = %v, want it stopped after 2 steps, telling of --max-steps", err)
	}
	if got, want := out.String(), "Still looking.\n"; got != want {
		t.Errorf("output = %q, want the answer the run got to, %q", got, want)
	}
	if data, err := os.ReadFile(answer); err != nil || string(data) != "Still looking." {
		t.Errorf("answer file = %q, %v; want the answer the run got to", data, err)
	}
	if len(gw.StreamCalls) != 2 {
		t.Fatalf("gateway saw %d requests, want 2", len(gw.StreamCalls))
	}
	if first := gw.StreamCalls[0][0]; first.Role != message.RoleSystem || first.TextContent() != app.SystemInstruction(*o.SystemInstruction, nil, o.Instructions) {
		t.Errorf("request opens with %+v, want --system-instruction's text and the instructions alone", first)
	}
	var names []string
	for _, d := range gw.StreamTools[0] {
		names = append(names, d.Name)
	}
	// Requests list the tools by name.
	if want := []string{"grep", "read"}; !slices.Equal(names, want) {
		t.Errorf("tools offered = %v, want %v", names, want)
	}
}

// TestRunTransformsTheReply checks that a run in OutputJSON, with
// instructions for the transform extension, prints the model's transformed
// text as a part of its own, and stores it after the reply, as the last
// part, and what it asked the model apart from the conversation; and that
// later requests send the reply without either.
func TestRunTransformsTheReply(t *testing.T) {
	o := RunOptions{Format: OutputJSON}
	settings := `{"default_provider":"mock","default_model":"test-model","catalog_source":"http://127.0.0.1:1",` +
		`"extensions":{"snapshot":{"enabled":false},"titling":{"enabled":false},"skills":{"enabled":false},` +
		`"transform":{"instructions":"Be brief."}}}`
	a, gw, _ := newRunTestAppWith(t, "", settings, o.AppOptions())
	answers := []string{"Fixed the check.", "It works.", "Committed.", "Saved."}
	calls := 0
	gw.StreamFunc = func() (agent.StreamResponse, error) {
		calls++
		return agenttest.TextResponse(answers[calls-1]), nil
	}

	var out strings.Builder
	if err := runPrompt(t.Context(), &out, a, o, "fix it"); err != nil {
		t.Fatal(err)
	}
	o.Continue = true
	if err := runPrompt(t.Context(), &out, a, o, "commit it"); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"It works.", "Saved."} {
		if !strings.Contains(out.String(), `"type":"transform"`) || !strings.Contains(out.String(), text) {
			t.Errorf("output = %s, want an event of the transformed text %q", out.String(), text)
		}
	}

	if len(gw.StreamCalls) != 4 {
		t.Fatalf("gateway saw %d requests, want one for each reply and one to transform it", len(gw.StreamCalls))
	}
	if call := gw.StreamCalls[1]; len(call) != 2 || !strings.Contains(call[0].TextContent(), transform.Preamble+"\n\nBe brief.") || call[1].TextContent() != "Fixed the check." || len(gw.StreamTools[1]) != 0 {
		t.Errorf("transform request = %+v, want the instructions and the reply alone, with no tools", call)
	}
	if second := gw.StreamCalls[2]; len(second) != 4 || len(second[2].Content) != 1 || second[2].TextContent() != "Fixed the check." {
		t.Errorf("second prompt's request = %+v, want the first reply as the model wrote it", second)
	}

	id, err := RunOptions{Continue: true}.Start().FirstSession(t.Context(), a.Sessions())
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := a.Session(id).Messages()
	if err != nil {
		t.Fatal(err)
	}
	var stored []string
	for _, m := range msgs {
		if m.Role != message.RoleAgent {
			continue
		}
		if p, ok := m.Parts[len(m.Parts)-1].(transform.TransformPart); ok {
			stored = append(stored, p.Text)
		}
	}
	if want := []string{"It works.", "Saved."}; !slices.Equal(stored, want) {
		t.Errorf("stored transformed texts = %q, want %q", stored, want)
	}
	asked, err := a.Sessions().ForkMessagesOf(t.Context(), id, transform.Name)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, m := range asked {
		if m.Role != message.RoleSystem {
			kept = append(kept, message.PartsText(m.Parts))
		}
	}
	if len(asked) != 6 || !slices.Equal(kept, answers) {
		t.Errorf("stored requests = %d messages reading %q, want a system message, the reply and the model's text of each", len(asked), kept)
	}
}

// TestRunTextSkipsTransform checks that a run in OutputText, which prints the
// model's own answer alone, asks no model to transform it, whatever the
// settings of the transform extension, and stores nothing of one.
func TestRunTextSkipsTransform(t *testing.T) {
	o := RunOptions{Format: OutputText}
	settings := `{"default_provider":"mock","default_model":"test-model","catalog_source":"http://127.0.0.1:1",` +
		`"extensions":{"snapshot":{"enabled":false},"titling":{"enabled":false},"skills":{"enabled":false},` +
		`"transform":{"instructions":"Be brief."}}}`
	a, gw, _ := newRunTestAppWith(t, "Fixed the check.", settings, o.AppOptions())
	var out strings.Builder
	if err := runPrompt(t.Context(), &out, a, o, "fix it"); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "Fixed the check.\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if len(gw.StreamCalls) != 1 {
		t.Errorf("gateway saw %d requests, want the prompt's alone", len(gw.StreamCalls))
	}
	id, err := RunOptions{Continue: true}.Start().FirstSession(t.Context(), a.Sessions())
	if err != nil {
		t.Fatal(err)
	}
	if forks, err := a.Sessions().ForkMessages(t.Context(), id); err != nil || len(forks) != 0 {
		t.Errorf("session holds %d messages beside the conversation, %v; want none", len(forks), err)
	}
}

// TestRunQuestionFailsAtOnce checks that a printed run offers the question
// tool, as flow does by default, but that a question the model asks there,
// which no one is there to answer, fails at once, telling the model to go
// on, and that the run goes on to its answer.
func TestRunQuestionFailsAtOnce(t *testing.T) {
	o := RunOptions{Format: OutputText}
	settings := `{"default_provider":"mock","default_model":"test-model","catalog_source":"http://127.0.0.1:1",` +
		`"extensions":{"snapshot":{"enabled":false},"titling":{"enabled":false},"skills":{"enabled":false}}}`
	a, gw, _ := newRunTestAppWith(t, "", settings, o.AppOptions())
	calls := 0
	gw.StreamFunc = func() (agent.StreamResponse, error) {
		calls++
		if calls == 1 {
			return agenttest.ToolCallResponse("c1", "question", `{"questions":[{"question":"Which?","header":"Which","options":[{"label":"A"}]}]}`), nil
		}
		return agenttest.TextResponse("Went with A."), nil
	}

	var out strings.Builder
	if err := runPrompt(t.Context(), &out, a, o, "pick one"); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "Went with A.\n" {
		t.Errorf("output = %q, want the answer after the question failed", got)
	}
	if len(gw.StreamCalls) != 2 {
		t.Fatalf("gateway saw %d requests, want 2", len(gw.StreamCalls))
	}
	if !slices.ContainsFunc(gw.StreamTools[0], func(d agent.ToolDefinition) bool { return d.Name == "question" }) {
		t.Errorf("tools offered = %+v, want question among them", gw.StreamTools[0])
	}
	var result message.ToolResultPart
	for _, m := range gw.StreamCalls[1] {
		for _, p := range m.Content {
			if r, ok := p.(message.ToolResultPart); ok {
				result = r
			}
		}
	}
	if !result.IsError || !strings.HasPrefix(result.Text, agent.ErrNoAsker.Error()) {
		t.Errorf("question call ended %+v, want it failed as no one can answer", result)
	}
}

// TestCheckTools checks that a printed run refuses a name of --tools or
// --exclude-tools that no built-in tool has, naming the flag and the name,
// before the app starts, and takes the names of built-in tools.
func TestCheckTools(t *testing.T) {
	if err := checkTools(RunOptions{Tools: []string{"read", "grep"}, ExcludeTools: []string{"b*"}}); err != nil {
		t.Errorf("built-in tools: %v", err)
	}
	for _, tt := range []struct {
		o    RunOptions
		want string
	}{
		{RunOptions{Tools: []string{"read", "model-x"}}, "--tools: unknown tool: model-x"},
		{RunOptions{ExcludeTools: []string{"model-x"}}, "--exclude-tools: unknown tool: model-x"},
	} {
		if err := checkTools(tt.o); err == nil || !strings.HasPrefix(err.Error(), tt.want) {
			t.Errorf("%+v: err = %v, want it to start %q", tt.o, err, tt.want)
		}
	}
}

// TestAttachFiles checks that --file attaches an image and a PDF whole, of
// the media types their content shows, and a text file as text that names
// its absolute path, in order, and that it refuses a file of another type and one
// that cannot be read.
func TestAttachFiles(t *testing.T) {
	dir := t.TempDir()
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	files := map[string][]byte{
		"shot.png":  png,
		"spec.pdf":  []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n"),
		"notes.txt": []byte("first line\nsecond line\n"),
		"blob.bin":  {0x00, 0x01, 0xfe, 0xff},
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	t.Chdir(dir)
	notes, err := filepath.Abs("notes.txt")
	if err != nil {
		t.Fatal(err)
	}

	parts, err := attachFiles([]string{path("shot.png"), path("spec.pdf"), "notes.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 {
		t.Fatalf("parts = %+v, want 3", parts)
	}
	for i, want := range []message.FilePart{
		{Data: base64.StdEncoding.EncodeToString(png), MediaType: "image/png", Filename: "shot.png"},
		{Data: base64.StdEncoding.EncodeToString(files["spec.pdf"]), MediaType: "application/pdf", Filename: "spec.pdf"},
	} {
		got, ok := parts[i].(message.FilePart)
		if !ok || got.ID == "" {
			t.Errorf("part %d = %+v, want a file part with an ID", i, parts[i])
			continue
		}
		got.ID = ""
		if got != want {
			t.Errorf("part %d = %+v, want %+v", i, got, want)
		}
	}
	text, ok := parts[2].(message.TextPart)
	if want := "<file path=\"" + notes + "\">\nfirst line\nsecond line\n</file>"; !ok || text.ID == "" || text.Text != want {
		t.Errorf("part 2 = %+v, want a text part with an ID holding %q", parts[2], want)
	}

	if _, err := attachFiles([]string{path("blob.bin")}); err == nil || !strings.Contains(err.Error(), "blob.bin") {
		t.Errorf("attach a binary file: err = %v, want it refused, naming the file", err)
	}
	if _, err := attachFiles([]string{path("missing.png")}); err == nil || !strings.HasPrefix(err.Error(), "--file: ") {
		t.Errorf("attach a missing file: err = %v, want an error about --file", err)
	}
}

// TestRunPromptFiles checks that a run sends the parts it attaches after
// the prompt's text, in the prompt it stores too.
func TestRunPromptFiles(t *testing.T) {
	a, gw := newRunTestApp(t, "A cat.")
	file := message.FilePart{ID: message.NewPartID(), Data: "AAAA", MediaType: "image/png", Filename: "cat.png"}
	if err := runPrompt(t.Context(), new(strings.Builder), a, RunOptions{Format: OutputText}, "what is this?", file); err != nil {
		t.Fatal(err)
	}
	if len(gw.StreamCalls) != 1 {
		t.Fatalf("gateway saw %d requests, want 1", len(gw.StreamCalls))
	}
	sent := gw.StreamCalls[0][len(gw.StreamCalls[0])-1]
	if sent.Role != message.RoleUser || len(sent.Content) != 2 || sent.TextContent() != "what is this?" || sent.Content[1] != file {
		t.Errorf("prompt sent = %+v, want its text and then the file", sent)
	}
	sessions, err := a.Sessions().ListSessions(t.Context())
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, %v; want the run's", sessions, err)
	}
	msgs, err := a.Session(sessions[0].ID).Messages()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(msgs, func(m app.Message) bool { return m.Role == message.RoleUser })
	if i < 0 || len(msgs[i].Parts) != 2 || msgs[i].Parts[1] != file {
		t.Errorf("stored messages = %+v, want the prompt with the file", msgs)
	}
}

// TestRunPrompt checks that a run prints the final answer, writes it to
// the output file, and stores the prompt and the answer in a new session, which
// --continue then sends the next prompt to.
func TestRunPrompt(t *testing.T) {
	a, _ := newRunTestApp(t, "All green.")
	answer := filepath.Join(t.TempDir(), "answer.txt")

	var out strings.Builder
	if err := runPrompt(t.Context(), &out, a, RunOptions{Format: OutputText, Output: answer}, "fix the tests"); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "All green.\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if data, err := os.ReadFile(answer); err != nil || string(data) != "All green." {
		t.Errorf("answer file = %q, %v; want %q", data, err, "All green.")
	}
	sessions, err := a.Sessions().ListSessions(t.Context())
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %d, %v; want the one the run stored", len(sessions), err)
	}
	id := sessions[0].ID

	out.Reset()
	if err := runPrompt(t.Context(), &out, a, RunOptions{Format: OutputText, Continue: true}, "and the lint"); err != nil {
		t.Fatal(err)
	}
	sessions, err = a.Sessions().ListSessions(t.Context())
	if err != nil || len(sessions) != 1 || sessions[0].ID != id {
		t.Fatalf("sessions after --continue = %+v, %v; want %s alone", sessions, err, id)
	}
	msgs, err := a.Session(id).Messages()
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	for _, m := range msgs {
		if m.Role == message.RoleUser {
			prompts = append(prompts, messageText(m.Parts))
		}
	}
	if got := strings.Join(prompts, "|"); got != "fix the tests|and the lint" {
		t.Errorf("prompts of %s = %q, want both runs' prompts", id, got)
	}
}

// TestRunPromptUnknownSession checks that --session refuses a session that
// is not stored, and stores none.
func TestRunPromptUnknownSession(t *testing.T) {
	a, gw := newRunTestApp(t, "hi")
	err := runPrompt(t.Context(), new(strings.Builder), a, RunOptions{Format: OutputText, Session: "ses_missing"}, "hi")
	if err == nil || !strings.Contains(err.Error(), "ses_missing") {
		t.Errorf("run on a missing session: err = %v, want it to name the session", err)
	}
	if len(gw.StreamCalls) != 0 {
		t.Errorf("gateway saw %d requests, want none", len(gw.StreamCalls))
	}
}

// TestRunPromptFailure checks that a run whose model fails reports the
// failure and writes no answer file.
func TestRunPromptFailure(t *testing.T) {
	a, gw := newRunTestApp(t, "")
	gw.StreamFunc = func() (agent.StreamResponse, error) { return nil, errors.New("upstream down") }
	answer := filepath.Join(t.TempDir(), "answer.txt")
	err := runPrompt(t.Context(), new(strings.Builder), a, RunOptions{Format: OutputText, Output: answer}, "hi")
	if err == nil || !strings.Contains(err.Error(), "upstream down") {
		t.Errorf("failed run: err = %v, want the model's failure", err)
	}
	if _, err := os.Stat(answer); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("answer file after a failed run: %v, want none", err)
	}
}

// TestRunExclusiveSessionFlags runs the run command with session flags that
// conflict: two that choose a session, --no-session with one that chooses
// a stored session, and --dir with --session, which works in the session's
// own folder. The command fails before Run, so no app starts.
func TestRunExclusiveSessionFlags(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"-c", "--session", "ses_1"}, "--continue and --session"},
		{[]string{"--no-session", "-c"}, "--no-session and --continue"},
		{[]string{"--no-session", "--session", "ses_1"}, "--no-session and --session"},
		{[]string{"--dir", "..", "--session", "ses_1"}, "--dir and --session"},
		{[]string{"--tools", "read", "-c"}, "--tools and --continue"},
		{[]string{"--exclude-tools", "bash", "--session", "ses_1"}, "--exclude-tools and --session"},
	} {
		args := append(append([]string{"run"}, tt.args...), "hi")
		want := "flow run: use only one of " + tt.want
		if err := rootCmd.Execute(t.Context(), args); err == nil || err.Error() != want {
			t.Errorf("execute %q: err = %v, want %q", args, err, want)
		}
	}
}

// TestRunPromptNoSession checks that a run with NoSession prints the answer
// and writes its file, and keeps no session, whether it finishes or fails.
func TestRunPromptNoSession(t *testing.T) {
	a, gw := newRunTestApp(t, "All green.")
	answer := filepath.Join(t.TempDir(), "answer.txt")
	var out strings.Builder
	if err := runPrompt(t.Context(), &out, a, RunOptions{Format: OutputText, Output: answer, NoSession: true}, "fix the tests"); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "All green.\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if data, err := os.ReadFile(answer); err != nil || string(data) != "All green." {
		t.Errorf("answer file = %q, %v; want %q", data, err, "All green.")
	}
	if sessions, err := a.Sessions().ListSessions(t.Context()); err != nil || len(sessions) != 0 {
		t.Errorf("sessions after the run = %+v, %v; want none", sessions, err)
	}

	gw.StreamFunc = func() (agent.StreamResponse, error) { return nil, errors.New("upstream down") }
	err := runPrompt(t.Context(), new(strings.Builder), a, RunOptions{Format: OutputText, NoSession: true}, "hi")
	if err == nil || !strings.Contains(err.Error(), "upstream down") {
		t.Errorf("failed run: err = %v, want the model's failure", err)
	}
	if sessions, err := a.Sessions().ListSessions(t.Context()); err != nil || len(sessions) != 0 {
		t.Errorf("sessions after the failed run = %+v, %v; want none", sessions, err)
	}
}

// TestEnterDir checks that --dir makes its folder the working directory,
// that no --dir leaves it, and that a folder that does not exist fails.
func TestEnterDir(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("sub", 0o755); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs("sub")
	if err != nil {
		t.Fatal(err)
	}
	if err := enterDir(""); err != nil {
		t.Fatal(err)
	}
	if err := enterDir("sub"); err != nil {
		t.Fatal(err)
	}
	got, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if g, w := evalPath(t, got), evalPath(t, want); g != w {
		t.Errorf("working directory = %q, want %q", g, w)
	}
	if err := enterDir("missing"); err == nil || !strings.HasPrefix(err.Error(), "--dir: ") {
		t.Errorf("enterDir(missing) = %v, want an error about --dir", err)
	}
}

// evalPath returns path with its symbolic links resolved, as a temporary
// folder has them on some systems.
func evalPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// TestRunPromptName checks that --name titles the run's session, a new one
// or the one it continues, and that it is no error when the run stored
// nothing.
func TestRunPromptName(t *testing.T) {
	a, gw := newRunTestApp(t, "All green.")
	if err := runPrompt(t.Context(), new(strings.Builder), a, RunOptions{Format: OutputText, Name: "Fix the tests"}, "fix the tests"); err != nil {
		t.Fatal(err)
	}
	sessions, err := a.Sessions().ListSessions(t.Context())
	if err != nil || len(sessions) != 1 || sessions[0].Title != "Fix the tests" {
		t.Fatalf("sessions = %+v, %v; want one titled Fix the tests", sessions, err)
	}
	if err := runPrompt(t.Context(), new(strings.Builder), a, RunOptions{Format: OutputText, Continue: true, Name: "Fix the lint"}, "and the lint"); err != nil {
		t.Fatal(err)
	}
	if sess, err := a.Sessions().Session(t.Context(), sessions[0].ID); err != nil || sess.Title != "Fix the lint" {
		t.Errorf("continued session = %+v, %v; want it titled Fix the lint", sess, err)
	}

	gw.StreamFunc = func() (agent.StreamResponse, error) { return nil, errors.New("upstream down") }
	err = runPrompt(t.Context(), new(strings.Builder), a, RunOptions{Format: OutputText, Session: "ses_missing", Name: "x"}, "hi")
	if err == nil || strings.Contains(err.Error(), "--name") {
		t.Errorf("named run on a missing session: err = %v, want the session's error alone", err)
	}
}

// TestRootFlagsAfterPrompt checks that the root command reads flags that
// follow the prompt as flags, not as words of the prompt: --format without
// --print is refused wherever it stands, and so is --name with
// --no-session.
func TestRootFlagsAfterPrompt(t *testing.T) {
	for _, args := range [][]string{{"fix it", "--format", "json"}, {"fix", "--name", "x", "it"}} {
		if err := rootCmd.Execute(t.Context(), args); !errors.Is(err, errNeedsPrint) {
			t.Errorf("execute %q: err = %v, want %v", args, err, errNeedsPrint)
		}
	}
	const want = "flow: use only one of --no-session and --name"
	if err := rootCmd.Execute(t.Context(), []string{"-p", "hi", "--no-session", "-n", "x"}); err == nil || err.Error() != want {
		t.Errorf("execute -p --no-session -n: err = %v, want %q", err, want)
	}
}
