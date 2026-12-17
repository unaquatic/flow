// Package ui shows the calls of flow's built-in tools in the terminal UI, as
// the terminal side of the tools extension. The transcript draws every tool
// call in a ui.ToolBox; this package tells the boxes what the built-in tools'
// calls hold, as a ui.ToolFormatter:
//
//   - bash: in the header, its description, and how long it ran once it
//     ends, as BashStatus gives it, or without a description the names of
//     the commands it runs and the operators between them, as BashSummary
//     gives them; in the details, the command as a command line, and its
//     timeout when it is not the default;
//   - read, write, and edit: their header alone, the path and the lines a
//     read reads, expanded or not, but why a call failed, as the changes of
//     the turn show what an edit or a write changes;
//   - grep: the number of matches once it completes;
//   - ls: the label "List";
//   - todo: the list it writes, and how many of its items are done,
//     expanded whatever Ctrl+O says;
//   - question: the questions it asks, and the answers it got, expanded
//     whatever Ctrl+O says, as QuestionView gives them.
//
// Any other tool's call, such as glob's, shows as the box shows every call.
package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/extension/tools/internal/builtin"
	"github.com/unaquatic/flow/internal/shell"
	"github.com/unaquatic/flow/terminal/ui"
	"github.com/unaquatic/fluid/textbuf"
)

// Extension describes how the calls of flow's built-in tools show. It
// implements ui.ToolFormatter, and shows no parts or views of its own.
type Extension struct{}

var _ ui.ToolFormatter = (*Extension)(nil)

// New returns the formats of the built-in tools' calls.
func New() *Extension { return &Extension{} }

// NewPartView returns nil: the extension adds no parts.
func (*Extension) NewPartView(message.ContentPart, ui.ViewHost) ui.PartView { return nil }

// NewSegmentView returns nil: the extension shows nothing under a message.
func (*Extension) NewSegmentView(ui.ChatMessage, ui.ViewHost) ui.SegmentView { return nil }

// FormatTool returns how a call of a built-in tool shows, as the package doc
// lists them, and reports false for the call of any other tool.
func (*Extension) FormatTool(call message.ToolPart) (ui.ToolView, bool) {
	args := ui.DecodeToolArgs(call.Input())
	switch call.Name {
	case "bash":
		command, timeout := BashCommand(args)
		view := ui.ToolView{
			Summary:  BashSummary(command),
			ParamKey: "command",
			Param:    command,
			Shell:    true,
			Notes:    nonEmpty(timeout),
			Unnoted:  []string{"description", "timeout_ms"},
		}
		if desc := ui.FirstLine(strings.TrimSpace(ui.StringField(args, "description"))); desc != "" {
			view.Title = desc
			view.Status = BashStatus(call)
		}
		return view, true
	case "read":
		return ui.ToolView{HeaderNote: ReadLines(call), ParamInHeader: true, HeaderOnly: true}, true
	case "write", "edit":
		// The changes of the turn show what they change.
		return ui.ToolView{ParamInHeader: true, HeaderOnly: true}, true
	case "grep":
		view := ui.ToolView{ParamInHeader: true}
		if state, ok := call.State.(message.ToolStateCompleted); ok {
			view.Status = GrepMatches(strings.TrimRight(state.Output, "\n"))
		}
		return view, true
	case "ls":
		return ui.ToolView{Label: "List", ParamInHeader: true}, true
	case "todo":
		return TodoView(call), true
	case "question":
		return QuestionView(call), true
	}
	return ui.ToolView{}, false
}

// QuestionWaiting is the status of a question call while it waits for the
// user's answers.
const QuestionWaiting = "[waiting]"

// QuestionAnswerIndent starts each answer line of a question call's box, so
// that the answer lines up with the text of the question above it, after
// its number, such as "[1] ".
const QuestionAnswerIndent = "    "

