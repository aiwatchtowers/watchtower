package agentbrowser

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FirefoxDir is Firefox's macOS data directory (the one holding
// profiles.ini) under the home directory home.
func FirefoxDir(home string) string {
	return filepath.Join(home, "Library", "Application Support", "Firefox")
}

// firefoxMillisFloor tells a millisecond expiry (newer Firefox) from a
// seconds one: 1e11 seconds is past the year 5000.
const firefoxMillisFloor = 100_000_000_000

// ImportFirefox reads the cookies of the granted domains from the default
// profile of the Firefox data directory root (FirefoxDir), through a temp
// copy of its cookies.sqlite that is removed on every path. Partitioned and
// container cookies (a non-empty originAttributes) are left out. No domains
// read nothing. On error the returned state is empty.
func ImportFirefox(ctx context.Context, root string, domains []string) (StorageState, error) {
	domains = normalizeDomains(domains)
	if len(domains) == 0 {
		return emptyState(), nil
	}
	profile, err := firefoxDefaultProfile(root)
	if err != nil {
		return emptyState(), err
	}
	path, cleanup, err := copyCookieDB(filepath.Join(profile, "cookies.sqlite"))
	if err != nil {
		return emptyState(), err
	}
	defer cleanup()
	db, err := openCookieCopy(path)
	if err != nil {
		return emptyState(), err
	}
	defer db.Close()

	st := emptyState()
	seen := make(map[int64]bool)
	for _, l := range hostLookups(domains) {
		if err := readFirefoxLookup(ctx, db, l, seen, &st); err != nil {
			return emptyState(), err
		}
	}
	return st, nil
}

// firefoxGrantQuery and firefoxParentQuery read a hostLookup's
// unpartitioned cookies.
const (
	firefoxColumns     = `SELECT id, name, value, host, path, expiry, isSecure, isHttpOnly, sameSite FROM moz_cookies `
	firefoxGrantQuery  = firefoxColumns + `WHERE originAttributes = '' AND (host = ? OR host = ? OR host LIKE ? ESCAPE '\') ORDER BY id`
	firefoxParentQuery = firefoxColumns + `WHERE originAttributes = '' AND host = ? ORDER BY id`
)

// readFirefoxLookup appends a lookup's cookies to st, skipping rows already
// in seen (a cookie an earlier lookup read).
func readFirefoxLookup(ctx context.Context, db *sql.DB, l hostLookup, seen map[int64]bool, st *StorageState) error {
	query := firefoxGrantQuery
	if l.parent {
		query = firefoxParentQuery
	}
	rows, err := db.QueryContext(ctx, query, l.args...)
	if err != nil {
		return fmt.Errorf("agentbrowser: reading Firefox cookies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c Cookie
		var id, expiry int64
		var sameSite int
		if err := rows.Scan(&id, &c.Name, &c.Value, &c.Domain, &c.Path, &expiry, &c.Secure, &c.HTTPOnly, &sameSite); err != nil {
			return fmt.Errorf("agentbrowser: reading a Firefox cookie: %w", err)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		switch {
		case expiry <= 0:
			c.Expires = -1
		case expiry >= firefoxMillisFloor:
			c.Expires = float64(expiry / 1000)
		default:
			c.Expires = float64(expiry)
		}
		c.SameSite = sameSiteFor(firefoxSameSite(sameSite), c.Secure)
		st.Cookies = append(st.Cookies, c)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("agentbrowser: reading Firefox cookies: %w", err)
	}
	return nil
}

// firefoxSameSite maps nsICookie's sameSite (0 none, 1 lax, 2 strict; any
// other value is unset) to Playwright's.
func firefoxSameSite(v int) string {
	switch v {
	case 0:
		return "None"
	case 2:
		return "Strict"
	default:
		return "Lax"
	}
}

// ErrFirefoxProfileAmbiguous is the error when profiles.ini's Install
// sections (one per Firefox installation) name different default profiles:
// the import cannot tell which one the owner uses.
var ErrFirefoxProfileAmbiguous = errors.New("agentbrowser: Firefox installations name different default profiles")

// firefoxDefaultProfile finds the default profile's directory in
// root/profiles.ini: the Install sections' Default (what Firefox itself
// opens; ErrFirefoxProfileAmbiguous when they differ), else the Profile section marked Default=1, else the only profile.
func firefoxDefaultProfile(root string) (string, error) {
	sections, err := readINI(filepath.Join(root, "profiles.ini"))
	if err != nil {
		return "", fmt.Errorf("agentbrowser: reading Firefox profiles.ini: %w", err)
	}
	resolve := func(p string, relative bool) string {
		if relative && !filepath.IsAbs(p) {
			return filepath.Join(root, filepath.FromSlash(p))
		}
		return p
	}
	var profiles []map[string]string
	installDefault := ""
	for _, s := range sections {
		if d := s.keys["Default"]; strings.HasPrefix(s.name, "Install") && d != "" {
			d = filepath.Clean(resolve(d, true))
			if installDefault != "" && installDefault != d {
				return "", ErrFirefoxProfileAmbiguous
			}
			installDefault = d
		}
		if strings.HasPrefix(s.name, "Profile") && s.keys["Path"] != "" {
			profiles = append(profiles, s.keys)
		}
	}
	if installDefault != "" {
		return installDefault, nil
	}
	for _, p := range profiles {
		if p["Default"] == "1" {
			return resolve(p["Path"], p["IsRelative"] != "0"), nil
		}
	}
	if len(profiles) == 1 {
		return resolve(profiles[0]["Path"], profiles[0]["IsRelative"] != "0"), nil
	}
	return "", errors.New("agentbrowser: Firefox profiles.ini names no default profile")
}

type iniSection struct {
	name string
	keys map[string]string
}

// readINI parses the simple key=value INI of profiles.ini, keeping the
// sections in file order.
func readINI(path string) ([]iniSection, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []iniSection
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			out = append(out, iniSection{name: line[1 : len(line)-1], keys: map[string]string{}})
		case len(out) > 0:
			if k, v, ok := strings.Cut(line, "="); ok {
				out[len(out)-1].keys[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
	}
	return out, sc.Err()
}
