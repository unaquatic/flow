package message

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/unaquatic/catalog/gateway"
)

// Role identifies the sender of a message.
type Role int

const (
	// RoleAgent identifies model output.
	RoleAgent Role = iota
	// RoleUser identifies user input.
	RoleUser
	// RoleSystem identifies system instructions.
	RoleSystem
)

var roleStrings = [...]string{
	RoleAgent:  "agent",
	RoleUser:   "user",
	RoleSystem: "system",
}

var roleFromString = map[string]Role{
	"agent":  RoleAgent,
	"user":   RoleUser,
	"system": RoleSystem,
}

// ErrUnknownRole reports a role name that names no [Role].
var ErrUnknownRole = errors.New("unknown role")

// ParseRole returns the role named by s, which is the form String writes. An
// unrecognized name fails with [ErrUnknownRole].
func ParseRole(s string) (Role, error) {
	r, ok := roleFromString[s]
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrUnknownRole, s)
	}
	return r, nil
}

// String returns the wire name of r, or "unknown" for an unsupported role.
func (r Role) String() string {
	if int(r) < len(roleStrings) {
		return roleStrings[r]
	}
	return "unknown"
}

// MarshalJSON encodes r as its wire name.
func (r Role) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.String())
}

// UnmarshalJSON decodes a recognized role name. An unknown name leaves r
// unchanged.
func (r *Role) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if v, ok := roleFromString[s]; ok {
		*r = v
	}
	return nil
}

// ID identifies a message.
type ID string

// NewID returns a message ID. Version 7 UUIDs lead with a timestamp, so they
// sort in creation order.
func NewID() ID {
	return ID(uuid.NewV7().String())
}

// PartID identifies a content part independently of provider tool-call IDs.
type PartID string

// NewPartID returns a part ID.
func NewPartID() PartID {
	return PartID(uuid.NewV7().String())
}

// Usage contains provider-reported token counts for the request that produced
// one message, which its [UsagePart] records. A zero value can mean either
// zero usage or an unavailable metric.
type Usage struct {
	// InputTokens counts the prompt tokens read from a prompt cache or
	// processed anew. It leaves out the tokens written to a prompt cache,
	// which CacheCreationInputTokens counts.
	InputTokens int `json:"input_tokens,omitempty"`
	// CachedInputTokens is the subset of InputTokens served from cache.
	CachedInputTokens int `json:"cached_input_tokens,omitempty"`
	// CacheCreationInputTokens counts input written to a prompt cache.
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	// OutputTokens is the provider's total output count.
	OutputTokens int `json:"output_tokens,omitempty"`
	// ReasoningOutputTokens is the reasoning subset of output tokens.
	ReasoningOutputTokens int `json:"reasoning_output_tokens,omitempty"`
	// TotalTokens is the total reported by the provider.
	TotalTokens int `json:"total_tokens,omitempty"`
}

// IsZero reports whether the Usage carries no token counts.
func (u Usage) IsZero() bool {
	return u.InputTokens == 0 &&
		u.CachedInputTokens == 0 &&
		u.CacheCreationInputTokens == 0 &&
		u.OutputTokens == 0 &&
		u.ReasoningOutputTokens == 0 &&
		u.TotalTokens == 0
}

// UsageIn returns the token counts that the [UsagePart] among parts records,
// or the zero Usage when parts hold none.
func UsageIn(parts []ContentPart) Usage {
	u, _ := LastPart[UsagePart](parts)
	return u.Usage
}

// PartsText returns the text parts of parts, each without the white space
// around it, joined by blank lines, leaving out the empty ones.
func PartsText(parts []ContentPart) string {
	var texts []string
	for _, p := range parts {
		if t, ok := p.(TextPart); ok {
			if text := strings.TrimSpace(t.Text); text != "" {
				texts = append(texts, text)
			}
		}
	}
	return strings.Join(texts, "\n\n")
}

// Content is one conversation message.
//
// Messages form a tree: ParentID links each message to the one it follows, so
// a session can hold several alternative continuations of the same point. The
// conversation a consumer sees is one root-to-leaf path through that tree.
type Content struct {
	// ID identifies the message.
	ID ID `json:"id"`
	// ParentID identifies the message this one continues, or is nil for a
	// message that opens a session's history.
	ParentID *ID `json:"parent_id"`
	// Role identifies the sender.
	Role Role `json:"role"`
	// Parts contains message content in order.
	Parts []ContentPart `json:"parts"`
	// Provider is the provider of the model variant that produced the
	// message, or that a prompt was sent to, by its catalog ID, such as
	// "provider-b". It is empty when the model is not known.
	Provider gateway.ProviderID `json:"provider,omitempty"`
	// Model names the model variant that produced the message, or that a
	// prompt was sent to, without its provider, in "model:option:effort"
	// form with the model's whole catalog ID, as agent.Variant.Ref writes
	// it, such as "lab-a/model-a:fast:xhigh"; agent.ParseVariantAt reads it
	// with Provider. It leaves out the option for the default variant,
	// which with the model decides the price of the usage, and the effort
	// when the provider chose it. It is empty when the model is not known.
	Model string `json:"model,omitempty"`
	// CreatedAt is when the message was created. A stored message does not
	// change afterwards.
	CreatedAt time.Time `json:"created_at"`
	// Type is what the message is for: empty, or TypeChat, for the
	// session's conversation, or another type for an exchange that forks
	// off it, which the conversation leaves out.
	Type Type `json:"type,omitempty"`
}

// Type is what a message is for, which the session store records with it:
// one of the types below, or an extension's name, for what the extension
// asked a model and the model's reply, as extension.Reply stores them.
type Type string

const (
	// TypeChat marks a message of a session's conversation: what its
	// transcript shows and its runs send. A message of the zero Type is
	// one.
	TypeChat Type = "chat"
	// TypeTitle marks a message of the forks that older builds stored below
	// each prompt to title a session. Nothing stores them now; the stores
	// of those builds still hold them.
	TypeTitle Type = "title"
	// TypeTitling marks a message of one titling of a session: a chain of
	// its own, linked to no message of the conversation nor to any other
	// titling, which holds the titling's system message, the user's
	// prompts, and the title the model wrote, unless the request failed.
	TypeTitling Type = "titling"
	// TypeAddition marks a message that holds a part an extension added to
	// a run's final answer once that was stored, such as the answer's
	// transformed text: a fork of one message below the answer, whose part
	// the transcript shows after the answer's own.
	TypeAddition Type = "addition"
	// TypeWorkspace marks a message that holds the workspace as the session
	// left a point of its conversation, when it had changed since the
	// messages there recorded it, as by the user's own edits: a fork of one
	// message, of the user's, below the message the point follows, so that
	// a move back to the point brings the changes back.
	TypeWorkspace Type = "workspace"
)

// IsChat reports whether t is TypeChat, as the zero Type is.
func (t Type) IsChat() bool { return t == "" || t == TypeChat }

// Usage returns the token counts of the request that produced the message,
// as its [UsagePart] records them, or the zero Usage when it has none.
func (c Content) Usage() Usage {
	return UsageIn(c.Parts)
}
