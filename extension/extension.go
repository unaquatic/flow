// Package extension defines how a feature extends flow without the rest of
// flow naming it. An extension is loaded into the app as it starts, and plugs
// in at three points:
//
//   - Content: the parts it adds to messages, which its package registers
//     with message.RegisterPart, and marks as message.Metadata when no
//     provider is to see them.
//   - Behaviour: the hooks below: DialHook and LoginHook, whose providers
//     and logins the app runs the model and authorizes its requests with,
//     CatalogHook, whose providers the app adds to the catalog,
//     ToolHook, whose tools the app offers the model from the start,
//     SystemHook, whose sections the system prompt of a new session holds,
//     ExpandHook, whose text takes the place of a prompt's, and the
//     hooks the app calls as a session runs, is titled, and moves through
//     its history, and CloseHook, which it calls as it closes.
//   - Terminal UI: the views that show its parts, which terminal/ui.Extension
//     describes.
//
// It keeps its settings in its own entry of the config file's extensions
// section, which it reads with config.Config.Extension, and its data in its
// own tables of the app's database, which it creates and upgrades with
// database.Migrate, under its name.
//
// An extension implements Extension and any of the hook interfaces, which
// the app finds by type assertion, as net/http finds an http.Flusher. The app
// calls the hooks of its extensions in the order it loaded them. Each hook
// that follows an event is given a struct that describes the event, such as
// Prompt or agent.Turn, so that the app can tell hooks more by adding fields,
// and a new hook is a new interface: neither changes the extensions written
// before.
//
// This package imports package agent, whose turns and tools its hooks share
// with the agent loop, and nothing of the app, so that an extension does not
// either, and the app's own tests can load one. Package agent imports no
// extension, not even this package.
package extension

import (
	"context"
	"database/sql"
	"errors"
	"iter"

	"github.com/unaquatic/catalog/gateway"
	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/database"
)

// Extension is a feature loaded into the app.
type Extension interface {
	// Name identifies the extension, as in logs, and the migrations of its
	// tables in the database, so it is snake_case.
	Name() string
}

// Host is what the app gives an extension as it loads it.
type Host struct {
	// DB is the app's database, which the extension may keep its own tables
	// in, created and upgraded with database.Migrate under its name. The app
	// closes it once its operations end.
	DB *sql.DB
	// Project identifies the working directory's project in DB.
	Project database.ProjectID
	// WorkingDir is the working directory, which is the project's worktree.
	WorkingDir string
	// DataDir is the data directory, which holds the config file, the
	// database, and the log.
	DataDir string
	// Config is the configuration as the app read it as it started. An
	// extension reads its own settings with Config.Extension.
	Config *config.Config
}

// Load starts an extension for the app that host describes. ctx is the
// context the app was created with. An error keeps the app from starting.
type Load func(ctx context.Context, host Host) (Extension, error)

// Prompt is a prompt being sent, before it is stored.
type Prompt struct {
	// SessionID is the session the prompt is sent to.
	SessionID message.SessionID
	// MessageID identifies the prompt.
	MessageID message.ID
	// Text is what the prompt says.
	Text string
	// Model is the model variant the prompt is sent to, in
	// "provider/model:option:effort" form.
	Model string
}

// Move is a move through a session's history.
type Move struct {
	// SessionID is the session that moves.
	SessionID message.SessionID
	// Branch is the branch the session moves onto, from its root to a leaf.
	// Right after Head it also holds the message of message.TypeWorkspace
	// that Leave stored as the session last left that point, unless the
	// prompt that follows Head was stored since, and so recorded the
	// workspace later.
	Branch []message.Content
	// Head is the message of Branch the session's transcript ends at after
	// the move, or empty when it then shows none.
	Head message.ID
	// LeftBranch and LeftHead are the branch and the point of it that the
	// session leaves, as Branch and Head are those it moves to.
	LeftBranch []message.Content
	LeftHead   message.ID
	// Leave stores part, which holds the workspace as the session leaves
	// it, as a message of message.TypeWorkspace below LeftHead, for a later
	// move back there to find in its Branch. A hook calls it before it
	// changes anything, and fails the move when it fails.
	Leave func(part message.ContentPart) error
}

// MoveResult is what a MoveHook changed to follow a move.
type MoveResult struct {
	// Files are the files the hook changed.
	Files []FileDiff
	// Checkout names what the hook checked out to follow the move, such as
	// the hash of a workspace snapshot, or is empty when it checked out
	// nothing.
	Checkout string
}

// System is the system prompt of a new session, as the app writes it, before
// it is stored.
type System struct {
	// SessionID is the session the system prompt opens.
	SessionID message.SessionID
	// Tools are the definitions of the tools the session opens with, which
	// the system message holds after its text.
	Tools []agent.ToolDefinition
}

