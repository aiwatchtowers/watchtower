// Package linkrule normalizes host names. No production code calls it:
// Watchtower never opens a link from synced content (KB-04), so no URL rule
// lives here any more. It is kept so companybundle's tests can check that
// the link_deny_hosts a bundle accepts are already in normalized form. It
// is a leaf (the standard library and golang.org/x/net/idna only;
// TestLinkrule_IsLeaf).
package linkrule

import (
	"strings"

	"golang.org/x/net/idna"
)

// asciiHost lowercases and IDNA-converts a host (ideographic full stops count
// as dots), drops every trailing dot, and refuses an empty host or label.
func asciiHost(h string) (string, bool) {
	a, err := idna.Lookup.ToASCII(strings.ToLower(h))
	if err != nil {
		return "", false
	}
	a = strings.TrimRight(strings.ToLower(a), ".")
	if a == "" {
		return "", false
	}
	for _, l := range strings.Split(a, ".") {
		if l == "" {
			return "", false
		}
	}
	return a, true
}

// NormalizeHostSet builds a host set: lowercase, IDNA ASCII, no trailing
// dot. A plain ASCII DNS name IDNA refuses (an invalid xn-- label) is kept
// as given, lowercased, so a list never loses an entry over its spelling.
// Other hosts that do not normalize are dropped.
func NormalizeHostSet(hosts []string) map[string]bool {
	m := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if n, ok := asciiHost(h); ok {
			m[n] = true
		} else if n, ok := plainHost(h); ok {
			m[n] = true
		}
	}
	return m
}

// plainHost lowercases h and drops its trailing dots; it reports false
// unless every label is non-empty letters, digits and hyphens.
func plainHost(h string) (string, bool) {
	h = strings.TrimRight(strings.ToLower(h), ".")
	if h == "" {
		return "", false
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || strings.Trim(l, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return "", false
		}
	}
	return h, true
}
