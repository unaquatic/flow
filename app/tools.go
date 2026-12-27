package app

import (
	"slices"

	"github.com/unaquatic/flow/agent"
)

// Tools returns the tools the model may call, which the extensions add.
func (a *App) Tools() *agent.Tools {
	return a.tools
}

// KeptTools returns the names of the app's tools whose calls a compaction
// keeps, those that set agent.Tool.KeepOnCompact, sorted.
func (a *App) KeptTools() []string {
	var names []string
	for _, t := range a.tools.List() {
		if t.KeepOnCompact {
			names = append(names, t.Name)
		}
	}
	slices.Sort(names)
	return names
}
