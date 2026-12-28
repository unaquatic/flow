package app

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/unaquatic/flow/config"
)

// TestSend_WritesTheSessionLog checks that a run logs its start, its prompt,
// its reply, and its end to the session's log.
func TestSend_WritesTheSessionLog(t *testing.T) {
	prev := slog.Default()
	dir := t.TempDir()
	closeLog := InitLogging(dir, config.LogInfo)
	t.Cleanup(func() {
		slog.SetDefault(prev)
		closeLog()
	})

	a, _ := newActorTestApp(t, "hello there")
	events := a.Subscribe(t.Context())
	send(t, a, "ses_log", SendInput{Text: "hi", MessageID: "msg_user1"})
	collectUntilIdle(t, events)

	data, err := os.ReadFile(filepath.Join(dir, "logs", "ses_log.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`msg="run started"`, `msg="prompt stored"`, `message=msg_user1`, `msg="message ended"`, `msg="run ended"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("session log lacks %s:\n%s", want, data)
		}
	}
}

// TestRendererLog checks that the renderer's diagnostics go to the data
// directory, never to the folder flow runs in, and only at level debug.
func TestRendererLog(t *testing.T) {
	a, _ := newActorTestApp(t, "")
	a.config.Dir = t.TempDir()
	for _, tt := range []struct {
		level config.LogLevel
		want  string
	}{
		{config.LogDebug, filepath.Join(a.config.Dir, "logs", "fluid.log")},
		{config.LogInfo, ""},
		{config.LogWarn, ""},
		{config.LogError, ""},
		{"", ""},
	} {
		if got := a.RendererLog(tt.level); got != tt.want {
			t.Errorf("RendererLog(%q) = %q, want %q", tt.level, got, tt.want)
		}
	}
}
