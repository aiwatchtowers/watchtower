package link

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// PhoneGrants is what the owner lets a phone do, chosen before Link: the
// starting values of a sas line and the choice of a confirm (#3547).
type PhoneGrants struct {
	Chat          bool `json:"chat"`
	Typing        bool `json:"typing"`
	StartSessions bool `json:"start_sessions"`
	Permissions   bool `json:"permissions"`
}

// UnmarshalJSON refuses an object with a missing or null key: a switch the
// caller did not name is never read as off, or as on.
func (g *PhoneGrants) UnmarshalJSON(b []byte) error {
	var in struct {
		Chat          *bool `json:"chat"`
		Typing        *bool `json:"typing"`
		StartSessions *bool `json:"start_sessions"`
		Permissions   *bool `json:"permissions"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	if in.Chat == nil || in.Typing == nil || in.StartSessions == nil || in.Permissions == nil {
		return errors.New("grants need chat, typing, start_sessions and permissions")
	}
	*g = PhoneGrants{Chat: *in.Chat, Typing: *in.Typing, StartSessions: *in.StartSessions, Permissions: *in.Permissions}
	return nil
}

// ErrStartNeedsTyping refuses grants that let a phone start sessions but not
// type into them (#565); nothing changed, the request waits.
var ErrStartNeedsTyping = errors.New("starting sessions needs typing")

// startGrantsTx is what device may do if the owner changes nothing: its
// stored grants (starting sessions only with typing, as a session_start
// needs both), or a new phone's: chat alone.
func startGrantsTx(tx *sql.Tx, device string) (g PhoneGrants, linkedBefore bool, err error) {
	err = tx.QueryRow(`SELECT chat_allowed, typing_allowed, start_sessions_granted AND typing_allowed, permissions_allowed
		FROM devices WHERE device_id = ? COLLATE NOCASE`, device).
		Scan(&g.Chat, &g.Typing, &g.StartSessions, &g.Permissions)
	if errors.Is(err, sql.ErrNoRows) {
		return PhoneGrants{Chat: true}, false, nil
	}
	if err != nil {
		return PhoneGrants{}, false, fmt.Errorf("reading a phone's grants: %w", err)
	}
	return g, true, nil
}

// saveGrantsTx writes the owner's choice g to the row of device, which
// linkPending wrote in the same tx (a re-link's row still has the old
// grants). typingTaken: the phone could type and no longer can. The stored
// permission request is the old link's, so it is forgotten: Center.rewrite
// would read the phone's first record without one as a withdrawal and take
// the grant away. typing_requested is the new hello's own.
func saveGrantsTx(tx *sql.Tx, device string, g PhoneGrants, now time.Time) (typingTaken bool, err error) {
	var typed bool
	if err := tx.QueryRow(`SELECT typing_allowed FROM devices WHERE device_id = ? COLLATE NOCASE`, device).Scan(&typed); err != nil {
		return false, fmt.Errorf("reading a phone's typing grant: %w", err)
	}
	if _, err := tx.Exec(`UPDATE devices SET chat_allowed = ?, typing_allowed = ?, start_sessions_granted = ?,
		permissions_allowed = ?, permissions_requested = 0, decided_at = ? WHERE device_id = ? COLLATE NOCASE`,
		g.Chat, g.Typing, g.StartSessions, g.Permissions, secs(now), device); err != nil {
		return false, fmt.Errorf("saving a phone's grants: %w", err)
	}
	return typed && !g.Typing, nil
}
