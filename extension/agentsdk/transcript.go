package agentsdk

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"uuid"

	"github.com/unaquatic/flow/extension/protocol/messages"
)

// maxProjectKey is the longest project key the CLI makes without a hash.
const maxProjectKey = 200

// ProjectKey returns the folder name under the projects directory of the
// configuration directory that holds transcripts of conversations in dir,
// as claude names it: PathKey of dir made absolute, with links resolved.
func ProjectKey(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return PathKey(dir)
}

// PathKey returns the project key the CLI makes of the absolute path p, as
// it is written on its platform, such as C:\proj on Windows: each character
// that is not an ASCII letter or digit replaced by a hyphen, and cut to 200
// characters followed by a hash of p when longer. The CLI counts in UTF-16,
// as it is written in JavaScript, so a character beyond the Basic
// Multilingual Plane becomes two hyphens.
func PathKey(p string) string {
	units := utf16.Encode([]rune(p))
	var b strings.Builder
	for _, u := range units {
		if u < 0x80 && (u >= 'a' && u <= 'z' || u >= 'A' && u <= 'Z' || u >= '0' && u <= '9') {
			b.WriteByte(byte(u))
		} else {
			b.WriteByte('-')
		}
	}
	key := b.String()
	if len(key) <= maxProjectKey {
		return key
	}
	return key[:maxProjectKey] + "-" + jsHash(units)
}

// jsHash returns the hash the CLI adds to a long project key: the 32-bit
// hash of the UTF-16 units of the path, h*31+u, as JavaScript computes it,
// its absolute value in base 36.
func jsHash(units []uint16) string {
	var h int32
	for _, u := range units {
		h = h<<5 - h + int32(u)
	}
	v := int64(h)
	if v < 0 {
		v = -v
	}
	return strconv.FormatInt(v, 36)
}

// TranscriptEntry is one line of a transcript: one message of the
// conversation, linked to the one before it.
type TranscriptEntry struct {
	// ParentUUID is the UUID of the entry before it, or nil for the first.
	ParentUUID *string `json:"parentUuid"`
	// IsSidechain is false, for an entry of the main conversation.
	IsSidechain bool `json:"isSidechain"`
	// Type is the message's role, user or assistant.
	Type string `json:"type"`
	// UUID identifies the entry.
	UUID string `json:"uuid"`
	// Timestamp is when the entry was written.
	Timestamp string `json:"timestamp"`
	// UserType is external, for a conversation of a user's.
	UserType string `json:"userType"`
	// Cwd is the conversation's working directory.
	Cwd string `json:"cwd"`
	// SessionID identifies the conversation.
	SessionID string `json:"sessionId"`
	// Message is the message, as a Messages request or response has it.
	Message any `json:"message"`
}

// TranscriptAssistant is the message of an assistant entry: a response of
// the Messages API.
type TranscriptAssistant struct {
	// ID identifies the response.
	ID string `json:"id"`
	// Type is message.
	Type string `json:"type"`
	// Role is assistant.
	Role string `json:"role"`
	// Model is the model that wrote it.
	Model string `json:"model"`
	// Content are its blocks.
	Content []messages.ContentBlock `json:"content"`
	// StopReason is why it stopped.
	StopReason string `json:"stop_reason"`
	// StopSequence is null.
	StopSequence *string `json:"stop_sequence"`
	// Usage is its token counts, zero.
	Usage map[string]int `json:"usage"`
}

// TranscriptPath returns the path of the transcript of conversation id in
// folder cwd, under the projects folder of configDir, where the CLI keeps
// it and finds it to resume.
func TranscriptPath(configDir, cwd, id string) string {
	return filepath.Join(configDir, "projects", ProjectKey(cwd), id+".jsonl")
}

// Reply is a response of a conversation, as the transcript the CLI keeps
// of the conversation holds it.
type Reply struct {
	// Len is how many messages of the conversation there are through the
	// response, itself the last.
	Len int
	// Digest identifies the response, as messages.ReplyDigest does.
	Digest string
	// UUID is that of the last entry of the response in the transcript.
	UUID string
}

