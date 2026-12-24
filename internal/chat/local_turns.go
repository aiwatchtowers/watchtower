package chat

import (
	"slices"
	"strings"
	"sync"

	"watchtower/internal/db"
)

// A chat on the local model may read raw text of a source kept on this Mac
// (ai.local_only), and its answers may quote it. When such a chat goes on with
// a model elsewhere, the turns the local model answered stay out of the replay.

// localTurnsNotice tells the owner so, as the first line of the reply.
const localTurnsNotice = "Earlier answers from the local model were not sent to this model: they may quote what you keep on this Mac."

// leaveOutLocal holds the conversations whose replays leave out the turns the
// local model answered. A process serves one turn of a chat at a time.
var leaveOutLocal sync.Map // conversation id → struct{}

// LeaveOutLocalTurns sets whether conversation id's replays leave out the turns
// the local model answered. The caller decides it before each turn: the setting
// and the model can change between two turns of a warm session.
func LeaveOutLocalTurns(id int64, leaveOut bool) {
	if leaveOut {
		leaveOutLocal.Store(id, struct{}{})
	} else {
		leaveOutLocal.Delete(id)
	}
}

func leavesOutLocalTurns(id int64) bool {
	_, ok := leaveOutLocal.Load(id)
	return ok
}

// withoutLocalTurns is rows, oldest first, without the replies answered by the
// local model and the owner message each of them answers. A reply of an Ollama
// model that ran elsewhere looks the same and goes too.
func withoutLocalTurns[T any](rows []T, of func(T) (role, provider string)) []T {
	kept := make([]T, 0, len(rows))
	question := -1 // the unanswered owner message in kept
	for _, r := range rows {
		role, provider := of(r)
		if role == "assistant" && provider == "ollama" {
			if question >= 0 {
				kept = slices.Delete(kept, question, question+1)
			}
			question = -1
			continue
		}
		switch role {
		case "user":
			question = len(kept)
		case "assistant":
			question = -1
		}
		kept = append(kept, r)
	}
	return kept
}

func messageAuthor(m db.ChatMessage) (role, provider string) { return m.Role, m.Provider }

// replayable is hist as conversation id's replays show it.
func replayable(id int64, hist []db.ChatMessage) []db.ChatMessage {
	if !leavesOutLocalTurns(id) {
		return hist
	}
	return withoutLocalTurns(hist, messageAuthor)
}

// WithoutLocalRows is an embedded chat's rows as conversation id's replays show
// them.
func WithoutLocalRows(id int64, rows []EmbeddedReplayRow) []EmbeddedReplayRow {
	if !leavesOutLocalTurns(id) {
		return rows
	}
	return withoutLocalTurns(rows, func(r EmbeddedReplayRow) (role, provider string) { return r.Role, r.Provider })
}

// LocalTurnsNotice is the line turn turnID's reply opens with when its replay
// leaves turns out; "" when it leaves none out, or when a reply after the last
// of them already said so.
func LocalTurnsNotice(d *db.DB, id int64, turnID string) (string, error) {
	if !leavesOutLocalTurns(id) {
		return "", nil
	}
	path, err := d.ActiveChatPath(id)
	if err != nil {
		return "", err
	}
	hist := HistoryBefore(path, turnID)
	for _, m := range slices.Backward(hist) {
		if m.Role != "assistant" {
			continue
		}
		if m.Provider == "ollama" {
			return localTurnsNotice, nil
		}
		if strings.Contains(m.Text, localTurnsNotice) {
			return "", nil
		}
	}
	return "", nil
}
