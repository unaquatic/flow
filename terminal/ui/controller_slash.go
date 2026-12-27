package ui

import (
	"iter"
	"slices"
	"strings"
	"unicode"

	"github.com/unaquatic/fluid/widget"
)

// Command is a slash command's name, without its slash, such as "status".
type Command string

// The slash commands.
const (
	CommandResume   Command = "resume"
	CommandNew      Command = "new"
	CommandCompact  Command = "compact"
	CommandModel    Command = "model"
	CommandStatus   Command = "status"
	CommandUsage    Command = "usage"
	CommandUndo     Command = "undo"
	CommandRedo     Command = "redo"
	CommandContinue Command = "continue"
	CommandCheckout Command = "checkout"
	CommandCopy     Command = "copy"
	CommandExport   Command = "export"
	CommandConfig   Command = "config"
	CommandLogin    Command = "login"
	CommandHelp     Command = "help"
	CommandQuit     Command = "quit"
)

// commandPrefix starts every slash command.
const commandPrefix = "/"

// String returns c as the user types it, such as "/status".
func (c Command) String() string {
	return commandPrefix + string(c)
}

// CutCommand returns text without the slash that starts a command, and
// reports whether text starts with one.
func CutCommand(text string) (string, bool) {
	return strings.CutPrefix(text, commandPrefix)
}

// SlashCommand is a slash command: its entry in the menu and what it does.
type SlashCommand struct {
	// Name is the command.
	Name Command
	// Aliases are other names that run the command when typed and find it
	// in the menu, such as "history" for /resume. Desc contains each.
	Aliases []Command
	// Desc is the description shown beside the command.
	Desc string
	// Hint is shown in grey right after the command's name in the menu,
	// such as "[skill]" for a command an extension adds for each skill.
	Hint string
	// Debug keeps the command out of the menu and /help unless debug is on
	// in /config. Typed in full, it runs either way.
	Debug bool
	// Run performs the command. The input is cleared before it runs.
	Run func(s *Service) []UIEvent
	// RunArgs, when set, performs the command typed with text after its
	// name, as in "/review main.go", given that text. Without it, such a
	// prompt is sent as it was typed.
	RunArgs func(s *Service, args string) []UIEvent
}

// Names yields the command's name and then its aliases.
func (c SlashCommand) Names() iter.Seq[Command] {
	return func(yield func(Command) bool) {
		if !yield(c.Name) {
			return
		}
		for _, alias := range c.Aliases {
			if !yield(alias) {
				return
			}
		}
	}
}

// SlashCommandGroups are the slash commands in groups, in the order the menu
// lists them: the session and its model, moves through its history, what
// takes the chat out of flow, and the app.
var SlashCommandGroups = [][]SlashCommand{
	{
		{Name: CommandResume, Aliases: []Command{"session", "history"},
			Desc: "Resume a session from history", Run: (*Service).HandleSessionList},
		{Name: CommandNew, Aliases: []Command{"clear"},
			Desc: "Clear the chat and start over", Run: (*Service).ClearMessages},
		{Name: CommandCompact, Desc: "Drop tool calls, keep the chat", Run: (*Service).HandleCompact},
		{Name: CommandModel, Desc: "Switch the model and effort", Run: (*Service).ShowModelMenu},
		{Name: CommandStatus, Aliases: []Command{"info"},
			Desc: "Show the version and session info", Run: (*Service).ShowInfo},
		{Name: CommandUsage, Desc: "Show subscription limits", Run: (*Service).RequestUsage},
	},
	{
		{Name: CommandUndo, Desc: "Move the workspace back one turn", Run: (*Service).HandleUndo},
		{Name: CommandRedo, Desc: "Move the workspace forward one turn", Run: (*Service).HandleRedo},
		{Name: CommandContinue, Desc: "Continue from where the chat ends", Run: (*Service).HandleContinue},
		{Name: CommandCheckout, Aliases: []Command{"tree"},
			Desc: "Check out a point in the session tree", Run: (*Service).ShowTree},
	},
	{
		{Name: CommandCopy, Desc: "Copy the last reply", Run: (*Service).HandleCopy},
		{Name: CommandExport, Desc: "Save the chat as Markdown", Run: (*Service).HandleExport},
	},
	{
		{Name: CommandConfig, Aliases: []Command{"settings"},
			Desc: "Change the settings", Run: (*Service).ShowSettingsMenu},
		{Name: CommandLogin, Aliases: []Command{"auth"},
			Desc: "Authenticate with a provider account", Run: (*Service).ShowLoginMenu},
		{Name: CommandHelp, Desc: "List commands and keys", Run: (*Service).ShowHelp},
		{Name: CommandQuit, Aliases: []Command{"exit"}, Desc: "Exit", Run: (*Service).Quit},
	},
}

// SlashCommands are the UI's own slash commands, in the order the menu offers
// them. They are joined in init, since /help, one of them, lists them.
var SlashCommands []SlashCommand

func init() {
	SlashCommands = slices.Concat(SlashCommandGroups...)
}

