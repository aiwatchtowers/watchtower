package agentbrowser

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"

	"watchtower/internal/db"
)

// The allowlist: a grant names domains, and the browser may be on a page
// of one of them or of a subdomain, nowhere else. The checks here refuse a
// URL before anything reaches the Desktop, whose engine is the boundary for
// what the page itself loads and where it goes. See "The domain boundary" in
// docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md.

// blankPage is the one non-http(s) page a tab may show.
const blankPage = "about:blank"

// grantDomain is d as a grant stores it: trimmed, a scheme, path, port or
// leading "*." dropped (an owner may paste a URL or a wildcard into
// "Other"), then keyed like browser_logins (db.BrowserDomain). A public
// suffix ("com", "co.uk", "localhost") or a single label is refused: it
// would grant every site under it. So is an IP address or a name whose
// last label is all digits ("1.2.3.4", "2.3.4"): a suffix match on it
// ("x.2.3.4") is no site boundary.
func grantDomain(d string) (string, error) {
	s := strings.TrimSpace(d)
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" {
			return "", fmt.Errorf("%q is not a domain", d)
		}
		s = u.Hostname()
	} else if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "*."), ".")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	key, err := db.BrowserDomain(s)
	if err != nil {
		return "", fmt.Errorf("%q is not a domain", d)
	}
	if net.ParseIP(key) != nil || numericLabel(key[strings.LastIndexByte(key, '.')+1:]) {
		return "", fmt.Errorf("%q is an IP address, not a domain", d)
	}
	if !strings.Contains(key, ".") {
		return "", fmt.Errorf("%q is not a registrable domain", d)
	}
	if ps, icann := publicsuffix.PublicSuffix(key); ps == key {
		if !icann {
			// The list's private section: a hosting service's shared
			// suffix (github.io), whose subdomains are separate sites.
			return "", fmt.Errorf("%s is a shared-hosting suffix: grant the site's own subdomain", key)
		}
		return "", fmt.Errorf("%q is a public suffix, not a site", d)
	}
	return key, nil
}

// numericLabel reports whether label is all ASCII digits (and not empty).
func numericLabel(label string) bool {
	if label == "" {
		return false
	}
	for _, r := range label {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// grantDomains keys every domain (grantDomain), drops repeats and keeps
// the order; the first bad one is the error.
func grantDomains(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, d := range in {
		k, err := grantDomain(d)
		if err != nil {
			return nil, err
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out, nil
}

// DomainAllowed reports whether host is one of domains (grant keys) or a
// subdomain of one: "app.example.com" is under "example.com",
// "notexample.com" is not. The host is keyed the same way first (case,
// IDNA, a trailing dot, a port); a host that does not key is refused.
// It reads names only: a URL's port is urlAllowed's check.
func DomainAllowed(host string, domains []string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	key, err := db.BrowserDomain(host)
	if err != nil || key == "" {
		return false
	}
	for _, d := range domains {
		if key == d || strings.HasSuffix(key, "."+d) {
			return true
		}
	}
	return false
}

// urlAllowed reports whether a tab may show raw under the grant: exactly
// about:blank, or an http(s) URL on its scheme's default port whose host
// DomainAllowed takes ("https://example.com" is port 443 only). "" (a URL that
// could not be read) is off the grant: fail closed.
func urlAllowed(raw string, domains []string) bool {
	if raw == blankPage {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	port, web := defaultPort[u.Scheme] // http(s) only
	if !web {
		return false
	}
	if p := u.Port(); p != "" && p != port {
		return false
	}
	return DomainAllowed(u.Hostname(), domains)
}

var defaultPort = map[string]string{"http": "80", "https": "443"}

// hostOf names where raw points for an error or an audit row: its host,
// or its scheme for a URL without one ("data:", "file:"), never its path
// or query string. "" when raw is empty or does not parse.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if h := u.Hostname(); h != "" {
		return strings.ToLower(h)
	}
	if u.Scheme != "" {
		return strings.ToLower(u.Scheme) + ":"
	}
	return ""
}

// shownHost is hostOf for a message: "an unknown page" when it has none.
func shownHost(raw string) string {
	if h := hostOf(raw); h != "" {
		return h
	}
	return "an unknown page"
}

// navigateURL is the URL the open verb opens: raw, or "https://"+raw
// when the agent left the scheme out.
func navigateURL(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "://") {
		return s
	}
	lower := strings.ToLower(s)
	for _, scheme := range []string{"about:", "data:", "javascript:", "blob:", "file:", "chrome:"} {
		if strings.HasPrefix(lower, scheme) {
			return s // checked as is: off the grant but about:blank
		}
	}
	return "https://" + s
}
