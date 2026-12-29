package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/publicsuffix"

	"watchtower/internal/db"
)

// StorageState is Playwright's storageState JSON: the cookies and the
// origins' localStorage a browser context starts with.
type StorageState struct {
	Cookies []Cookie `json:"cookies"`
	Origins []Origin `json:"origins"`
}

// Cookie is one cookie of a StorageState. Expires is Unix seconds, -1 for a
// session cookie; SameSite is "Strict", "Lax" or "None".
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HTTPOnly bool    `json:"httpOnly"`
	Secure   bool    `json:"secure"`
	SameSite string  `json:"sameSite"`
}

// Origin is one origin's localStorage in a StorageState.
type Origin struct {
	Origin       string             `json:"origin"`
	LocalStorage []LocalStorageItem `json:"localStorage"`
}

// LocalStorageItem is one localStorage entry of an Origin.
type LocalStorageItem struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// cookieReader builds the cookies a grant starts with: the saved logins
// (browser_logins) and the import from the owner's own Chrome or Firefox.
type cookieReader struct {
	db            *db.DB
	logf          func(string, ...any)
	now           func() time.Time
	keychain      Keychain
	importChrome  func(ctx context.Context, k Keychain, domains []string) (StorageState, error)
	importFirefox func(ctx context.Context, domains []string) (StorageState, error)
}

// keychainDeadline bounds a cookie import: the Keychain prompt waits for
// the owner, and an import that outlives it continues without cookies,
// like a refusal.
const keychainDeadline = 60 * time.Second

// grantState is the storage state a grant starts with: the saved logins
// of its domains (unless it asked for none), merged with the chosen
// browser's cookies (an imported cookie wins over a saved one with the
// same name, domain and path), filtered to the granted domains. A failed
// read leaves its part out and says so; the browser still starts. loaded
// are the granted domains whose saved login it read (activeGrant.loaded):
// none for a grant with no cookies or a failed read; a domain whose row
// does not parse is left out. importFailed says the chosen browser gave
// no cookies.
func (s *cookieReader) grantState(ctx context.Context, d decision) (st StorageState, loaded map[string]bool, notes []string, importFailed bool) {
	st = emptyState()
	if d.cookies == cookiesNone {
		return st, nil, nil, false
	}
	loaded = map[string]bool{}
	logins, err := s.db.BrowserLoginsFor(ctx, d.domains)
	if err != nil {
		s.logf("reading saved logins: %v", err)
		notes = append(notes, "The saved logins could not be read; the browser starts without them.")
	} else {
		for _, dom := range d.domains {
			loaded[dom] = true
		}
	}
	// Rows overlap (example.com's row holds .example.com cookies, and so
	// does app.example.com's): merged oldest first, the newest row wins;
	// on a tie the later domain in name order, so the result never
	// depends on the read order.
	slices.SortStableFunc(logins, func(a, b db.BrowserLogin) int {
		if c := a.UpdatedAt.Compare(b.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Domain, b.Domain)
	})
	for _, l := range logins {
		var part StorageState
		if err := json.Unmarshal([]byte(l.StorageState), &part); err != nil {
			s.logf("saved login row does not parse (%d bytes): skipped", len(l.StorageState))
			delete(loaded, l.Domain)
			continue
		}
		st = mergeState(st, part)
	}
	if d.cookies == cookiesChrome || d.cookies == cookiesFirefox {
		imported, note := s.importCookies(ctx, d)
		if note != "" {
			notes, importFailed = append(notes, note), true
		}
		st = mergeState(st, imported)
	}
	return stateFor(st, d.domains), loaded, notes, importFailed
}

