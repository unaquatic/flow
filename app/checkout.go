package app

import (
	"cmp"
	"errors"
	"io/fs"
	"slices"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/agent/session"
	"github.com/unaquatic/flow/extension"
)

var (
	// ErrNothingToUndo indicates that no visible prompt can be rewound.
	ErrNothingToUndo = errors.New("nothing to undo")

	// ErrNothingToRedo indicates that the session is already at its latest state.
	ErrNothingToRedo = errors.New("nothing to redo")

	// ErrBusy indicates that a session operation is already active.
	ErrBusy = errors.New("session is busy")
)

// branchView is the history a move operates on: one whole branch, plus the
// head that says how much of it the session currently shows.
type branchView struct {
	// Messages is the branch from its root to its leaf, including any suffix
	// the head hides.
	Messages []message.Content
	// Head is the session's position on that branch.
	Head session.Head
}

// Leaf returns the end of the branch the view was taken from.
func (v branchView) Leaf() message.ID {
	if v.Head.Forward != "" {
		return v.Head.Forward
	}
	return v.Head.ID
}

// Visible returns the messages the head leaves on show.
func (v branchView) Visible() []message.Content {
	if v.Head.ID == "" {
		return nil
	}
	idx := slices.IndexFunc(v.Messages, func(m message.Content) bool { return m.ID == v.Head.ID })
	if idx < 0 {
		return nil
	}
	return v.Messages[:idx+1]
}

// undo moves the session to the state before its newest visible prompt.
func (s Session) undo() (MoveResult, error) {
	v, err := s.branchView()
	if err != nil {
		return MoveResult{}, err
	}
	target, ok := undoTarget(v.Visible())
	if !ok {
		return MoveResult{}, ErrNothingToUndo
	}
	return s.moveTo(v, v.Messages, session.Head{ID: target, Forward: v.Leaf()})
}

// redo moves the session forward by one prompt and its run, towards the branch
// leaf it was last moved back from. Reaching the leaf leaves nothing further
// ahead.
func (s Session) redo() (MoveResult, error) {
	v, err := s.branchView()
	if err != nil {
		return MoveResult{}, err
	}
	if !v.Head.MovedBack() {
		return MoveResult{}, ErrNothingToRedo
	}
	target, ok := redoTarget(v.Messages, v.Head.ID)
	if !ok {
		return MoveResult{}, ErrNothingToRedo
	}
	h := session.Head{ID: target}
	if target != v.Leaf() {
		h.Forward = v.Leaf()
	}
	return s.moveTo(v, v.Messages, h)
}

// checkoutAt moves the session to the state before messageID. An empty
// messageID returns to the latest state.
func (s Session) checkoutAt(messageID message.ID) (MoveResult, error) {
	v, err := s.branchView()
	if err != nil {
		return MoveResult{}, err
	}
	if messageID == "" {
		if !v.Head.MovedBack() {
			return MoveResult{}, ErrNothingToRedo
		}
		return s.moveTo(v, v.Messages, session.Head{ID: v.Head.Forward})
	}
	if idx := slices.IndexFunc(v.Messages, sameID(messageID)); idx >= 0 {
		return s.moveTo(v, v.Messages, session.Head{ID: precedes(v.Messages, idx), Forward: v.Leaf()})
	}
	return s.checkoutOffBranch(v, messageID)
}

// checkoutOffBranch moves from v to a point on a branch the session is not
// currently on. Like a branch switch the move is sideways, so it leaves
// nothing ahead to redo: the branch being left stays reachable by name.
func (s Session) checkoutOffBranch(v branchView, messageID message.ID) (MoveResult, error) {
	branch, _, err := s.branchThrough(messageID)
	if err != nil {
		return MoveResult{}, err
	}
	idx := slices.IndexFunc(branch, sameID(messageID))
	if idx < 0 {
		return MoveResult{}, session.ErrMessageNotFound
	}
	return s.moveTo(v, branch, session.Head{ID: precedes(branch, idx)})
}

// precedes returns the message before branch[idx], or an empty ID at the root.
func precedes(branch []message.Content, idx int) message.ID {
	if idx == 0 {
		return ""
	}
	return branch[idx-1].ID
}

// sameID matches a message by ID.
func sameID(id message.ID) func(message.Content) bool {
	return func(m message.Content) bool { return m.ID == id }
}

// switchBranch moves the session onto the branch opened by messageID, landing
// on that branch's newest leaf.
//
// The move is sideways rather than backwards, so it leaves nothing ahead to
// redo: the branch being left stays reachable by switching back to it.
func (s Session) switchBranch(messageID message.ID) (MoveResult, error) {
	v, err := s.branchView()
	if err != nil {
		return MoveResult{}, err
	}
	branch, leaf, err := s.branchThrough(messageID)
	if err != nil {
		return MoveResult{}, err
	}
	return s.moveTo(v, branch, session.Head{ID: leaf})
}

// branchThrough returns the branch that runs through messageID to its newest
// leaf, and that leaf. It reports [session.ErrMessageNotFound] when the session holds
// no message messageID.
func (s Session) branchThrough(messageID message.ID) ([]message.Content, message.ID, error) {
	leaf, err := s.app.sessions.Leaf(s.ctx, s.id, messageID)
	if err != nil {
		return nil, "", err
	}
	branch, err := s.app.sessions.Path(s.ctx, s.id, leaf)
	if err != nil {
		return nil, "", err
	}
	return branch, leaf, nil
}

