package dbkey

import (
	"encoding/base32"
	"fmt"
	"io"
)

// phraseLen is a normalized recovery phrase's length: 24 base32 characters,
// 15 random bytes (120 bits).
const phraseLen = 24

// phraseGroup is how many characters one dash-separated group shows.
const phraseGroup = 4

// NewPhrase draws 15 bytes from r and returns them as 24 RFC 4648 base32
// characters in six groups of four joined by "-". The caller owns the slice
// and zeroes it after use.
func NewPhrase(r io.Reader) ([]byte, error) {
	var raw [15]byte
	defer clear(raw[:])
	if _, err := io.ReadFull(r, raw[:]); err != nil {
		return nil, fmt.Errorf("dbkey: random phrase: %w", err)
	}
	var enc [phraseLen]byte
	defer clear(enc[:])
	base32.StdEncoding.Encode(enc[:], raw[:])
	out := make([]byte, 0, phraseLen+phraseLen/phraseGroup-1)
	for i := 0; i < phraseLen; i += phraseGroup {
		if i > 0 {
			out = append(out, '-')
		}
		out = append(out, enc[i:i+phraseGroup]...)
	}
	return out, nil
}

// NormalizePhrase drops spaces, tabs and dashes, uppercases, and returns the
// 24 characters of A–Z and 2–7 that must remain; anything else is
// ErrNotAPhrase. The error never carries the input. The caller owns (and
// zeroes) the returned slice; in is left as it is.
func NormalizePhrase(in []byte) ([]byte, error) {
	out := make([]byte, 0, phraseLen)
	for _, c := range in {
		switch {
		case c == ' ', c == '\t', c == '-':
			continue
		case c >= 'a' && c <= 'z':
			c -= 'a' - 'A'
		case c >= 'A' && c <= 'Z', c >= '2' && c <= '7':
		default:
			clear(out)
			return nil, ErrNotAPhrase
		}
		if len(out) == phraseLen {
			clear(out)
			return nil, ErrNotAPhrase
		}
		out = append(out, c)
	}
	if len(out) != phraseLen {
		clear(out)
		return nil, ErrNotAPhrase
	}
	return out, nil
}
