package app

import (
	"context"
	"slices"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/extension"
)

// hookAnswer asks the extension.AnswerHook of each of the app's extensions,
// in order, for a part to add to answer, the stored reply that ended a run
// of model variant v, while the run in ctx still holds the session. It
// stores each part as a fork of message.TypeAddition below the answer, also
// when ctx has ended since the hook returned it, and then publishes it as a
// part of the answer. A hook that fails, or whose part cannot be stored, is
// logged and published as EventExtensionFailed, and leaves the run as it is.
// Once ctx ends, no other hook is asked. An answer without text asks none.
//
// What a hook asks a model is stored apart from the part it adds, as reply
// stores it, under the hook's name as its type, and sent again after a
// transient error as retry says.
func (s Session) hookAnswer(ctx context.Context, answer message.Content, v agent.Variant, retry agent.Policy) {
	a := extension.Answer{SessionID: s.id, MessageID: answer.ID, Text: message.PartsText(answer.Parts), Model: v.String()}
	if a.Text == "" {
		return
	}
	for hook := range extension.Hooks[extension.AnswerHook](s.app.extensions) {
		if ctx.Err() != nil {
			return
		}
		a.Reply = s.reply(message.Type(hook.Name()), a.Model, a.Text, retry)
		part, err := hook.OnAnswer(ctx, a)
		if err != nil && ctx.Err() != nil {
			return
		}
		if err == nil && part == nil {
			continue
		}
		if err == nil {
			err = s.app.sessions.AppendFork(context.WithoutCancel(ctx), s.id, answer.ID, &message.Content{
				ID: message.NewID(), Role: message.RoleAgent, Parts: []message.ContentPart{part}, Type: message.TypeAddition,
			})
		}
		if err != nil {
			s.Logger().Warn("add to the answer", "extension", hook.Name(), "message", answer.ID, "err", err)
			s.publish(EventExtensionFailed{EventBase: s.eventBase(), MessageID: answer.ID, Extension: hook.Name(), Error: ErrorOf(err)})
			continue
		}
		change := PartChange{EventBase: s.eventBase(), MessageID: answer.ID, Part: part}
		s.publish(EventPartStarted{change})
		s.publish(EventPartEnded{change})
	}
}

// withAdditions returns msgs, messages of the session, each with the parts
// that its forks of message.TypeAddition hold after its own, in the order
// they were stored. It changes no part list that msgs share.
func (s Session) withAdditions(msgs []message.Content) ([]message.Content, error) {
	if len(msgs) == 0 {
		return msgs, nil
	}
	added, err := s.app.sessions.ForkMessagesOf(s.ctx, s.id, message.TypeAddition)
	if err != nil || len(added) == 0 {
		return msgs, err
	}
	at := make(map[message.ID]int, len(msgs))
	for i, m := range msgs {
		at[m.ID] = i
	}
	out := slices.Clone(msgs)
	for _, m := range added {
		if m.ParentID == nil {
			continue
		}
		if i, ok := at[*m.ParentID]; ok {
			out[i].Parts = slices.Concat(out[i].Parts, m.Parts)
		}
	}
	return out, nil
}