// SystemHook adds a section to the system prompt of each new session: after
// its files of instructions, such as AGENTS.md, and before the
// configuration's agent.instructions, as app.SystemInstruction joins them.
// The app asks the extensions that implement it, in the order it loaded
// them, as it stores the session's system message with the session's first
// prompt. A session keeps the system prompt it opened with, so what a hook
// adds later reaches the sessions opened after it.
type SystemHook interface {
	Extension
	// SystemPrompt returns the section the extension adds to the system
	// prompt s, or "" for none. ctx is the session's.
	SystemPrompt(ctx context.Context, s System) string
}

// ExpandHook expands a prompt's text into the text it stands for, as a
// command the text holds asks, such as "/skill:review main.go" into the
// skill's instructions. As a prompt is sent, before its text becomes its
// text part, the app asks the extensions that implement it, in the order it
// loaded them, and the text of the first that expands it takes the place of
// what was typed, which is stored nowhere: the prompt is stored, shown, and
// sent as the expanded text, and each PromptHook is told it.
type ExpandHook interface {
	Extension
	// ExpandPrompt returns the text that takes the place of p's, and
	// reports whether the extension expands it. ctx is the session's.
	ExpandPrompt(ctx context.Context, p Prompt) (string, bool)
}

// PromptHook adds parts to each prompt, after its text, before the prompt is
// stored and the run that answers it starts. The app asks it too for each
// compaction, a user message that app.Session.Compact stores as a prompt is
// stored, which no run answers: its Prompt has neither Text nor Model.
type PromptHook interface {
	Extension
	// OnPrompt adds parts to prompt p through sink. ctx is the session's,
	// which stopping the run does not end.
	OnPrompt(ctx context.Context, p Prompt, sink agent.PartSink)
}

// TurnHook adds parts to each agent message as its turn ends, however it
// ends, before the message is stored, as agent.TurnHook describes. The app
// gives the agent of every run the extensions that implement it.
type TurnHook interface {
	Extension
	agent.TurnHook
}

// Answer is the final answer of a run: the reply of the turn that ended it
// without tool calls, once it is stored.
type Answer struct {
	// SessionID is the session of the run.
	SessionID message.SessionID
	// MessageID identifies the answer.
	MessageID message.ID
	// Text is what the answer says, as message.PartsText joins its text
	// parts. It is never empty.
	Text string
	// Model is the model variant that wrote the answer, in
	// "provider/model:option:effort" form.
	Model string
	// Reply asks a model about Text, for the hook to make its part of. It
	// sends a request that fails with a transient error again, as often as
	// the configuration has a run do.
	Reply Reply
}

// AnswerHook adds to the final answer of each run, such as its text
// transformed by a model. The app asks the extensions that implement it, in
// the order it loaded them, once the answer and what each TurnHook added to
// it are stored, before the run ends, so a hook may take its time without
// putting the answer at risk. A run that fails or is stopped before its
// answer is whole, and an answer without text, ask none.
type AnswerHook interface {
	Extension
	// OnAnswer returns the part to add to answer a, of a type registered
	// with message.RegisterPart and with an ID from message.NewPartID, or
	// nil for none. The app stores it in a fork of its own below the
	// answer, of message.TypeAddition, and shows it after the answer's
	// parts; no model is sent it. ctx is the run's, and ends when the run is
	// stopped. An error fails the hook alone: the app logs it and tells its
	// clients of it under the answer, unless the run was stopped.
	OnAnswer(ctx context.Context, a Answer) (message.ContentPart, error)
}

// MoveHook follows every move through a session's history: an undo, a redo,
// a checkout, a branch switch, and a navigation.
type MoveHook interface {
	Extension
	// OnMove brings what the extension keeps in step with the session to
	// where it stood after m.Head, or before the first message of m.Branch
	// when m.Head is empty, and reports what it changed. What it finds
	// changed since the messages at m.LeftHead recorded it, it hands to
	// m.Leave first, so that no move loses it. It runs before the
	// session records the move, and an error cancels the move.
	OnMove(ctx context.Context, m Move) (MoveResult, error)
}

// ToolHook adds tools that the model may call in every session. The app asks
// for them once, as it starts, after it loads every extension. It registers
// them in the order it loaded the extensions, so that a tool replaces one of
// the same name that an extension loaded before added.
type ToolHook interface {
	Extension
	// Tools returns the tools the extension adds.
	Tools() []agent.Tool
}

// DialHook speaks request formats of the catalog's endpoints: it makes the
// provider that sends a provider's requests to an endpoint. The app asks
// the extensions in the order it loaded them, and the first that speaks an
// endpoint makes its provider, so an extension can take the endpoints of a
// format that one loaded after it also speaks.
type DialHook interface {
	Extension
	// Dial returns the provider that sends provider t's requests to
	// endpoint ep, whose base URL is set, authorized by az, and reports
	// whether the extension speaks ep's request format and authentication,
	// as agent.Dialer does.
	Dial(t agent.ProviderID, ep gateway.Endpoint, az agent.Authorizer) (agent.Provider, bool)
}