// QuestionView returns how a question call shows: expanded whatever Ctrl+O
// says, its header the label "Question" alone, as the indicator names the
// call while it waits, and under it a line for each question, numbered as
// "[1]". While the call waits, each line is the question, with an answer
// line below it, ui.NotAnswered, muted, lined up with the question's text
// by QuestionAnswerIndent, and its status is QuestionWaiting. Once it ends,
// the lines are as AnswerLines gives them: each question itself, in the
// text color, with its answer at its right, muted, as the review banner
// shows it, as agent.Answer.String gives it, such as "go vet, gofmt", or
// ui.NotAnswered for a question with no answer, as once it is dismissed or
// when the user left it unanswered, the answers lined up in a column. The
// lines stand for its output. A dismissed
// call shows them under the status "[dismissed]", and a call that failed
// otherwise why it failed. Input that holds no valid questions shows as the
// box shows any call's.
func QuestionView(call message.ToolPart) ui.ToolView {
	view := ui.ToolView{Label: "Question", Unnoted: []string{"questions"}, BodyLang: "text"}
	v, ok := ui.DecodeToolArgs(call.Input())["questions"]
	if !ok {
		return view
	}
	qs, err := builtin.ParseQuestions(v)
	if err != nil {
		return view
	}
	view.KeepExpanded = true

	var answers []agent.Answer
	switch state := call.State.(type) {
	case message.ToolStateRunning:
		view.Status = QuestionWaiting
	case message.ToolStateCompleted:
		answers, _ = builtin.QuestionAnswers(state.Metadata)
		view.OutputInBody = true
	case message.ToolStateError:
		// The model reads why it was dismissed, which the status tells.
		status, _ := ui.ErrorStatus(state.Error)
		view.OutputInBody = status == "["+builtin.DismissedNote+"]"
	}
	// The questions stand out while they wait.
	if Waiting(call) {
		for i, q := range qs {
			view.Lines = append(view.Lines,
				ui.ToolLine{Text: fmt.Sprintf("[%d] %s", i+1, q.Question)},
				ui.ToolLine{Text: QuestionAnswerIndent + ui.NotAnswered, Muted: true},
			)
		}
		return view
	}
	view.Lines = AnswerLines(qs, answers)
	return view
}

// AnswerNameGap is the space between the longest question of AnswerLines
// and the column of answers, as between a banner's names and descriptions.
const AnswerNameGap = 2

// AnswerLines returns a line for each of qs, as the review banner lists
// them: the question itself, numbered as "[1]", on one line, its runs of
// spaces joined into one, in the text color, as the banner's names are, and
// at its right, in a column after the longest question, muted, as the
// banner's descriptions are, its answer among answers, as
// agent.Answer.String gives it, or ui.NotAnswered when it has none.
func AnswerLines(qs []agent.Question, answers []agent.Answer) []ui.ToolLine {
	names := make([]string, len(qs))
	width := 0
	for i, q := range qs {
		names[i] = fmt.Sprintf("[%d] %s", i+1, strings.Join(strings.Fields(q.Question), " "))
		width = max(width, textbuf.StringWidth(names[i]))
	}
	lines := make([]ui.ToolLine, len(qs))
	for i, name := range names {
		pad := strings.Repeat(" ", width-textbuf.StringWidth(name)+AnswerNameGap)
		lines[i] = ui.ToolLine{Text: name + pad, Detail: ui.NotAnswered, DetailMuted: true}
		if i < len(answers) && !answers[i].Unanswered() {
			lines[i].Detail = answers[i].String()
		}
	}
	return lines
}

// Waiting reports whether call has not ended: its input streams, or it
// waits for the answers.
func Waiting(call message.ToolPart) bool {
	switch call.State.(type) {
	case message.ToolStatePending, message.ToolStateRunning:
		return true
	}
	return false
}

// TodoView returns how a todo call shows: expanded whatever Ctrl+O says, the
// list it writes, an item a line as the todo tool lists it, which stands for
// its output once it completes, the items done or not started muted, so that
// the one in progress stands out, and in the header how many of its items
// are done out of all, as "Todo [1/3]". Input that holds no valid list shows
// as the box shows any call's.
func TodoView(call message.ToolPart) ui.ToolView {
	_, completed := call.State.(message.ToolStateCompleted)
	view := ui.ToolView{Unnoted: []string{"todos"}, BodyLang: "text", OutputInBody: completed, KeepExpanded: true}
	v, ok := ui.DecodeToolArgs(call.Input())["todos"]
	if !ok {
		return view
	}
	list, err := builtin.ParseTodos(v)
	if err != nil {
		return view
	}
	if len(list) == 0 {
		view.Lines = []ui.ToolLine{{Text: builtin.NoTodos, Muted: true}}
		return view
	}
	for _, item := range list {
		view.Lines = append(view.Lines, ui.ToolLine{Text: item.String(), Muted: item.Status != builtin.TodoInProgress})
	}
	view.HeaderNote = fmt.Sprintf("[%d/%d]", list.Done(), len(list))
	return view
}

