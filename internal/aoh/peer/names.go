package peer

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The peer zone's record names (spec §6.3, §6.5). Names are zone-free; the
// zone is peer/<workspace link>.
const (
	LeaseName, ConfigName                                 = "lease", "config"
	PurgePrefix, ActionPrefix, OAuthPrefix, AppliedPrefix = "purge/", "act/", "oauth/", "applied/"
	MemPrefix, ReseedPrefix, KeyboxPrefix, RotatePrefix   = "mem/", "reseed/", "kb/", "rotate/"
	RemovedPrefix, MemManifestPrefix                      = "removed/", "mem/manifest/"
	JournalPrefix                                         = "jr/"
	NoAccountTag                                          = "none"
)

// ErrBadName is a journal record name that is not jr/<baseline>/<host>/<seq>/<tag>.
// The error never repeats the name (it carries a tag).
var ErrBadName = errors.New("peer: not a journal record name")

// JournalName is jr/<baseline>/<writer host>/<seq>/<acct tag> (§6.3
// "Layout"); an empty tag is NoAccountTag, the batch's rows that belong to
// no account. The writer host is in the name because both hosts ship their
// own seq 1, 2, … under one baseline.
func JournalName(baselineID, host string, seq uint64, acctTag string) string {
	if acctTag == "" {
		acctTag = NoAccountTag
	}
	return JournalPrefix + baselineID + "/" + host + "/" + strconv.FormatUint(seq, 10) + "/" + acctTag
}

// ParseJournalName reads a JournalName strictly: exactly five segments
// under jr/, a non-empty baseline and host without control characters,
// a canonical decimal seq (no sign, no leading zero), and a tag that is
// NoAccountTag or 32 lowercase hex characters. Whatever it accepts,
// JournalName writes back byte for byte.
func ParseJournalName(name string) (baselineID, host string, seq uint64, acctTag string, err error) {
	rest, ok := strings.CutPrefix(name, JournalPrefix)
	if !ok {
		return "", "", 0, "", fmt.Errorf("%w: no %s prefix", ErrBadName, JournalPrefix)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 {
		return "", "", 0, "", fmt.Errorf("%w: %d segments, want 5", ErrBadName, len(parts)+1)
	}
	if !validSegment(parts[0]) || !validSegment(parts[1]) {
		return "", "", 0, "", fmt.Errorf("%w: empty or unprintable baseline or host", ErrBadName)
	}
	s := parts[2]
	if s == "" || (len(s) > 1 && s[0] == '0') || strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", "", 0, "", fmt.Errorf("%w: seq is not a canonical decimal", ErrBadName)
	}
	seq, err = strconv.ParseUint(s, 10, 64)
	if err != nil {
		return "", "", 0, "", fmt.Errorf("%w: seq out of range", ErrBadName)
	}
	if parts[3] != NoAccountTag && !isAcctTag(parts[3]) {
		return "", "", 0, "", fmt.Errorf("%w: tag is neither %s nor 32 lowercase hex", ErrBadName, NoAccountTag)
	}
	return parts[0], parts[1], seq, parts[3], nil
}

// KeyboxName is kb/<member device>/<epoch>: the workspace key of epoch
// sealed (HPKE) to one member's hub-link key (§6.5 "Key delivery").
func KeyboxName(memberDeviceID string, epoch uint32) string {
	return KeyboxPrefix + memberDeviceID + "/" + strconv.FormatUint(uint64(epoch), 10)
}

// validSegment is non-empty, valid UTF-8, with no control character (the
// relay's tag rule; "/" cannot occur after the split).
func validSegment(s string) bool {
	return s != "" && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}

func isAcctTag(s string) bool {
	if len(s) != 2*acctTagBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
