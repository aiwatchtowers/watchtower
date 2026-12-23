package tower

import (
	"context"
	"encoding/json"
	"errors"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// errPressBegun is what Write returns to a guarded handler when this host
// already holds a begun row of the call's press: another delivery of it
// began and may be acting, so the write rolled back and Call answers
// unknown.
var errPressBegun = errors.New("tower: another delivery of the press began")

// otherActionSentence refuses a press id that names another command,
// target or verb than the call's (only a phone bug sends one).
const otherActionSentence = "The press id belongs to another action."

// pressFound is what the rows of a press say about a call of it.
type pressFound int

const (
	pressNone  pressFound = iota // no row, or only void ones: go on
	pressOther                   // a row of another command, target or verb
	pressDone                    // a done row: its result is the answer
	pressBegun                   // a begun row and no done one
)

// findPress reads recs, every host's rows of k's press id: another action
// first, then done over begun across the hosts. result is the done row's.
func findPress(recs []db.PressRecord, k db.PressKey) (found pressFound, result string) {
	for _, r := range recs {
		if r.Command != k.Command || r.Target != k.Target || r.Verb != k.Verb {
			return pressOther, ""
		}
	}
	for _, r := range recs {
		if r.State == "done" {
			return pressDone, r.ResultJSON
		}
	}
	for _, r := range recs {
		if r.State == "begun" {
			return pressBegun, ""
		}
	}
	return pressNone, ""
}

// pressAnswer answers a call of c.press from the press's rows on either
// host, before the lease check (a read, so a non-holder answers too):
// another action is refused unsupported, a done press answers its stored
// result, a begun one unknown. false: no row decides, the call goes on.
func (t *Tower) pressAnswer(ctx context.Context, resp api.Response, c *Ctx) (api.Response, bool) {
	recs, err := t.db.PressRecords(ctx, c.press.PressID)
	if err != nil {
		return t.fail(resp, c.command, err), true
	}
	switch found, result := findPress(recs, *c.press); found {
	case pressOther:
		return refused(resp, api.CodeUnsupported, otherActionSentence), true
	case pressDone:
		return ok(resp, json.RawMessage(result)), true
	case pressBegun:
		return unknown(resp), true
	default:
		return resp, false
	}
}
