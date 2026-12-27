package builtin

import (
	"slices"
	"testing"
)

// TestKeepOnCompact checks that a compaction keeps the calls of todo and
// question alone, which hold the plan and the user's answers.
func TestKeepOnCompact(t *testing.T) {
	var kept []string
	for _, tool := range All() {
		if tool.KeepOnCompact {
			kept = append(kept, tool.Name)
		}
	}
	if want := []string{"todo", "question"}; !slices.Equal(kept, want) {
		t.Errorf("tools kept on compact = %q, want %q", kept, want)
	}
}
