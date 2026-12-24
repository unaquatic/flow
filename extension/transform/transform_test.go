package transform

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension"
)

// writer is a fake extension.Reply that writes text, or fails with err, and
// records the model and system message of each request.
type writer struct {
	text    string
	err     error
	models  []string
	systems []string
}

func (w *writer) Reply(_ context.Context, model, system string) (*agent.Response, error) {
	w.models = append(w.models, model)
	w.systems = append(w.systems, system)
	if w.err != nil {
		return nil, w.err
	}
	return &agent.Response{Message: agent.NewAgentMessage(w.text)}, nil
}

// answer returns a run's final answer, written by model-a, whose hook asks w.
func (w *writer) answer() extension.Answer {
	return extension.Answer{SessionID: "ses_a", MessageID: "msg_a", Model: "provider-a/lab-a/model-a", Text: "Fixed the check.", Reply: w.Reply}
}

// load loads the extension with settings, a JSON object.
func load(t *testing.T, settings string) extension.Extension {
	t.Helper()
	cfg := &config.Config{Extensions: map[string]json.RawMessage{Name: json.RawMessage(settings)}}
	e, err := Load(t.Context(), extension.Host{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestLoad checks that the extension loads only with instructions, and
// unless its settings turn it off.
func TestLoad(t *testing.T) {
	for _, settings := range []string{
		`{}`,
		`{"instructions": " \n"}`,
		`{"model": "provider-a/lab-a/model-a"}`,
		`{"enabled": false, "instructions": "Be brief."}`,
	} {
		if e := load(t, settings); e != nil {
			t.Errorf("settings %s loaded %+v, want none", settings, e)
		}
	}
	e, ok := load(t, `{"instructions": " Be brief. ", "model": " provider-a/lab-a/model-b "}`).(*Extension)
	if !ok || e.Instructions != "Be brief." || e.Model != "provider-a/lab-a/model-b" {
		t.Errorf("loaded %+v, want the extension with its instructions and model", e)
	}
}

// TestOnAnswer checks that the hook returns a part of what the model makes
// of the answer, asked for with the preamble and the instructions, from the
// model that wrote the answer, named by none, or the one the settings name.
func TestOnAnswer(t *testing.T) {
	w := &writer{text: "\nIt works now.\n"}
	for _, settings := range []string{`{"instructions": "Be brief."}`, `{"instructions": "Be brief.", "model": "provider-a/lab-a/model-b"}`} {
		part, err := load(t, settings).(*Extension).OnAnswer(t.Context(), w.answer())
		if err != nil {
			t.Fatal(err)
		}
		if p, ok := part.(TransformPart); !ok || p.ID == "" || p.Text != "It works now." {
			t.Errorf("part = %+v, want the transformed text, with an ID", part)
		}
	}
	if want := []string{"", "provider-a/lab-a/model-b"}; !slices.Equal(w.models, want) {
		t.Errorf("asked %q, want the answer's model and then the settings', %q", w.models, want)
	}
	if want := Preamble + "\n\nBe brief."; w.systems[0] != want {
		t.Errorf("asked with system %q, want %q", w.systems[0], want)
	}
}

// TestOnAnswer_Fails checks that a request that fails, and one that writes no
// text, add no part, and say why.
func TestOnAnswer_Fails(t *testing.T) {
	errDown := errors.New("down")
	e := load(t, `{"instructions": "Be brief."}`).(*Extension)
	for _, tt := range []struct {
		w    *writer
		want error
	}{{&writer{err: errDown}, errDown}, {&writer{text: " \n"}, ErrNoText}} {
		if part, err := e.OnAnswer(t.Context(), tt.w.answer()); part != nil || !errors.Is(err, tt.want) {
			t.Errorf("OnAnswer = %+v, %v; want no part and %v", part, err, tt.want)
		}
	}
}

// TestTransformPart_Stored checks that the part is stored and read back as
// it is, and that no provider is sent it.
func TestTransformPart_Stored(t *testing.T) {
	parts := []message.ContentPart{message.TextPart{ID: "prt_1", Text: "Done."}, TransformPart{ID: "prt_2", Text: "It works."}}
	data, err := message.MarshalParts(parts)
	if err != nil {
		t.Fatal(err)
	}
	back, err := message.UnmarshalParts(data)
	if err != nil || !reflect.DeepEqual(back, parts) {
		t.Errorf("read back %+v, %v; want %+v", back, err, parts)
	}
	sent := agent.ExpandToolParts([]agent.Message{{Role: message.RoleAgent, Content: parts}})
	if len(sent) != 1 || !reflect.DeepEqual(sent[0].Content, parts[:1]) {
		t.Errorf("sent %+v, want the reply's text alone", sent)
	}
}
