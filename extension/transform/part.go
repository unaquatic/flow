package transform

import "github.com/unaquatic/flow/agent/message"

// TypeTransform identifies a TransformPart.
const TypeTransform message.ContentType = "transform"

// TransformPart is the transformed text of an answer, which shows after the
// answer's own parts. It is message.Metadata, never sent to a provider, so
// that the model reads its own answer alone.
type TransformPart struct {
	// ID identifies the part.
	ID message.PartID `json:"id,omitempty"`
	// Text is the transformed answer, in Markdown.
	Text string `json:"text"`
}

func init() { message.RegisterPart[TransformPart](TypeTransform) }

// PartType returns TypeTransform.
func (TransformPart) PartType() message.ContentType { return TypeTransform }

// PartID returns the part's ID.
func (p TransformPart) PartID() message.PartID { return p.ID }

// WithID returns a copy of the part with its ID replaced by id.
func (p TransformPart) WithID(id message.PartID) TransformPart {
	p.ID = id
	return p
}

// Metadata marks the part as message.Metadata.
func (TransformPart) Metadata() {}
