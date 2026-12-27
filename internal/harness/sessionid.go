package harness

import (
	"crypto/rand"
	"strings"

	"watchtower/internal/terminal"
)

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// Valid reports whether id has the format exactly.
func (f SessionIDFormat) Valid(id string) bool {
	rest, ok := strings.CutPrefix(id, f.Prefix)
	if !ok || len(rest) != f.Random {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if strings.IndexByte(base62, rest[i]) < 0 {
			return false
		}
	}
	return true
}

// New is a fresh random id of the format.
func (f SessionIDFormat) New() string {
	out := make([]byte, 0, f.Random)
	buf := make([]byte, 2*f.Random)
	for len(out) < f.Random {
		_, _ = rand.Read(buf) // never fails (crypto/rand)
		for _, b := range buf {
			// Only a whole multiple of 62 is used, so every character is as likely.
			if b < 4*62 && len(out) < f.Random {
				out = append(out, base62[b%62])
			}
		}
	}
	return f.Prefix + string(out)
}

// SessionIDFormatOf is the session id format of agent id's module; nil when
// it is a UUID, and for an unknown agent.
func SessionIDFormatOf(id ID) *SessionIDFormat {
	h, err := Lookup(id)
	if err != nil {
		return nil
	}
	p, ok := As[Presenter](h)
	if !ok || p.Presentation().Session == nil {
		return nil
	}
	return p.Presentation().Session.SessionID
}

// ValidSessionID reports whether id is a session id of agent: its module's
// own format, else a lowercase canonical UUID. An id goes into shell
// commands and paths, so nothing looser is ever accepted.
func ValidSessionID(agent ID, id string) bool {
	if f := SessionIDFormatOf(agent); f != nil {
		return f.Valid(id)
	}
	return terminal.IsSessionID(id)
}
