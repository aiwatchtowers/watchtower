package agentbrowser

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/publicsuffix"

	"watchtower/internal/db"
)

// The allowlist: a grant names domains, and the browser may be on a page
// of one of them or of a subdomain, nowhere else. --allowed-origins is not
// the boundary (it does not affect redirects); the server checks every
// tab's URL after every tool that reached the child. See "Allowlist" in
// docs/superpowers/specs/2026-12-12-agent-browser-design.md.

// blankPage is the one non-http(s) page a tab may show: the child opens it
// itself (its ensureTab opens about:blank when the last tab closed), and
// the server navigates an off-grant tab there.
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
// DomainAllowed takes — what the child's --allowed-origins lets through
// ("https://example.com" is port 443 only). "" (a URL the server could
// not read) is off the grant: fail closed.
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

// navigateURL is the URL browser_navigate opens: raw, or "https://"+raw
// when the agent left the scheme out (the child would add it too).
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

// allowedOrigins is the child's --allowed-origins for a grant: each
// domain's origins and its subdomains' (a defence in depth only; the
// server's URL check is the boundary).
func allowedOrigins(domains []string) []string {
	var out []string
	for _, d := range domains {
		out = append(out, "https://"+d, "http://"+d, "https://*."+d, "http://*."+d)
	}
	return out
}

// errOffGrant is a tab the layer could not bring back inside the grant:
// a session error, so the server stops the browser (fail closed).
var errOffGrant = errors.New("a tab stayed outside the grant after it was sent to about:blank")

// offGrant is the indices of the tabs outside the grant; nil when every
// tab is inside. An unknown tab list is the current tab ([]int{-1}).
func (l *Layer) offGrant() []int {
	if l.tabURLs == nil {
		return []int{-1}
	}
	var off []int
	for i, u := range l.tabURLs {
		if !l.allowed(u) {
			off = append(off, i)
		}
	}
	return off
}

// enforceGrant checks every tab of the last probe against the grant. A tab
// outside it (or a list it could not read) goes to about:blank, and the
// result names where it was (its host only, never the path or query); the
// audit records the call as failed. A tab that is still outside after
// that is errOffGrant. nil, nil when every tab is inside or there is no
// grant check; with every tab inside, the current tab's URL is the one a
// crash recovery returns to (l.verified). Runs under l.mu, after the probe.
func (l *Layer) enforceGrant(ctx context.Context) (*mcp.CallToolResult, error) {
	if l.allowed == nil {
		return nil, nil
	}
	off := l.offGrant()
	if off == nil {
		if l.url != "" {
			l.verified(l.url)
		}
		return nil, nil
	}
	where := "an unknown page"
	if off[0] >= 0 {
		where = shownHost(l.tabURLs[off[0]])
	}
	l.logf("%d tab(s) outside the grant: sending them to %s", len(off), blankPage)
	if err := l.blankTabs(ctx, off); err != nil {
		return nil, err
	}
	if err := l.probeURL(ctx); err != nil {
		return nil, err
	}
	if l.offGrant() != nil {
		l.logf("a tab stayed outside the grant")
		return nil, errOffGrant
	}
	return toolError(fmt.Sprintf("the browser reached %s, outside the domains the owner granted; the tab was sent to %s. "+
		"Ask for a new grant (browser_close, then browser_open) to go there.", where, blankPage)), nil
}

// blankTabs navigates each tab in off to about:blank (-1: the current
// tab) and reselects the tab that was current. A refusal is left for the
// probe after to judge; only a session error is returned.
func (l *Layer) blankTabs(ctx context.Context, off []int) error {
	blank := map[string]any{"url": blankPage}
	for _, i := range off {
		if i >= 0 {
			if _, err := l.c.Call(ctx, "browser_tabs", map[string]any{"action": "select", "index": i}); err != nil {
				return fmt.Errorf("browser_tabs: %w", err)
			}
		}
		if _, err := l.c.Call(ctx, NavigateTool, blank); err != nil {
			return fmt.Errorf("%s: %w", NavigateTool, err)
		}
	}
	if cur := l.current; cur >= 0 && off[len(off)-1] != cur {
		if _, err := l.c.Call(ctx, "browser_tabs", map[string]any{"action": "select", "index": cur}); err != nil {
			return fmt.Errorf("browser_tabs: %w", err)
		}
	}
	return nil
}

// CheckGrant probes the tabs and enforces the grant outside a tool: after
// a restart (the fresh browser went back to the last page, which a
// redirect may have left outside the grant). Same results as a tool's.
func (l *Layer) CheckGrant(ctx context.Context) (*mcp.CallToolResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.probeURL(ctx); err != nil {
		l.url, l.tabURLs, l.current = "", nil, -1
		return nil, err
	}
	return l.enforceGrant(ctx)
}