// nonEmpty returns s as the one note of a list, or no notes when it is "".
func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

// BashCommand returns the command of a bash call with args, without the
// newlines that end it, and a note, "[timeout 120s]", when the call runs under
// a timeout other than the default. Both are "" when args hold no command.
func BashCommand(args map[string]any) (command, note string) {
	command = strings.TrimRight(ui.StringField(args, "command"), "\n")
	if command == "" {
		return "", ""
	}
	if timeout := builtin.BashTimeout(args); timeout != builtin.DefaultBashTimeout {
		note = "[timeout " + builtin.FormatSeconds(timeout) + "]"
	}
	return command, note
}

// BashStatus returns the status of a bash call shown by its description:
// how long it ran once it ends, as "[12s]", after the reason a failed call
// failed, as "[exit 1] [12s]", or "" for the status its state gives, as
// while it runs or when its times are not known.
func BashStatus(call message.ToolPart) string {
	var started, ended time.Time
	var failed string
	switch state := call.State.(type) {
	case message.ToolStateCompleted:
		started, ended = state.StartedAt, state.EndedAt
	case message.ToolStateError:
		started, ended = state.StartedAt, state.EndedAt
		failed, _ = ui.ErrorStatus(state.Error)
	default:
		return ""
	}
	if started.IsZero() || ended.IsZero() {
		return failed
	}
	took := "[" + ui.FormatDuration(ended.Sub(started)) + "]"
	if failed != "" {
		return failed + " " + took
	}
	return took
}

// BashSummary returns the header's summary of command: the names of the
// commands it runs, unexpanded, with the operators and compound commands
// between them, as shell.Outline gives them, such as "cd && go | grep" for
// "cd calc && go test ./... | grep -v ok". It returns "", for the header to
// show the command's first line, for a command bash would not run.
func BashSummary(command string) string {
	outline, err := shell.Outline(command)
	if err != nil {
		return ""
	}
	return outline
}

// ReadLines returns the lines a read call reads, as ReadRange gives them for
// its input and, once it has completed, its output. It returns "" for a call
// that reads the whole file and for any other tool's call.
func ReadLines(call message.ToolPart) string {
	if call.Name != "read" {
		return ""
	}
	state, completed := call.State.(message.ToolStateCompleted)
	var output string
	if completed {
		output = strings.TrimRight(state.Output, "\n")
	}
	return ReadRange(ui.DecodeToolArgs(call.Input()), output, completed)
}

// ReadRange returns the lines a read call with args reads, as "[8-14]", or ""
// when it reads the whole file. Once the call has completed with output, the
// output tells: the read tool ends it with a notice such as "[showing lines
// 8-14 of 29]" when it left out lines after them, and otherwise it holds the
// lines from offset to the end. Before that, the range follows from offset
// and limit, as "[8-]" without a limit.
func ReadRange(args map[string]any, output string, completed bool) string {
	offset, _ := builtin.NumberAsInt64(args["offset"])
	limit, _ := builtin.NumberAsInt64(args["limit"])
	first := max(offset, 1)
	if completed {
		var from, to int
		if _, err := fmt.Sscanf(output[strings.LastIndexByte(output, '\n')+1:], "[showing lines %d-%d of", &from, &to); err == nil {
			return fmt.Sprintf("[%d-%d]", from, to)
		}
		if first == 1 || output == "" {
			return ""
		}
		return fmt.Sprintf("[%d-%d]", first, first+int64(strings.Count(output, "\n")))
	}
	switch {
	case limit > 0:
		return fmt.Sprintf("[%d-%d]", first, first+limit-1)
	case first > 1:
		return fmt.Sprintf("[%d-]", first)
	}
	return ""
}

// GrepMatches returns the number of matches in output, the output of a
// completed grep call, as "[3 matches]", "[1 match]", or "[no matches]". A
// count the grep tool cut short, by its limit or its size limit, reads
// "[100+ matches]".
func GrepMatches(output string) string {
	if output == "" || strings.HasPrefix(output, "[no matches]") {
		return "[no matches]"
	}
	// The matches come first, one per line, and any notices after a blank
	// line.
	matches, notices, _ := strings.Cut(output, "\n\n")
	count := strconv.Itoa(strings.Count(matches, "\n") + 1)
	if strings.Contains(notices, "showing first") {
		count += "+"
	}
	if count == "1" {
		return "[1 match]"
	}
	return "[" + count + " matches]"
}
