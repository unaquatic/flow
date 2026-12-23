package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/unaquatic/catalog/gateway/gatewaytest"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/flow/config"
	"github.com/unaquatic/flow/extension"
	"github.com/unaquatic/flow/extension/protocol"
	"github.com/unaquatic/flow/extension/protocol/protocoltest"
	"github.com/unaquatic/flow/extension/skills"
	"github.com/unaquatic/flow/terminal/ui"
)

// review is a skill whose description runs over lines and paragraphs.
var review = skills.Skill{
	Name:        "review",
	Description: "Review code  for\nbugs.\n\nUse when asked to review.",
	Path:        "/home/u/.agents/skills/review/SKILL.md",
}

// TestSlashCommands checks that the extension adds /skills and then a
// command of each skill, by its name, marked as a skill and described on
// one line, which the UI finds by that name; and that a skill named as one
// of the UI's own commands, or as /skills, adds none.
func TestSlashCommands(t *testing.T) {
	model := skills.Skill{Name: "model", Description: "Shadows /model."}
	list := skills.Skill{Name: "skills", Description: "Shadows /skills."}
	cmds := New(review, model, list).SlashCommands()
	var names []string
	for _, c := range cmds {
		names = append(names, c.Name.String())
	}
	if want := []string{"/skills", "/review"}; !slices.Equal(names, want) {
		t.Fatalf("commands = %v, want %v", names, want)
	}
	if c := cmds[1]; c.Hint != Hint || c.Desc != "Review code for bugs." {
		t.Errorf("/review = hint %q, desc %q; want %q, %q", c.Hint, c.Desc, Hint, "Review code for bugs.")
	}
	all := ui.CommandsWith([]ui.Extension{New(review)})
	for _, name := range []ui.Command{Command, "review"} {
		if _, ok := ui.LookupCommand(all, name); !ok {
			t.Errorf("the UI does not find %s among its commands", name)
		}
	}
	if c, _ := ui.LookupCommand(all, "model"); c.Hint != "" {
		t.Errorf("/model = %+v, want the UI's own", c)
	}
}

