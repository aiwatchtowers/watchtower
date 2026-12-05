package sessionfeed

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// CodexApprovalFailure returns only a committed failure of the specific
// approval turn. Restrict the read to the launch's sessions directory,
// verify the file's session_meta, then read the tail of that same open
// file. An incomplete write or an older, compressed rollout is inconclusive.
func CodexApprovalFailure(home, path, sessionID, turnID string) (CodexTurn, bool) {
	if !filepath.IsAbs(home) || !filepath.IsAbs(path) || !IsCodexThreadID(sessionID) || !IsCodexThreadID(turnID) {
		return CodexTurn{}, false
	}
	rootPath, err := filepath.EvalSymlinks(filepath.Join(home, "sessions"))
	if err != nil {
		return CodexTurn{}, false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return CodexTurn{}, false
	}
	rel, err := filepath.Rel(rootPath, resolved)
	name := filepath.Base(resolved)
	if err != nil || !filepath.IsLocal(rel) || !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, "-"+sessionID+".jsonl") {
		return CodexTurn{}, false
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return CodexTurn{}, false
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return CodexTurn{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return CodexTurn{}, false
	}
	head, err := bufio.NewReader(io.LimitReader(f, 1<<20)).ReadBytes('\n')
	if err != nil {
		return CodexTurn{}, false
	}
	id, _, ok := CodexChildMeta(head)
	if !ok || id != sessionID {
		return CodexTurn{}, false
	}
	length := min(st.Size(), int64(codexTurnTailBytes))
	tail := make([]byte, length)
	if _, err := f.ReadAt(tail, st.Size()-length); err != nil || !bytes.HasSuffix(tail, []byte{'\n'}) {
		return CodexTurn{}, false
	}
	tail = dropPartialHead(tail, length != st.Size())
	for line := range bytes.SplitSeq(bytes.TrimSuffix(tail, []byte{'\n'}), []byte{'\n'}) {
		if !json.Valid(line) {
			return CodexTurn{}, false
		}
	}
	current, err := f.Stat()
	if err != nil || st.Size() != current.Size() || !st.ModTime().Equal(current.ModTime()) {
		return CodexTurn{}, false
	}
	turn := codexTurnFromTail(tail)
	return turn, turn.Failed && !turn.TailUndecodable && turn.Error != "" && turn.TurnID == turnID
}
