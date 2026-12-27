package ui

import (
	"fmt"
	"math"
	"strings"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/fluid/style"
)

// FormatContentPart formats one content part as Markdown. Tool parts use their
// plain-text header and output representation, as any tool's call shows.
func FormatContentPart(part message.ContentPart) string {
	switch p := part.(type) {
	case message.TextPart:
		if p.Text == "" {
			return Tag("text") + " (empty)"
		}
		return p.Text
	case message.ReasoningPart:
		return Tag("reasoning") + "\n> " + p.Text
	case message.ToolPart:
		header, status, output := ToolHeaderOutput(p, ToolView{}, style.Color{}, style.Color{})
		text := header.PlainText()
		if status != "" {
			text += " " + status
		}
		if output != "" {
			text += "\n" + output
		}
		return text
	case message.ToolUsePart:
		return Tag("tool_use") + " `" + p.Name + "` " + Truncate(string(p.Input), 80)
	case message.ToolResultPart:
		header := Tag("tool_result")
		if p.IsError {
			header = Tag("tool_result error")
		}
		body := Truncate(p.Text, 200)
		if p.Name != "" {
			return header + " `" + p.Name + "` " + body
		}
		return header + " " + body
	case message.ImagePart:
		mt := "image"
		if p.Source != nil && p.Source.MediaType != "" {
			mt = p.Source.MediaType
		}
		return Tag("image") + " `" + mt + "`"
	case message.FilePart:
		name := p.Filename
		if name == "" {
			name = p.MediaType
		}
		return Tag("file") + " `" + name + "`"
	case message.UsagePart:
		return UsageHeader(p.Usage)
	default:
		return Tag(string(part.PartType()))
	}
}

// PromptMarkdown returns text, a prompt as it was typed or pasted, as
// Markdown that shows each of its line breaks: a line that another line
// follows in the same paragraph ends in a hard line break, two spaces, where
// Markdown would join the two lines with a space. A line that ends in one
// already is left as it is, as are the lines of a fenced code block, which
// show as they are.
func PromptMarkdown(text string) string {
	lines := strings.Split(text, "\n")
	fence := ""
	for i, line := range lines {
		if marker := FenceMarker(line); marker != "" {
			switch {
			case fence == "":
				fence = marker
			case strings.HasPrefix(marker, fence) && strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), fence[:1])) == "":
				fence = ""
			}
			continue
		}
		if fence != "" || i == len(lines)-1 || strings.TrimSpace(line) == "" || strings.TrimSpace(lines[i+1]) == "" {
			continue
		}
		if !strings.HasSuffix(line, "  ") && !strings.HasSuffix(line, "\\") {
			lines[i] = line + "  "
		}
	}
	return strings.Join(lines, "\n")
}

// FenceMarker returns the run of three or more backticks or tildes that
// line, a line of Markdown, opens or closes a fenced code block with, after
// an indent of up to three spaces, or "" when it is no fence.
func FenceMarker(line string) string {
	rest := strings.TrimLeft(line, " ")
	if len(line)-len(rest) > 3 || rest == "" || rest[0] != '`' && rest[0] != '~' {
		return ""
	}
	n := len(rest) - len(strings.TrimLeft(rest, rest[:1]))
	if n < 3 {
		return ""
	}
	return rest[:n]
}

// Tag formats name as a bracketed content label.
func Tag(name string) string {
	return "[" + name + "]"
}

// RoleTag returns the tag that names role in the session tree and the
// session list's preview, such as "[user]" or "[agent]".
func RoleTag(role message.Role) string {
	return Tag(role.String())
}

// ToolTag returns the tag that names a tool in the session tree: its name in
// snake case, as SnakeName gives it, such as "[bash]" for "bash" and
// "[web_search]" for "webSearch" or "web-search", or the lower-case
// UnnamedToolLabel for a name with no words.
func ToolTag(name string) string {
	snake := SnakeName(name)
	if snake == "" {
		snake = strings.ToLower(UnnamedToolLabel)
	}
	return Tag(snake)
}

// SnakeName returns the words of an identifier, such as a tool's name, as
// NameWords splits them, in lower case and joined by underscores, such as
// "web_search" for "webSearch", "web-search", or "WebSearch", and
// "http_request" for "HTTPRequest". Bytes of name that are not valid UTF-8
// show as U+FFFD, and a name with no words is "".
func SnakeName(name string) string {
	var words []string
	for word := range NameWords(strings.ToValidUTF8(name, "\uFFFD")) {
		words = append(words, strings.ToLower(word))
	}
	return strings.Join(words, "_")
}

// ContextTag names the system message a session opens with in the session
// tree, as ContextLabel heads its box in the transcript.
var ContextTag = Tag(strings.ToLower(ContextLabel))

// FormatTokens formats a token count in thousands, or in millions from a
// million, with a K or M suffix: to one decimal place below ten, and whole
// from ten. A count below a hundred shows as 0.1K, so that no count but zero
// reads as none.
func FormatTokens(n int) string {
	switch {
	case n <= 0:
		return "0K"
	case n < 100:
		return "0.1K"
	case n < 9_950:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	case n < 999_500:
		return fmt.Sprintf("%.0fK", math.Round(float64(n)/1e3))
	case n < 9_950_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	default:
		return fmt.Sprintf("%.0fM", math.Round(float64(n)/1e6))
	}
}

// FormatCost formats a cost in US dollars to the cent, such as "$0.42".
func FormatCost(usd float64) string {
	return fmt.Sprintf("$%.2f", usd)
}

// Truncate returns s unchanged when it fits within n bytes. Otherwise, it
// returns a valid UTF-8 prefix of at most n bytes followed by an ellipsis.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Move the cut before any partial UTF-8 encoding.
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// JoinStyledLines joins styled text with newline chunks.
func JoinStyledLines(lines []style.StyledText) style.StyledText {
	var chunks []style.TextChunk
	for i, line := range lines {
		if i > 0 {
			chunks = append(chunks, style.Plain("\n"))
		}
		chunks = append(chunks, line.Chunks...)
	}
	return style.NewStyledText(chunks...)
}
