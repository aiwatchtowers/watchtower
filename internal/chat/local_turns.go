package chat

import (
	"slices"
	"strings"
	"sync"

	"watchtower/internal/db"
)

// A chat on the local model may read raw text of a source kept on this Mac
// (ai.local_only), and its answers may quote it. When such a chat goes on with
// a model elsewhere, the turns the local model answered stay out of the replay
// (db.WithoutLocalTurns, the rule every reader of chat text shares).

// localTurnsNotice tells the owner so, as the first line of the reply.
const localTurnsNotice = "Earlier answers from the local model were not sent to this model: they may quote what you keep on this Mac."

// LocalTurnsLeftOut is that line for a chat with no saved turns.
const LocalTurnsLeftOut = localTurnsNotice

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

// LeavesOutLocalTurns reports what LeaveOutLocalTurns set for conversation id:
// true = its next turn goes to a model elsewhere while a source is kept on this
// Mac, so what is joined to the turn may hold no raw text either.
func LeavesOutLocalTurns(id int64) bool { return leavesOutLocalTurns(id) }

// OnThisMac is c for a model on this Mac: with its LocalText.
func (c Command) OnThisMac() Command {
	if c.LocalText != "" {
		c.Text = c.LocalText
	}
	return c
}

// HasAnswer reports whether a reply's text holds a word of the model: the
// notice about turns left out comes before the model runs.
func HasAnswer(text string) bool {
	text = strings.TrimSpace(text)
	return text != "" && text != localTurnsNotice
}

func messageAuthor(m db.ChatMessage) (role, provider string) { return m.Role, m.Provider }

// replayable is hist as conversation id's replays show it.
func replayable(id int64, hist []db.ChatMessage) []db.ChatMessage {
	if !leavesOutLocalTurns(id) {
		return hist
	}
	return db.WithoutLocalTurns(hist, messageAuthor)
}

// WithoutLocalRows is an embedded chat's rows as conversation id's replays show
// them.
func WithoutLocalRows(id int64, rows []EmbeddedReplayRow) []EmbeddedReplayRow {
	if !leavesOutLocalTurns(id) {
		return rows
	}
	return db.WithoutLocalTurns(rows, func(r EmbeddedReplayRow) (role, provider string) { return r.Role, r.Provider })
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
		if db.LocalChatReply(m.Role, m.Provider) {
			return localTurnsNotice, nil
		}
		if strings.Contains(m.Text, localTurnsNotice) {
			return "", nil
		}
	}
	return "", nil
}
