package acpkit

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// minSecret leaves short values ("1", "true") in the text: they hide
// nothing and would tear every message apart.
const minSecret = 6

var (
	credentialName = regexp.MustCompile(`(?i)key|token|secret|pass|auth|credential|cookie`)
	urlUserinfo    = regexp.MustCompile(`://([^/\s]*)@`)
	urlParameter   = regexp.MustCompile(`[?&]([^=&#\s]+)=([^&#\s]+)`)
)

// redactor takes the secrets the agent was given out of the text it wrote.
// It is best effort: it knows the usual spellings of each secret and of its
// parts, not every way an agent can rewrite one.
type redactor struct {
	mu      sync.Mutex
	secrets []string // longest first: one inside another must not leave its rest
}

// addEnv takes the secret of one NAME=value: the value when the name says it
// is a credential, else the credentials of the URLs in it: the userinfo and the
// parameters with such a name. The rest (home, user, language, paths) stays
// readable.
func (r *redactor) addEnv(kv string) {
	name, v, _ := strings.Cut(kv, "=")
	switch {
	case !credentialName.MatchString(name):
		for _, m := range urlUserinfo.FindAllStringSubmatch(v, -1) {
			_, password, ok := strings.Cut(m[1], ":")
			if !ok {
				password = m[1] // a token alone
			}
			r.add(password)
		}
		for _, m := range urlParameter.FindAllStringSubmatch(v, -1) {
			if credentialName.MatchString(m[1]) {
				r.add(m[2])
			}
		}
	case strings.HasPrefix(v, "/"): // most likely a file: its folders are no secret
		r.add(v)
	default:
		r.addValue(v)
	}
}

// addValue takes v whole and in the parts an agent may quote alone:
// "Bearer x", "--key=x", "Name:x", "user:x@host", "https://host/x?k=x",
// "sid=x; y=z", {"key":"x"}.
func (r *redactor) addValue(v string) {
	r.add(v)
	for _, part := range strings.FieldsFunc(v, func(c rune) bool { return strings.ContainsRune(" =&?:/@,;\"'`{}[]", c) }) {
		r.add(part)
	}
}

// add takes one secret in its plain, URL and JSON spellings.
func (r *redactor) add(v string) {
	spellings := []string{v, url.QueryEscape(v), url.PathEscape(v), quoted(v, false), quoted(v, true)}
	if decoded, err := url.PathUnescape(v); err == nil {
		spellings = append(spellings, decoded)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range spellings {
		if len(v) >= minSecret && len(s) >= minSecret && !slices.Contains(r.secrets, s) {
			r.secrets = append(r.secrets, s)
		}
	}
	slices.SortStableFunc(r.secrets, func(a, b string) int { return len(b) - len(a) })
}

// quoted is v as it stands between the quotes of a JSON string.
func quoted(v string, escapeHTML bool) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(escapeHTML)
	_ = enc.Encode(v) // a string always encodes
	return strings.TrimSuffix(strings.TrimPrefix(b.String(), `"`), "\"\n")
}

// redact hides the secrets in s. cutStart and cutEnd say that s was cut out
// of a longer text there: a part of a secret at the cut goes too.
func (r *redactor) redact(s string, cutStart, cutEnd bool) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cutEnd {
		s = s[:len(s)-r.partAtCut(func(v string, n int) bool { return strings.HasSuffix(s, v[:n]) })]
	}
	if cutStart {
		s = s[r.partAtCut(func(v string, n int) bool { return strings.HasPrefix(s, v[len(v)-n:]) }):]
	}
	for _, v := range r.secrets {
		s = strings.ReplaceAll(s, v, "[redacted]")
	}
	return s
}

// partAtCut is the length of the longest part of a secret that matches at
// the cut.
func (r *redactor) partAtCut(matches func(v string, n int) bool) int {
	longest := 0
	for _, v := range r.secrets {
		for n := len(v); n > longest; n-- {
			if matches(v, n) {
				longest = n
			}
		}
	}
	return longest
}
