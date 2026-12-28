package snapshot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/unaquatic/flow/agent/message"
	"github.com/unaquatic/flow/extension"
)

// OnMove resets the workspace to the tree recorded for m.Head, and reports the
// files the move changed and the hash of that tree, as the Checkout of its
// result. The tree comes from the messages at the destination, so the result
// never depends on the point being left: undo, redo, and a branch switch are
// this one operation.
//
// A workspace that no longer matches the tree recorded for m.LeftHead holds
// changes made since, such as the user's own edits. Its tree is handed to
// m.Leave before any file changes, so that a move back there restores them.
// A move to the point the session is at already leaves them as they are.
//
// It refuses the move with ErrDisabled while snapshots are disabled, and
// with ErrNoSnapshot when no tree was recorded for m.Head, and fails when it
// cannot record the workspace being left. A checkout that fails partway is
// taken back, so a move that fails leaves every file as it was, unless that
// fails too, which the error then tells.
func (e *Extension) OnMove(ctx context.Context, m extension.Move) (extension.MoveResult, error) {
	if e.Disabled() {
		return extension.MoveResult{}, ErrDisabled
	}
	tree, err := TreeAt(m.Branch, m.Head)
	if err != nil {
		return extension.MoveResult{}, err
	}
	before, err := e.Service.Track(ctx)
	if err != nil {
		return extension.MoveResult{}, fmt.Errorf("record the workspace before the move: %w", err)
	}
	// A point with no tree of its own reads as the zero Hash, and so as
	// changed.
	if left, _ := TreeAt(m.LeftBranch, m.LeftHead); left != before {
		if err := m.Leave(SnapshotPart{ID: message.NewPartID(), Tree: before}); err != nil {
			return extension.MoveResult{}, fmt.Errorf("keep the workspace before the move: %w", err)
		}
		if m.Head == m.LeftHead {
			// The changes just kept are the newest at this point, which the
			// session does not leave.
			tree = before
		}
	}
	if err := e.Service.Checkout(ctx, tree); err != nil {
		err = fmt.Errorf("checkout %s: %w", tree, err)
		// The checkout may have changed some files, which the next move
		// would take for the user's changes. ctx may be what ended it.
		if undoErr := e.Service.Checkout(context.WithoutCancel(ctx), before); undoErr != nil {
			err = errors.Join(err, fmt.Errorf("put the workspace back to %s: %w", before, undoErr))
		}
		return extension.MoveResult{}, err
	}
	after, err := e.Service.Track(ctx)
	if err != nil {
		slog.Warn("track snapshot after checkout", "err", err)
	}
	return extension.MoveResult{Files: e.fileDiffs(ctx, before, after), Checkout: tree.String()}, nil
}

// TreeAt returns the workspace tree recorded for head, a message of branch,
// as TreeAfter finds it once head has run. An empty head resolves to the
// tree the branch started from. branch runs past head to a leaf, as
// extension.Move holds it, so that a move back to the message before a
// prompt restores the tree that prompt was sent with. It refuses with
// ErrNoSnapshot when no tree was recorded.
func TreeAt(branch []message.Content, head message.ID) (Hash, error) {
	visible := 0
	if head != "" {
		idx := slices.IndexFunc(branch, func(m message.Content) bool { return m.ID == head })
		if idx < 0 {
			return Hash{}, fmt.Errorf("snapshot: no message %s on the branch", head)
		}
		visible = idx + 1
	}
	tree := TreeAfter(branch, visible)
	if tree.IsZero() {
		return Hash{}, ErrNoSnapshot
	}
	return tree, nil
}

// TreeAfter returns the workspace as it stood once the first n messages of a
// branch had run. When the next message is a prompt that recorded a tree, it
// is that tree: a prompt changes no files, so its tree is the workspace just
// before it, including what changed after the messages before it ended,
// such as edits made outside the session between turns. So it is when the
// next is the message that OnMove kept the workspace in as the session left
// that point, which is of the user's too. Otherwise it is the
// newest tree the first n messages ended with. It returns the zero Hash when
// there is no such tree.
func TreeAfter(branch []message.Content, n int) Hash {
	if n < len(branch) && branch[n].Role == message.RoleUser {
		if tree := TreeIn(branch[n].Parts); !tree.IsZero() {
			return tree
		}
	}
	for _, m := range slices.Backward(branch[:n]) {
		if tree := TreeIn(m.Parts); !tree.IsZero() {
			return tree
		}
	}
	return Hash{}
}

// fileDiffs returns the files that differ between two trees, with their line
// counts. A failed Track leaves the zero Hash, which has been logged already
// and gives none.
func (e *Extension) fileDiffs(ctx context.Context, from, to Hash) []extension.FileDiff {
	if from.IsZero() || to.IsZero() || from == to {
		return nil
	}
	full, err := e.Service.FileDiffs(ctx, from, to)
	if err != nil {
		slog.Warn("snapshot diff", "err", err)
		return nil
	}
	out := make([]extension.FileDiff, 0, len(full))
	for _, fd := range full {
		out = append(out, extension.FileDiff{
			File:      fd.Path,
			Additions: fd.Additions,
			Deletions: fd.Deletions,
			Status:    fd.Status.String(),
		})
	}
	return out
}
