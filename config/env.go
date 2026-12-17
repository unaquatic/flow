package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// The environment variables of flow's own, which EnvVars lists. The API keys
// of the providers are the catalog's to name.
const (
	// EnvDataDir sets the folder where flow keeps its config, sessions and
	// log. Without it, flow uses the .flow folder in the home folder.
	EnvDataDir = "FLOW_HOME_DIR"
	// EnvDebug turns debug mode on or off, whatever the config file says.
	EnvDebug = "DEBUG"
	// EnvSnapshotDelay makes each workspace snapshot take that much longer,
	// a duration such as 2s, so that the row showing it being indexed stays
	// on screen long enough to look at.
	EnvSnapshotDelay = "FLOW_SNAPSHOT_DELAY"
	// EnvDisableTerminalTitle stops the terminal UI from changing the
	// terminal title.
	EnvDisableTerminalTitle = "FLOW_DISABLE_TERMINAL_TITLE"
	// EnvWidthProbe makes the terminal UI measure how wide the terminal
	// draws characters when it starts.
	EnvWidthProbe = "WIDTH_PROBE"
	// EnvServerPassword makes flow serve ask every request for this
	// password, by HTTP basic authentication.
	EnvServerPassword = "FLOW_SERVER_PASSWORD"
	// EnvServerUsername sets the user name that goes with
	// EnvServerPassword. Without it, the user name is flow.
	EnvServerUsername = "FLOW_SERVER_USERNAME"
	// EnvDisableAutoUpdate stops the terminal UI from checking for a newer
	// release of flow, and from installing it, as the config file's
	// auto_update does off, whatever the file says. flow update still does
	// both on request.
	EnvDisableAutoUpdate = "FLOW_DISABLE_AUTOUPDATE"
	// EnvManagedBy names the package manager that installed flow, npm or
	// pnpm, which flow updates itself with. The launcher of flow's npm
	// package sets it.
	EnvManagedBy = "FLOW_MANAGED_BY"
	// EnvClaudePath sets the claude command, Claude Code's CLI, that the
	// claude-agent-sdk provider runs. Without it, flow looks for claude on
	// the PATH and where Claude Code's installers put it.
	EnvClaudePath = "FLOW_CLAUDE_PATH"
)

// An EnvVar is an environment variable that flow reads.
type EnvVar struct {
	// Name is the variable's name, such as FLOW_HOME_DIR.
	Name string
	// Usage describes what the variable sets.
	Usage string
}

// EnvVars returns flow's own environment variables, as help lists them. The
// slice is new at each call.
func EnvVars() []EnvVar {
	return []EnvVar{
		{Name: EnvDataDir, Usage: "Folder for the config, sessions and log"},
		{Name: EnvDebug, Usage: "Turn debug mode on or off"},
		{Name: EnvSnapshotDelay, Usage: "Slow each snapshot by a duration, such as 2s, to preview indexing"},
		{Name: EnvDisableTerminalTitle, Usage: "Stop changing the terminal title"},
		{Name: EnvWidthProbe, Usage: "Measure character widths at startup"},
		{Name: EnvServerPassword, Usage: "Password for HTTP basic authentication"},
		{Name: EnvServerUsername, Usage: "User name that goes with the server password (default flow)"},
		{Name: EnvDisableAutoUpdate, Usage: "Stop checking for and installing updates in the background"},
		{Name: EnvManagedBy, Usage: "Package manager that installed flow, npm or pnpm (set by its npm launcher)"},
		{Name: EnvClaudePath, Usage: "Path of the claude command that the claude-agent-sdk provider runs"},
	}
}

// ManagedBy returns the package manager that EnvManagedBy names, or "" when
// it is unset.
func ManagedBy() string { return os.Getenv(EnvManagedBy) }

// AutoUpdateDisabled reports whether EnvDisableAutoUpdate turns off the
// background check for updates.
func AutoUpdateDisabled() bool { return envFlag(EnvDisableAutoUpdate) }

// ServerCredentials returns the user name and password that EnvServerUsername
// and EnvServerPassword set for flow serve, each empty when unset.
func ServerCredentials() (username, password string) {
	return os.Getenv(EnvServerUsername), os.Getenv(EnvServerPassword)
}

// TerminalTitleDisabled reports whether EnvDisableTerminalTitle turns off
// terminal title updates.
func TerminalTitleDisabled() bool { return envFlag(EnvDisableTerminalTitle) }

// WidthProbe reports whether EnvWidthProbe asks for the startup width probe.
func WidthProbe() bool { return envFlag(EnvWidthProbe) }

// SnapshotDelay returns the time EnvSnapshotDelay adds to each snapshot. It
// returns zero when the variable is empty or unset, and zero with an error
// when it does not hold a duration of zero or more, such as 500ms or 2s.
func SnapshotDelay() (time.Duration, error) {
	v := os.Getenv(EnvSnapshotDelay)
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", EnvSnapshotDelay, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("%s: negative duration: %s", EnvSnapshotDelay, v)
	}
	return d, nil
}

// envFlag reports whether the environment variable name is on: set to
// anything but empty, 0 or false.
func envFlag(name string) bool {
	switch strings.ToLower(os.Getenv(name)) {
	case "", "0", "false":
		return false
	}
	return true
}
