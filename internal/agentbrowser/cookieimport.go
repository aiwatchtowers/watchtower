package agentbrowser

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "watchtower/internal/sqlcipher" // the sqlite3 driver; browser cookie files are plain SQLite
)

// copyCookieDB copies a browser's cookie database (and its -wal, when
// present) into a fresh private temp directory: the running browser holds
// the original locked. cleanup removes the copy; on error nothing is left.
func copyCookieDB(src string) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "wt-browser-cookies-*")
	if err != nil {
		return "", nil, fmt.Errorf("agentbrowser: temp dir for a cookie copy: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(dir) } // best effort: a private 0700 dir under TMPDIR
	path = filepath.Join(dir, filepath.Base(src))
	if err := copyFile(src, path); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("agentbrowser: copying the cookie database: %w", err)
	}
	if err := copyFile(src+"-wal", path+"-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		cleanup()
		return "", nil, fmt.Errorf("agentbrowser: copying the cookie database's wal: %w", err)
	}
	return path, cleanup, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close() // the copy error is the one to report
		return err
	}
	return out.Close()
}

// openCookieCopy opens a copy made by copyCookieDB. It is opened read-write
// so SQLite can replay the copied -wal; the copy is ours and thrown away.
func openCookieCopy(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", "file:"+(&url.URL{Path: path}).EscapedPath())
	if err != nil {
		return nil, fmt.Errorf("agentbrowser: opening the cookie copy: %w", err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// normalizeDomains lowercases the granted domains, strips a leading dot and
// drops empty and repeated ones.
func normalizeDomains(domains []string) []string {
	out := make([]string, 0, len(domains))
	seen := make(map[string]bool, len(domains))
	for _, d := range domains {
		d = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), ".")
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// hostArgs are the arguments of a query's host clause (see firefoxQuery):
// a cookie belongs to domain when its host, leading dot stripped, equals the
// domain or ends with "."+domain.
func hostArgs(domain string) []any {
	return []any{domain, "." + domain, "%." + escapeLike(domain)}
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// sameSiteFor keeps a SameSite value Chromium accepts: "None" without Secure
// is rejected, so such a cookie is loaded as "Lax" (Chromium's default).
func sameSiteFor(sameSite string, secure bool) string {
	if sameSite == "None" && !secure {
		return "Lax"
	}
	return sameSite
}

func emptyState() StorageState {
	return StorageState{Cookies: []Cookie{}, Origins: []Origin{}}
}