// branchView returns the whole branch the session sits on, including the
// suffix a moved head hides.
func (s Session) branchView() (branchView, error) {
	h, err := s.head()
	if err != nil {
		return branchView{}, err
	}
	v := branchView{Head: h}
	if v.Messages, err = s.app.sessions.Path(s.ctx, s.id, v.Leaf()); err != nil {
		return branchView{}, err
	}
	return v, nil
}

// head returns the session's current position in its message tree, which is
// the zero Head for a session that is not stored yet.
func (s Session) head() (session.Head, error) {
	sess, err := s.app.sessions.Session(s.ctx, s.id)
	if errors.Is(err, fs.ErrNotExist) {
		return session.Head{}, nil
	}
	if err != nil {
		return session.Head{}, err
	}
	return sess.Head, nil
}

// moveTo lets the extension.MoveHook of each extension bring what it keeps in step
// with the session, such as the workspace, to h, records h, and reports the
// files the move changed and what the hooks checked out: that of the last
// hook to check out anything. branch must contain h.ID. A hook that fails,
// or refuses the move, leaves the head where it was.
//
// from is the point the session leaves, where the hooks keep what changed
// there since its messages were stored, as extension.Move.Leave stores it.
// What they bring back depends on the destination alone: undo, redo, and a
// branch switch are this one operation.
func (s Session) moveTo(from branchView, branch []message.Content, h session.Head) (MoveResult, error) {
	if h.ID != "" && !slices.ContainsFunc(branch, sameID(h.ID)) {
		return MoveResult{}, session.ErrMessageNotFound
	}
	branch, err := s.withWorkspace(branch, h.ID)
	if err != nil {
		return MoveResult{}, err
	}
	left, err := s.withWorkspace(from.Messages, from.Head.ID)
	if err != nil {
		return MoveResult{}, err
	}
	m := extension.Move{
		SessionID: s.id, Branch: branch, Head: h.ID, LeftBranch: left, LeftHead: from.Head.ID,
		Leave: func(part message.ContentPart) error { return s.keepWorkspace(from.Head.ID, part) },
	}
	var moved MoveResult
	for hook := range extension.Hooks[extension.MoveHook](s.app.extensions) {
		res, err := hook.OnMove(s.ctx, m)
		if err != nil {
			return MoveResult{}, err
		}
		moved.Files = append(moved.Files, res.Files...)
		moved.Checkout = cmp.Or(res.Checkout, moved.Checkout)
	}
	if err := s.app.sessions.SetHead(s.ctx, s.id, h); err != nil {
		return MoveResult{}, err
	}
	return moved, nil
}

// keepWorkspace stores part, which holds the workspace as the session leaves
// it at head, as a fork of message.TypeWorkspace below head, or as a root
// when head is empty. The transcript does not show it, no run sends it, and
// it goes when head is deleted.
func (s Session) keepWorkspace(head message.ID, part message.ContentPart) error {
	return s.app.sessions.AppendFork(s.ctx, s.id, head, &message.Content{
		ID: message.NewID(), Role: message.RoleUser, Parts: []message.ContentPart{part}, Type: message.TypeWorkspace,
	})
}

// withWorkspace returns branch with the message that keepWorkspace last
// stored at head, a message of branch or empty for its start, inserted right
// after head. It returns branch as it is when there is none, or when the
// prompt that follows head on branch was stored later, since that prompt
// recorded the workspace as it had become.
func (s Session) withWorkspace(branch []message.Content, head message.ID) ([]message.Content, error) {
	next := 0
	if head != "" {
		next = slices.IndexFunc(branch, sameID(head)) + 1
	}
	var after message.ID
	if next < len(branch) && branch[next].Role == message.RoleUser {
		after = branch[next].ID
	}
	kept, err := s.app.sessions.LatestFork(s.ctx, s.id, head, message.TypeWorkspace, after)
	if err != nil || kept == nil {
		return branch, err
	}
	return slices.Insert(slices.Clone(branch), next, *kept), nil
}

// undoTarget returns the message a rewound session should end at, which is the
// one before the newest visible prompt. It reports false when no prompt
// remains, and an empty ID when rewinding leaves nothing visible.
func undoTarget(visible []message.Content) (message.ID, bool) {
	for i, m := range slices.Backward(visible) {
		if m.Role != message.RoleUser {
			continue
		}
		if i == 0 {
			return "", true
		}
		return visible[i-1].ID, true
	}
	return "", false
}

// redoTarget returns the message a re-advanced session should end at, which is
// the one before the second prompt following head: the first of those prompts
// and its run become visible, the next stays hidden. It returns the branch
// leaf when fewer than two prompts follow, and reports false when branch is
// empty or does not hold head.
func redoTarget(branch []message.Content, head message.ID) (message.ID, bool) {
	if len(branch) == 0 {
		return "", false
	}
	start := 0
	if head != "" {
		idx := slices.IndexFunc(branch, sameID(head))
		if idx < 0 {
			return "", false
		}
		start = idx + 1
	}
	prompts := 0
	for i, m := range branch[start:] {
		if m.Role != message.RoleUser {
			continue
		}
		prompts++
		if prompts == 2 {
			return branch[start+i-1].ID, true
		}
	}
	return branch[len(branch)-1].ID, true
}