// writeSkill writes the SKILL.md of sk, named and described as sk is, whose
// instructions are body, to a new folder, and returns sk found there.
func writeSkill(t *testing.T, sk skills.Skill, body string) skills.Skill {
	t.Helper()
	sk.Path = filepath.Join(t.TempDir(), sk.Name, skills.File)
	if err := os.MkdirAll(filepath.Dir(sk.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: " + sk.Name + "\ndescription: Review code.\n---\n\n" + body + "\n"
	if err := os.WriteFile(sk.Path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return sk
}

// TestSkillCommandQueuesInstructions checks that a skill's command queues
// the skill's instructions, without the frontmatter, and then what was typed
// after it, as the skills extension expands /skill:name, marked as the
// command that was typed, so that the queue shows the prompt as it is sent.
func TestSkillCommandQueuesInstructions(t *testing.T) {
	s := newTestService(t)
	found := writeSkill(t, review, "# Review\n\nRead scripts/check.sh.")
	s.Commands = ui.CommandsWith([]ui.Extension{New(found)})
	for _, tt := range []struct {
		typed string
		want  ui.QueuedPrompt
	}{
		{"/review", ui.QueuedPrompt{Text: "# Review\n\nRead scripts/check.sh.", Command: "review"}},
		{"/review  check main.go", ui.QueuedPrompt{Text: "# Review\n\nRead scripts/check.sh.\n\ncheck main.go", Command: "review", Args: "check main.go"}},
	} {
		if got := queuedPrompts(s.HandleSubmit(tt.typed)); !slices.Contains(got, tt.want) {
			t.Errorf("typing %q queued %+v, want %+v", tt.typed, got, tt.want)
		}
	}
}

// TestSkillCommandWithoutFile checks that the command of a skill whose file
// can no longer be read queues nothing, says so in a toast, and puts what
// was typed back in the input.
func TestSkillCommandWithoutFile(t *testing.T) {
	s := newTestService(t)
	gone := skills.Skill{Name: "review", Description: "Gone.", Path: filepath.Join(t.TempDir(), "review", skills.File)}
	s.Commands = ui.CommandsWith([]ui.Extension{New(gone)})
	out := s.HandleSubmit("/review check main.go")
	if got := queued(out); len(got) > 0 {
		t.Errorf("queued %q, want nothing", got)
	}
	if !slices.Contains(out, ui.UIEvent(ui.EventInputSet{Text: "/review check main.go"})) {
		t.Errorf("events %#v, want the command typed back in the input", out)
	}
	toast := func(e ui.UIEvent) bool {
		m, ok := e.(ui.EventMessageAdded)
		return ok && m.Msg.Notice != nil && m.Msg.Notice.Error && strings.HasPrefix(m.Msg.Notice.Text, "skill review: ")
	}
	if !slices.ContainsFunc(out, toast) {
		t.Errorf("events %#v, want a toast that tells why", out)
	}
}

// TestSkillNeverShadowsCommand checks that a skill named as one of the UI's
// own commands, or as one of its aliases, never runs in its place: typed
// alone the command runs, and typed with text after it the text is sent as
// it was typed, which no skill expands.
func TestSkillNeverShadowsCommand(t *testing.T) {
	s := newTestService(t)
	model := skills.Skill{Name: "model", Description: "Shadows /model."}
	clear := skills.Skill{Name: "clear", Description: "Shadows /new's alias."}
	s.Commands = ui.CommandsWith([]ui.Extension{New(model, clear)})
	for _, c := range s.Commands {
		if c.Hint == Hint {
			t.Errorf("/%s is a skill's command, want the UI's own alone", c.Name)
		}
	}
	for _, typed := range []string{"/model", "/clear"} {
		if got := queued(s.HandleSubmit(typed)); len(got) > 0 {
			t.Errorf("typing %q queued %q, want the UI's own command run", typed, got)
		}
	}
	for _, typed := range []string{"/model something", "/clear it all"} {
		if got := queued(s.HandleSubmit(typed)); slices.ContainsFunc(got, func(p string) bool { return p != typed }) {
			t.Errorf("typing %q queued %q, want it sent as typed", typed, got)
		}
	}
}

// TestSkillNeverShadowsExtensionCommand checks that a skill named as a
// command another extension adds before it is left out, and that two
// skills of one name add one command.
func TestSkillNeverShadowsExtensionCommand(t *testing.T) {
	other := skills.Skill{Name: "review", Description: "A second review."}
	cmds := ui.CommandsWith([]ui.Extension{New(review), New(review, other)})
	var n int
	for _, c := range cmds {
		if c.Name == "review" || c.Name == Command {
			n++
		}
	}
	if n != 2 {
		t.Errorf("commands named /review or /skills = %d, want 2, one each", n)
	}
}

// queued returns the text of every prompt a queue change among events
// holds, as the queue may be sent and emptied in the same events.
func queued(events []ui.UIEvent) []string {
	var out []string
	for _, p := range queuedPrompts(events) {
		out = append(out, p.Text)
	}
	return out
}

// queuedPrompts returns every prompt a queue change among events holds, as
// queued does.
func queuedPrompts(events []ui.UIEvent) []ui.QueuedPrompt {
	var out []ui.QueuedPrompt
	for _, e := range events {
		if q, ok := e.(ui.EventQueueChanged); ok {
			out = append(out, q.Prompts...)
		}
	}
	return out
}

// TestMenuItems checks that /skills lists each skill by its name and the
// first paragraph of its description on one line; that choosing one closes
// the list and fills the input with its instructions, without the
// frontmatter, and a blank line for what to ask, sending nothing; and that
// choosing one whose file is gone says so, and leaves the input as it is.
func TestMenuItems(t *testing.T) {
	s := newTestService(t)
	path := filepath.Join(t.TempDir(), "review", skills.File)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: review\ndescription: Review code.\n---\n\n# Review\n\nRead scripts/check.sh.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	found := review
	found.Path = path
	gone := skills.Skill{Name: "gone", Description: "Gone.", Path: filepath.Join(t.TempDir(), "gone", skills.File)}
	items := New(found, gone).MenuItems(s)
	if len(items) != 2 || items[0].Name != "review" || items[0].Desc != "Review code for bugs." || items[1].Name != "gone" {
		t.Fatalf("rows = %+v, want review, described on one line, then gone", items)
	}

	events := items[0].Choose()
	want := ui.EventInputSet{Text: "# Review\n\nRead scripts/check.sh.\n\n"}
	if !slices.Contains(events, ui.UIEvent(want)) {
		t.Errorf("choosing review = %#v, want the input set to %q", events, want.Text)
	}
	if slices.ContainsFunc(events, func(e ui.UIEvent) bool { _, ok := e.(ui.EventQueueChanged); return ok }) {
		t.Errorf("choosing review = %#v, want nothing sent", events)
	}

	if events := items[1].Choose(); slices.ContainsFunc(events, func(e ui.UIEvent) bool { _, ok := e.(ui.EventInputSet); return ok }) {
		t.Errorf("choosing a skill whose file is gone = %#v, want the input left as it is", events)
	}
}

// TestShowMenuWithoutSkills checks that /skills with no skill found says so,
// and opens no list.
func TestShowMenuWithoutSkills(t *testing.T) {
	events := New().ShowMenu(newTestService(t))
	if len(events) == 0 || slices.ContainsFunc(events, func(e ui.UIEvent) bool { _, ok := e.(ui.EventBannerShow); return ok }) {
		t.Errorf("/skills without skills = %#v, want a toast and no list", events)
	}
}

// newTestService returns a UI service over an app with a new data
// directory, no catalog server and a catalog of one provider, provider-a, in
// a new working directory. The test ends by closing the app.
func newTestService(t *testing.T) *ui.Service {
	t.Helper()
	t.Chdir(t.TempDir())
	home := t.TempDir()
	settings := `{"default_model":"model","default_provider":"provider-a","catalog_source":"http://127.0.0.1:1"}`
	if err := os.WriteFile(filepath.Join(home, config.FileName), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	gatewaytest.WriteCache(t, home, protocoltest.FromAPI(t, `{"provider-a":{"id":"provider-a","format":"responses","models":{}}}`))
	a, err := app.New(t.Context(), config.NewService(home), app.Options{Extensions: []extension.Load{protocol.Load}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return ui.NewService(t.Context(), a, &ui.UIState{})
}
