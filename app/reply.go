package app

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension"
)

// reply returns the extension.Reply that asks a model, afresh, about text,
// for a hook whose requests are stored as type typ: its request is
// ReplyRequest's messages, as they are stored, with the tools their tool
// set leaves, which are none, and none of the session's conversation, under
// the session's cache key. It goes to model variant fallback when the hook
// names none, and again after a transient error, as retry says.
//
// Every request is kept, so that what the session sent to a model can be
// read back: the request is stored before it is sent, as a root of its own,
// linked to no message of the conversation nor to any other request, and
// the reply below it once it has come, with the usage the provider
// reported. A request that failed, or was stopped, is one with no reply
// below it. Neither is stored in ctx, so that a stop leaves no gap. A
// request that cannot be stored is not sent, as a prompt is not, and a reply
// that cannot be is logged.
func (s Session) reply(typ message.Type, fallback, text string, retry agent.Policy) extension.Reply {
	return func(ctx context.Context, model, system string) (*agent.Response, error) {
		v, err := s.app.Models().Resolve(cmp.Or(model, fallback))
		if err != nil {
			return nil, err
		}
		log := s.Logger().With("type", typ, "provider", v.Provider, "model", v.Ref())
		request := ReplyRequest(typ, system, text, v)
		storeCtx := context.WithoutCancel(ctx)
		if err := s.app.sessions.AppendFork(storeCtx, s.id, "", request...); err != nil {
			return nil, fmt.Errorf("request not sent, as it could not be stored: %w", err)
		}

		var msgs []agent.Message
		for _, m := range request {
			msgs = append(msgs, agent.Message{Role: m.Role, Content: m.Parts})
		}
		tools, _ := agent.ToolsIn(msgs)
		resp, err := agent.Retry(ctx, retry, func() (*agent.Response, error) {
			return s.app.providers.Generate(ctx, v, agent.Request{Messages: msgs, Tools: tools, CacheKey: string(s.id), Once: true})
		}, func(attempt int, delay time.Duration, err error) {
			log.Warn("request retrying", "attempt", attempt, "delay", delay, "err", err)
		})
		if err != nil {
			return nil, err
		}

		reply := &message.Content{ID: message.NewID(), Role: message.RoleAgent, Parts: slices.Clone(resp.Message.Content), Provider: v.Provider, Model: v.Ref(), Type: typ}
		if u := message.Usage(resp.Usage); !u.IsZero() {
			reply.Parts = append(reply.Parts, message.UsagePart{ID: message.NewPartID(), Usage: u})
		}
		if err := s.app.sessions.AppendFork(storeCtx, s.id, request[len(request)-1].ID, reply); err != nil {
			log.Warn("store the reply", "err", err)
		}
		return resp, nil
	}
}

// ReplyRequest returns the messages of a request that an extension.Reply
// sends, of type typ, as the session stores them, in the form the
// conversation stores its own: a system message of system, in an
// InstructionsTag section, as SystemInstruction writes the configuration's
// instructions, and of an empty message.ToolSetPart, which leaves the model
// no tools; and a user message of text, of model variant v, as a prompt
// names the variant it was sent to. A blank system leaves the system message
// the tool set alone.
func ReplyRequest(typ message.Type, system, text string, v agent.Variant) []*message.Content {
	var sys []message.ContentPart
	if section := Section(InstructionsTag, system); section != "" {
		sys = append(sys, message.TextPart{ID: message.NewPartID(), Text: section})
	}
	sys = append(sys, toolSetPart([]agent.ToolDefinition{}))
	user := []message.ContentPart{message.TextPart{ID: message.NewPartID(), Text: text}}
	return []*message.Content{
		{ID: message.NewID(), Role: message.RoleSystem, Parts: sys, Type: typ},
		{ID: message.NewID(), Role: message.RoleUser, Parts: user, Provider: v.Provider, Model: v.Ref(), Type: typ},
	}
}

// retryPolicy returns how cfg has requests that fail with a transient error
// sent again.
func retryPolicy(cfg *config.Config) agent.Policy {
	return agent.Policy{MaxAttempts: cfg.Agent.RetryMaxAttempts, Delay: cfg.Agent.RetryDelay.Duration}
}

// sendOnce is the policy of a request that is not sent again when it fails,
// such as a titling's, which the next prompt makes afresh.
var sendOnce = agent.Policy{MaxAttempts: 1}
