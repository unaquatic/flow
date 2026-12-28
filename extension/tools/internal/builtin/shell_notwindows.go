//go:build !windows

package builtin

// bashShells returns where bash is looked for, in order: PATH.
func bashShells() []string { return []string{"bash"} }
