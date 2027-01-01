package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// What the twin reads of an ask, shared with the chat's answer_ask so that
// both judge one text.

// AskCheckText is an ask's text the hard limits are read from: title, summary
// and each question, one line each.
func AskCheckText(title, summary string, p asks.Payload) string {
	parts := []string{strings.TrimSpace(title), strings.TrimSpace(summary)}
	for _, q := range p.Questions {
		parts = append(parts, strings.TrimSpace(q.Question))
	}
	return strings.Join(parts, "\n")
}

// askFactText is what the contract detector reads of an ask: its raw fields,
// one line each — title, summary, changes, each question, option label and
// option description, each focus text. Wider than AskCheckText (options and
// changes are read: a contract they name is still a fact), and never the
// display text (AskSituation's " (recommended)" and ": " would read as
// clause breaks to ProtectedDoc's no-change rule).
func askFactText(ask db.OwnerAsk, p asks.Payload) string {
	lines := []string{ask.Title, ask.Summary, ask.Changes}
	for _, q := range p.Questions {
		lines = append(lines, q.Question)
		for _, o := range q.Options {
			lines = append(lines, o.Label, o.Description)
		}
	}
	for _, f := range p.Focus {
		lines = append(lines, f.Text)
	}
	return strings.Join(lines, "\n")
}

// AskLeftToOwner reports whether ask askID carries the twin's contract fact
// (askFact), with the line the twin reads: such an ask is the owner's to
// answer for a caller that has no model to weigh it. The inventory is the one
// of the folder the ask's session was started for; a folder that cannot be
// read runs the folder-free detection, as askFact does.
func AskLeftToOwner(ctx context.Context, d *db.DB, askID int64) (string, bool, error) {
	ask, err := d.GetOwnerAskByID(askID)
	if err != nil {
		return "", false, fmt.Errorf("reading ask #%d: %w", askID, err)
	}
	var p asks.Payload
	if err := json.Unmarshal([]byte(ask.Payload), &p); err != nil {
		return "", false, fmt.Errorf("ask #%d: its payload cannot be read: %w", askID, err)
	}
	dir, err := sessionInventoryDir(ctx, d, ask.WorkbenchID, ask.SessionID.Int64)
	unresolved := errors.Is(err, errDocFolderUnresolved)
	if unresolved {
		log.Printf("watchman: ask #%d: its session's folder cannot be read", askID)
	} else if err != nil {
		return "", false, fmt.Errorf("ask #%d: reading its session's folder: %w", askID, err)
	}
	fact := askFact(dir, !unresolved, askFactText(*ask, p))
	return fact, fact != "", nil
}