// KeptEntry is an entry of a transcript that the CLI wrote, by its fields:
// a message, or what the CLI adds to one, such as its reminders of the
// environment and the date, which it sends the model with the message.
type KeptEntry map[string]json.RawMessage

// UUID returns the entry's UUID, or "" for a line that is no part of the
// conversation, such as the CLI's own records.
func (e KeptEntry) UUID() string {
	var id string
	json.Unmarshal(e["uuid"], &id)
	return id
}

// KeptEntries returns the entries of the transcript at path through the
// last of replies that it holds, and the replies through that one. It
// returns none when the file cannot be read or holds none of replies, as
// when the CLI has not written them yet.
func KeptEntries(path string, replies []Reply) ([]KeptEntry, []Reply) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	var entries []KeptEntry
	end, held := 0, 0 // how many entries and replies there are through the last reply found
	r := bufio.NewReaderSize(f, 64<<10)
	for held < len(replies) {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break
		}
		var e KeptEntry
		if json.Unmarshal(line, &e) != nil || e.UUID() == "" {
			continue
		}
		entries = append(entries, e)
		id := e.UUID()
		if i := slices.IndexFunc(replies[held:], func(p Reply) bool { return p.UUID == id }); i >= 0 {
			end, held = len(entries), held+i+1
		}
	}
	return entries[:end], replies[:held]
}

// WriteTranscript writes a transcript of a new conversation in folder cwd,
// at its TranscriptPath: kept, the entries of an earlier transcript that
// the conversation starts with, as KeptEntries returns them, and then msgs,
// the messages of a Messages request that follow, whose tool calls name
// flow's tools, with model as the writer of its responses. It returns the
// conversation's ID, which --resume takes, and the file's path.
//
// The CLI sends the model kept as it sent them before, so that the API
// reads them from its prompt cache. It sends msgs without the reminders it
// adds to the messages it is sent itself, which flow does not know.
func WriteTranscript(configDir, cwd, model string, kept []KeptEntry, msgs []messages.Message) (id, path string, err error) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	id = uuid.New().String()
	path = TranscriptPath(configDir, cwd, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", "", err
	}
	enc := json.NewEncoder(f)
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	var parent *string
	for _, k := range kept {
		k["sessionId"], _ = json.Marshal(id)
		if err = enc.Encode(k); err != nil {
			break
		}
		last := k.UUID()
		parent = &last
	}
	for _, m := range msgs {
		if err != nil {
			break
		}
		e := TranscriptEntry{ParentUUID: parent, Type: "user", UUID: uuid.New().String(), Timestamp: now, UserType: "external", Cwd: cwd, SessionID: id}
		switch m.Role {
		case "assistant":
			blocks := ModelBlocks(m)
			stop := "end_turn"
			for _, b := range blocks {
				if b.Type == "tool_use" {
					stop = "tool_use"
				}
			}
			e.Type = "assistant"
			e.Message = TranscriptAssistant{
				ID: "msg_flow_" + e.UUID, Type: "message", Role: "assistant", Model: model,
				Content: blocks, StopReason: stop, Usage: map[string]int{"input_tokens": 0, "output_tokens": 0},
			}
		default:
			e.Message = map[string]any{"role": "user", "content": m.Content}
		}
		if err = enc.Encode(e); err != nil {
			break
		}
		parent = &e.UUID
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return "", "", err
	}
	return id, path, nil
}

// removeTranscript removes the transcript at path, when path is set, and
// its project's folder, when that leaves it empty, as WriteTranscript may
// have made it for the transcript alone.
func removeTranscript(path string) {
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	// Remove fails, as it should, on a folder that holds anything else.
	os.Remove(filepath.Dir(path))
}

// ModelBlocks returns the blocks of m, an assistant message of a request,
// as the model knows them: its tool calls name flow's tools by
// ModelToolName. It returns a new slice.
func ModelBlocks(m messages.Message) []messages.ContentBlock {
	switch c := m.Content.(type) {
	case string:
		return []messages.ContentBlock{{Type: "text", Text: c}}
	case []messages.ContentBlock:
		out := make([]messages.ContentBlock, len(c))
		for i, b := range c {
			if b.Type == "tool_use" {
				b.Name = ModelToolName(b.Name)
			}
			out[i] = b
		}
		return out
	}
	return nil
}