// importCookies reads the chosen browser's cookies of d's domains under
// keychainDeadline. A failure (a refused or unanswered Keychain, an
// unknown cookie format, files macOS does not let Watchtower read, a
// profile without cookies or one that cannot be read) is an empty state
// and a note naming the kind of failure only.
func (s *cookieReader) importCookies(ctx context.Context, d decision) (StorageState, string) {
	ctx, cancel := context.WithDeadline(ctx, s.now().Add(keychainDeadline))
	defer cancel()
	from := "Chrome"
	var st StorageState
	var err error
	if d.cookies == cookiesChrome {
		st, err = s.importChrome(ctx, s.keychain, d.domains)
	} else {
		from = "Firefox"
		st, err = s.importFirefox(ctx, d.domains)
	}
	if err == nil {
		return st, ""
	}
	var why string
	switch {
	case errors.Is(err, ErrKeychainRefused), ctx.Err() != nil:
		why = "the Keychain refused or did not answer in time"
	case errors.Is(err, ErrChromeKeyMissing):
		why = "Chrome's key is not in the Keychain"
	case errors.Is(err, ErrUnknownCookieVersion):
		why = "the cookies use a format this version does not read"
	case errors.Is(err, syscall.EPERM): // macOS's privacy refusal; a file mode is EACCES
		why = "macOS does not let Watchtower read its files; to allow it, turn on Watchtower in " +
			"System Settings → Privacy & Security → Full Disk Access, then grant the browser again"
	case errors.Is(err, fs.ErrNotExist):
		why = "no cookies file was found in its profile"
	default:
		why = "its profile could not be read"
	}
	s.logf("%s import failed: %s", from, why)
	return emptyState(), fmt.Sprintf("Cookies from %s were not imported (%s); the browser starts without them.", from, why)
}

// mergeState is a with b's cookies and origins added; b wins a cookie
// with the same name, domain and path, and an origin with the same URL.
func mergeState(a, b StorageState) StorageState {
	out := emptyState()
	type key struct{ name, domain, path string }
	at := map[key]int{}
	for _, c := range append(append([]Cookie(nil), a.Cookies...), b.Cookies...) {
		k := key{c.Name, c.Domain, c.Path}
		if i, ok := at[k]; ok {
			out.Cookies[i] = c
			continue
		}
		at[k] = len(out.Cookies)
		out.Cookies = append(out.Cookies, c)
	}
	origin := map[string]int{}
	for _, o := range append(append([]Origin(nil), a.Origins...), b.Origins...) {
		if i, ok := origin[o.Origin]; ok {
			out.Origins[i] = o
			continue
		}
		origin[o.Origin] = len(out.Origins)
		out.Origins = append(out.Origins, o)
	}
	return out
}

// stateFor is st cut to domains: a cookie a page of one of them gets (its
// domain is one of them or under one; or, for a domain cookie, a parent
// of one that is not a public suffix) and an origin on one of them.
func stateFor(st StorageState, domains []string) StorageState {
	out := emptyState()
	for _, c := range st.Cookies {
		if cookieFor(c.Domain, domains) {
			out.Cookies = append(out.Cookies, c)
		}
	}
	for _, o := range st.Origins {
		if o.Origin != blankPage && urlAllowed(o.Origin, domains) {
			out.Origins = append(out.Origins, o)
		}
	}
	return out
}

// cookieFor keeps the host-only distinction of a storage state: a domain
// without a leading dot is a host-only cookie, sent to that host alone,
// never to its subdomains; a parent's goes only as a domain cookie.
func cookieFor(cookieDomain string, domains []string) bool {
	hostOnly := !strings.HasPrefix(cookieDomain, ".")
	cd, err := db.BrowserDomain(strings.TrimPrefix(cookieDomain, "."))
	if err != nil || cd == "" {
		return false
	}
	if DomainAllowed(cd, domains) {
		return true
	}
	if hostOnly {
		return false
	}
	if ps, _ := publicsuffix.PublicSuffix(cd); ps == cd {
		return false
	}
	for _, d := range domains {
		if strings.HasSuffix(d, "."+cd) {
			return true
		}
	}
	return false
}

// loginRow is domain's part of st as its browser_logins row.
func loginRow(domain string, st StorageState, source string, at time.Time) (db.BrowserLogin, error) {
	part, err := json.Marshal(stateFor(st, []string{domain}))
	if err != nil {
		return db.BrowserLogin{}, err
	}
	return db.BrowserLogin{Domain: domain, StorageState: string(part), Source: source, UpdatedAt: at}, nil
}
