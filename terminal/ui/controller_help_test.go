package ui

import (
	"strings"
	"testing"
)

// TestHelpCommand checks that /help adds a system notice under its title.
func TestHelpCommand(t *testing.T) {
	s, _ := newTestService(t)
	s.InitSession(t.Context(), "")
	out := s.HandleSubmit("/help")
	if len(out) == 0 {
		t.Fatal("/help added nothing")
	}
	n, ok := toastOf(out[len(out)-1])
	if !ok || n.Title != HelpTitle || n.Surface != NoticeBar {
		t.Errorf("/help = %+v, want a bar notice titled %s", out[len(out)-1], HelpTitle)
	}
}

// TestHelpLines checks that /help lists every command it is given by the
// name the user types, then, under a blank row, every key.
func TestHelpLines(t *testing.T) {
	lines := HelpLines(SlashCommands)
	if len(lines) != len(SlashCommands)+1+len(Keys) {
		t.Fatalf("%d lines, want a row for each command and key and a blank row", len(lines))
	}
	for i, c := range SlashCommands {
		if text := lines[i].PlainText(); !strings.HasPrefix(text, c.Name.String()+" ") || !strings.HasSuffix(text, c.Desc) {
			t.Errorf("row %d = %q, want %s and its description", i, text, c.Name)
		}
	}
	if blank := lines[len(SlashCommands)].PlainText(); blank != "" {
		t.Errorf("row after the commands = %q, want it blank", blank)
	}
	for i, k := range Keys {
		if text := lines[len(SlashCommands)+1+i].PlainText(); !strings.HasPrefix(text, k.Key+" ") {
			t.Errorf("key row %d = %q, want it to start with %s", i, text, k.Key)
		}
	}
}
