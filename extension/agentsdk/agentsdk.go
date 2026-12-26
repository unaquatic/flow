// Package agentsdk is the extension that gives flow the provider
// claude-agent-sdk. It runs SourceProvider's models through the claude
// command, as the Agent SDK does, so requests use claude's own login
// instead of an API key of flow's own. It plugs into flow at one of the
// points package extension describes:
//
//   - Behaviour: it adds the provider to the catalog, with the models of the
//     catalog's provider SourceProvider, through extension.CatalogHook, and
//     makes it through extension.DialHook. The provider reports subscription
//     usage for claude's login, as agent.UsageProvider says.
//
// The command runs as the SDK runs it: one process for each conversation,
// which reads the turns of the conversation on its standard input and
// writes the events of the model's responses, the Messages API's own, on its
// standard output, as lines of JSON. Its own tools are turned off: flow's
// tools are offered to the model as those of an MCP server of the SDK's,
// named ServerName, whose calls come back on the same pipes. flow runs each
// call itself, as it runs the calls of any provider, and the call is
// answered when the next request of the conversation sends its result.
//
// A request whose history does not go on from what a process of its
// conversation holds, as after an undo, a branch, a change of the system
// prompt or the tools, or a restart of flow, starts a new process, which
// resumes the history from a transcript. After an undo or a branch the
// transcript is claude's own of the history kept, so that the API reads it
// from its prompt cache, as Sessions describes. The transcripts are in
// claude's configuration directory while the app runs, and removed as it
// closes, through extension.CloseHook.
package agentsdk

import (
	"context"
	"os"
	"strings"
	"sync"

	"github.com/unaquatic/catalog/gateway"
	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/extension"
)

// Name names the extension.
const Name = "agent_sdk"

// ProviderID is the catalog ID of the provider the extension makes.
const ProviderID agent.ProviderID = "claude-agent-sdk"

// Format is the request format of the provider's endpoint, which no API
// speaks: the stream-json of the claude command.
const Format gateway.Format = "claude-agent-sdk"

// SourceProvider is the catalog provider whose models the provider offers.
const SourceProvider gateway.ProviderID = "anthropic"

// Command is the command of the provider's endpoint, as its API.
const Command = "claude"

// DocURL documents the Claude Agent SDK.
const DocURL = "https://platform.claude.com/docs/en/agent-sdk/overview"

// ServerName names the MCP server that offers flow's tools to the model.
const ServerName = "flow"

// ToolPrefix is what the CLI puts before the name of each tool of
// ServerName, as the model knows it.
const ToolPrefix = "mcp__" + ServerName + "__"

// ToolName returns flow's name of the tool that the model knows as name:
// name without ToolPrefix.
func ToolName(name string) string { return strings.TrimPrefix(name, ToolPrefix) }

// ModelToolName returns the name the model knows flow's tool name by.
func ModelToolName(name string) string { return ToolPrefix + name }

// Extension adds the provider to the catalog and makes it. It implements
// extension.CatalogHook, extension.DialHook and extension.CloseHook.
type Extension struct {
	// Sessions runs the conversations of the provider's requests.
	Sessions *Sessions

	mu sync.Mutex
	// base is the catalog Catalog was last given, and out what it made of
	// it.
	base, out *gateway.Catalog
}

var (
	_ extension.CatalogHook = (*Extension)(nil)
	_ extension.DialHook    = (*Extension)(nil)
	_ extension.CloseHook   = (*Extension)(nil)
)

// New returns the extension, running the processes of its conversations as
// opts says.
func New(opts Options) *Extension {
	return &Extension{Sessions: NewSessions(opts)}
}

// Load loads the extension, whose processes run in the app's working
// directory.
func Load(_ context.Context, host extension.Host) (extension.Extension, error) {
	return New(Options{Dir: host.WorkingDir}), nil
}

// Name returns Name.
func (e *Extension) Name() string { return Name }

// Catalog returns c with the provider added, as WithProvider adds it,
// returning what it made of c before when c is the catalog it was last
// given.
func (e *Extension) Catalog(c *gateway.Catalog) *gateway.Catalog {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c != e.base || e.out == nil {
		e.base, e.out = c, WithProvider(c)
	}
	return e.out
}

// Dial returns the provider of endpoint ep for provider t, and reports
// whether ep is one of Format. az is not used: the claude command
// authorizes its own requests with its own login.
func (e *Extension) Dial(t agent.ProviderID, ep gateway.Endpoint, _ agent.Authorizer) (agent.Provider, bool) {
	if ep.Format != Format {
		return nil, false
	}
	return &Provider{ID: t, Sessions: e.Sessions}, true
}

// Close stops the processes of the conversations and removes their
// transcripts.
func (e *Extension) Close() { e.Sessions.Close() }

// Provider is the provider whose models run through the CLI. It
// implements agent.AmbientProvider: the CLI's own login authorizes it, and
// agent.UsageProvider, which reports that login's subscription usage.
type Provider struct {
	// ID is the provider's catalog ID.
	ID agent.ProviderID
	// Sessions runs the conversations of its requests.
	Sessions *Sessions
}

var _ agent.AmbientProvider = (*Provider)(nil)

// Name returns the provider's catalog ID.
func (p *Provider) Name() string { return string(p.ID) }

// Model returns the model of ID name, which the CLI takes as its --model.
func (p *Provider) Model(name string) agent.Model {
	return &Model{Provider: p, ID: name}
}

// AmbientCredentials reports whether the claude command is installed,
// whose login, or the API key of its environment, authorizes the requests.
func (p *Provider) AmbientCredentials() bool {
	_, err := p.Sessions.Options.CLI()
	return err == nil
}

// Model is one model of a Provider.
type Model struct {
	// Provider is the model's provider.
	Provider *Provider
	// ID is the model's ID, as the CLI takes it.
	ID string
}

// Stream sends req to the model through a process of its conversation, as
// Sessions.Stream does.
func (m *Model) Stream(ctx context.Context, req agent.Request) (agent.StreamResponse, error) {
	return m.Provider.Sessions.Stream(ctx, NewRequest(m.Provider.Name(), m.ID, req))
}

// homeDir returns the user's home directory, or "" when it is not known.
func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}