// CommandsWith returns the slash commands of a UI that runs with exts, in the
// order the menu offers them: SlashCommands, with the commands of each
// CommandExtension among exts, in order, before /quit, which ends the menu.
// An extension's command whose name or one of whose aliases a command before
// it already takes is left out, so that no extension, a skill's command
// among them, shadows one of the UI's own commands or another's.
func CommandsWith(exts []Extension) []SlashCommand {
	var added []SlashCommand
	taken := func(c SlashCommand) bool {
		for name := range c.Names() {
			if _, ok := LookupCommand(SlashCommands, name); ok {
				return true
			}
			if _, ok := LookupCommand(added, name); ok {
				return true
			}
		}
		return false
	}
	for _, e := range exts {
		if c, ok := e.(CommandExtension); ok {
			for _, cmd := range c.SlashCommands() {
				if !taken(cmd) {
					added = append(added, cmd)
				}
			}
		}
	}
	if len(added) == 0 {
		return SlashCommands
	}
	quit := slices.IndexFunc(SlashCommands, func(c SlashCommand) bool { return c.Name == CommandQuit })
	return slices.Concat(SlashCommands[:quit], added, SlashCommands[quit:])
}

// LookupCommand returns the slash command among cmds named c, by its name or
// by one of its aliases.
func LookupCommand(cmds []SlashCommand, c Command) (SlashCommand, bool) {
	for _, sc := range cmds {
		for name := range sc.Names() {
			if name == c {
				return sc, true
			}
		}
	}
	return SlashCommand{}, false
}

// HandleSlashSelect runs the command chosen from the menu, as if it had been
// typed.
func (s *Service) HandleSlashSelect(cmd Command) []UIEvent {
	return slices.Concat(s.ClearInput(), s.HideSlashMenu(), s.HandleSubmit(cmd.String()))
}

// ShownCommands returns the commands the menu and /help offer, in order:
// CommandList, without the Debug commands unless debug is on.
func (s *Service) ShownCommands() []SlashCommand {
	cmds := s.CommandList()
	if s.state.Debug {
		return cmds
	}
	return slices.DeleteFunc(slices.Clone(cmds), func(c SlashCommand) bool { return c.Debug })
}

// SlashMenuItems returns the shown commands, as ShownCommands gives them,
// that match query, the text typed after the slash, best first as
// MatchSlashCommands ranks them. Each item's value is its Command. An empty
// query lists every one, group after group, with no blank row between them.
// A command found by an alias shows as it always does: its description
// holds the alias. Whitespace that ends the query is left out, as Tab leaves
// a space after the command it completes; a query with whitespace before
// its end matches nothing, since what follows a command is what it is
// given, as in "/skill:review main.go".
func (s *Service) SlashMenuItems(query string) []widget.SelectItem {
	query = strings.TrimRightFunc(query, unicode.IsSpace)
	if strings.ContainsFunc(query, unicode.IsSpace) {
		return nil
	}
	cmds := s.ShownCommands()
	if query != "" {
		cmds = MatchSlashCommands(cmds, query)
	}
	items := make([]widget.SelectItem, len(cmds))
	for i, cmd := range cmds {
		items[i] = cmd.Item()
	}
	return items
}

// MatchSlashCommands returns the slash commands among cmds that query matches
// by name or by alias, best first as [RankByName] ranks them. A command is
// ranked by its best match; on a tie a match by name comes before one by
// alias, and then the command's place in cmds decides, so that "/s" offers
// /status ahead of /resume, which "session" names.
func MatchSlashCommands(cmds []SlashCommand, query string) []SlashCommand {
	type named struct {
		cmd  SlashCommand
		name Command
	}
	all := make([]named, 0, len(cmds))
	for _, cmd := range cmds {
		all = append(all, named{cmd, cmd.Name})
	}
	for _, cmd := range cmds {
		for _, alias := range cmd.Aliases {
			all = append(all, named{cmd, alias})
		}
	}
	var out []SlashCommand
	for _, n := range RankByName(query, all, func(n named) string { return string(n.name) }) {
		if !slices.ContainsFunc(out, func(c SlashCommand) bool { return c.Name == n.cmd.Name }) {
			out = append(out, n.cmd)
		}
	}
	return out
}

// Item returns c as a row of the slash menu, named as the user types it,
// such as "/status", with its Hint after the name.
func (c SlashCommand) Item() widget.SelectItem {
	return widget.SelectItem{Name: c.Name.String(), Hint: c.Hint, Description: c.Desc, Value: c.Name}
}

// ShowSlashMenu offers the commands matching query, or hides the menu when
// none do.
func (s *Service) ShowSlashMenu(query string) []UIEvent {
	opts := s.SlashMenuItems(query)
	if len(opts) == 0 {
		return s.HideSlashMenu()
	}
	s.state.SlashMenuVisible = true
	return []UIEvent{EventSlashMenuShow{Items: opts}}
}

// HideSlashMenu dismisses the command menu.
func (s *Service) HideSlashMenu() []UIEvent {
	s.state.SlashMenuVisible = false
	return []UIEvent{EventSlashMenuHide{}}
}

// UpdateSlashMenu opens or closes the command menu as the input gains
// or loses its leading slash.
func (s *Service) UpdateSlashMenu(text string) []UIEvent {
	query, ok := CutCommand(text)
	if !ok {
		return s.HideSlashMenu()
	}
	return s.ShowSlashMenu(query)
}
