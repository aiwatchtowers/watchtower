package db

import (
	"database/sql"
	"fmt"
	"sync"
)

// coach_proposals stores a destination as a neutral pair (00265):
// destination plus the harness id that owns it, NULL for the destinations no
// harness owns. Go above this package and the coach's LLM tools keep the
// names they used before (claude_md_user, repo_agents_md, …); the codec
// internal/harness/all registers maps a name to its pair on every write and back on
// every read. db holds no harness names itself.

// CoachNeutralDestinations are the destinations no harness owns: stored
// with harness NULL under the same name.
var CoachNeutralDestinations = []string{"session", "procedure", "chat", "prompt_addition", "pack_overlay", "repo_workflow"}

// CoachDestinationCodec maps a coach destination name to its stored pair
// (Encode) and back (Decode). ok false = not a harness destination the
// registered harnesses know.
type CoachDestinationCodec struct {
	Encode func(name string) (dest, harness string, ok bool)
	Decode func(dest, harness string) (name string, ok bool)
}

var (
	coachCodecMu sync.RWMutex
	coachCodec   CoachDestinationCodec
)

// RegisterCoachDestinationCodec installs the codec (internal/harness/all's
// init, next to the kind validator).
// A later call replaces the earlier one.
func RegisterCoachDestinationCodec(c CoachDestinationCodec) {
	coachCodecMu.Lock()
	defer coachCodecMu.Unlock()
	coachCodec = c
}

func isCoachNeutral(name string) bool {
	for _, d := range CoachNeutralDestinations {
		if d == name {
			return true
		}
	}
	return false
}

// encodeCoachDestination is the stored pair of name. A neutral name is
// stored as itself with harness NULL; a harness name needs the codec, and
// one it does not know is refused so nothing writes a row no reader can
// name.
func encodeCoachDestination(name string) (string, sql.NullString, error) {
	if isCoachNeutral(name) {
		return name, sql.NullString{}, nil
	}
	coachCodecMu.RLock()
	enc := coachCodec.Encode
	coachCodecMu.RUnlock()
	if enc != nil {
		if dest, h, ok := enc(name); ok && h != "" {
			return dest, sql.NullString{String: h, Valid: true}, nil
		}
	}
	return "", sql.NullString{}, fmt.Errorf("unknown coach destination %q", name)
}

// CoachDestinationName is the name of a stored pair: the destination itself
// when harness is NULL, else the codec's name. A pair no registered harness
// knows (its module is gone) reads as "<destination>:<harness>", so a list
// still shows the row and the coach refuses to act on it as an unknown
// destination.
func CoachDestinationName(dest string, harness sql.NullString) string {
	if !harness.Valid {
		return dest
	}
	coachCodecMu.RLock()
	dec := coachCodec.Decode
	coachCodecMu.RUnlock()
	if dec != nil {
		if name, ok := dec(dest, harness.String); ok {
			return name
		}
	}
	return dest + ":" + harness.String
}