// CatalogHook adds providers, and their models, to the catalog: those of an
// extension that makes providers the catalog does not list, such as one
// that runs a local program rather than calling an API, whose DialHook then
// speaks their endpoints. The app applies the hooks of its extensions, in
// the order it loaded them, over the catalog with the models file merged
// into it, whenever it reads the catalog.
type CatalogHook interface {
	Extension
	// Catalog returns c with the extension's providers added. It must not
	// change c, and may return it. It runs on every read of the catalog,
	// so for the same c it should return what it made of c before.
	Catalog(c *gateway.Catalog) *gateway.Catalog
}

// LoginHook adds the login flows of the providers whose accounts the
// extension can log in to. The app asks for them once, as it starts, after
// it loads every extension, in the order it loaded them, so that a flow
// replaces one for the same provider that an extension loaded before added.
type LoginHook interface {
	Extension
	// LoginFlows returns the login flow of each provider the extension
	// logs in to.
	LoginFlows() map[agent.ProviderID]agent.LoginFlow
}

// Reply asks a model, afresh, about the text its hook is given: the
// session's prompts, for a Titling, or the answer, for an Answer. It sends a
// system message of system, in an instructions section, as the
// conversation's system message holds the configured instructions, and of an
// empty tool set, and one user message of the text, with none of the
// session's conversation and no tools, to model, a variant in
// "provider/model:option:effort" form, or, when model is empty, to the model
// the prompt was sent to or that wrote the answer. It returns the whole
// response.
//
// Each request is stored in the session, before it is sent, and the reply
// after it, as a chain of messages of their own, of message.TypeTitling or
// of the extension's name as their type, linked to no message of the
// conversation nor to any other request, which no transcript or later run
// of the session shows. A request that fails stays stored without a reply.
// One that cannot be stored is not sent, and fails; a reply that cannot be
// stored is logged, and still returned.
type Reply func(ctx context.Context, model, system string) (*agent.Response, error)

// Titling is a session to title, as a prompt sent to it has just been
// stored.
type Titling struct {
	// Prompt is the prompt just stored.
	Prompt
	// Prompts are the text of each prompt on the session's branch through
	// Prompt, oldest first, Prompt's last: what the user wrote, with none
	// of the session's replies, tool calls or attachments. Prompts with no
	// text are left out.
	Prompts []string
	// Title is the session's title as the prompt was stored, or empty when
	// it has none, such as when the prompt is its first.
	Title string
	// Reply asks a model to title the session from Prompts, for the hook
	// to write a title with.
	Reply Reply
}

// TitleHook titles sessions as they run. Each time a prompt sent to a
// session is stored, the app asks the extensions that implement it, in the
// order it loaded them, in the background while the run answers the prompt,
// and sets the first title one returns over the session's title. A later
// prompt to the session cancels the ctx of the hook asked for an earlier
// one.
type TitleHook interface {
	Extension
	// Title returns the session's title, which may be t.Title to keep it,
	// or "" to leave it to the next hook. ctx ends when the app closes, or
	// when a later prompt supersedes t.
	Title(ctx context.Context, t Titling) (string, error)
}

// CloseHook ends what an extension keeps while the app runs, such as the
// processes it started and the files they need.
type CloseHook interface {
	Extension
	// Close is called once, as the app closes: after its operations have
	// ended, so that no other hook runs with it or after it, and before
	// Host.DB closes. The app waits for it, so it must not take long.
	Close()
}

// FileDiff is one file that a move changed. It encodes as the JSON of the
// HTTP API's history moves, which report the files a move changed.
type FileDiff struct {
	// File identifies the changed path.
	File string `json:"file"`
	// Additions is the number of added lines.
	Additions int `json:"additions"`
	// Deletions is the number of deleted lines.
	Deletions int `json:"deletions"`
	// Status is one of "added", "deleted", or "modified".
	Status string `json:"status"`
}

// ErrRefused is matched by every Refusal.
var ErrRefused = errors.New("refused by an extension")

// Refusal is an error with which a hook refuses what it was asked, such as a
// move to a point it recorded nothing for, because of what was asked rather
// than a failure. It matches ErrRefused, which the server reports as a bad
// request.
type Refusal string

// Error returns the reason for the refusal.
func (r Refusal) Error() string { return string(r) }

// Is reports whether target is ErrRefused.
func (Refusal) Is(target error) bool { return target == ErrRefused }

// Hooks yields the extensions among exts that implement hook H, in order.
func Hooks[H Extension](exts []Extension) iter.Seq[H] {
	return func(yield func(H) bool) {
		for _, e := range exts {
			if h, ok := e.(H); ok && !yield(h) {
				return
			}
		}
	}
}

// Find returns the first extension among exts of type T, and reports
// whether there is one.
func Find[T Extension](exts []Extension) (T, bool) {
	for h := range Hooks[T](exts) {
		return h, true
	}
	var zero T
	return zero, false
}
