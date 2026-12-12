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

	"golang.org/x/net/publicsuffix"

	"watchtower/internal/fsutil"
	_ "watchtower/internal/sqlcipher" // the sqlite3 driver; browser cookie files are plain SQLite
)

// afterCopyHook runs between copying a cookie database and checking that
// the source did not change meanwhile; tests set it to change the source.
var afterCopyHook = func(src string) {}

// copyCookieDB copies a browser's cookie database (and its -wal, when
// present) into a fresh private temp directory: the running browser may
// hold the original under an exclusive lock. The pair is a consistent
// snapshot only if neither file changed while it was copied, so the size
// and mtime of both are compared before and after; a change retries once,
// a second change fails. cleanup removes the copy; on error nothing is left.
func copyCookieDB(src string) (path string, cleanup func(), err error) {
	for attempt := 0; attempt < 2; attempt++ {
		before, err := statCookieDB(src)
		if err != nil {
			return "", nil, err
		}
		path, cleanup, err := copyCookieDBOnce(src)
		if err != nil {
			return "", nil, err
		}
		afterCopyHook(src)
		after, err := statCookieDB(src)
		if err != nil {
			cleanup()
			return "", nil, err
		}
		if before == after {
			return path, cleanup, nil
		}
		cleanup()
	}
	return "", nil, errors.New("agentbrowser: the cookie database kept changing while it was copied")
}

// fileStamp is a file's size and mtime; the zero value is a missing file.
type fileStamp struct {
	size    int64
	modTime int64
}

func stampOf(path string) (fileStamp, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fileStamp{}, nil
	}
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{size: fi.Size(), modTime: fi.ModTime().UnixNano()}, nil
}

// statCookieDB stamps the database and its -wal.
func statCookieDB(src string) ([2]fileStamp, error) {
	db, err := stampOf(src)
	if err != nil {
		return [2]fileStamp{}, fmt.Errorf("agentbrowser: checking the cookie database: %w", err)
	}
	wal, err := stampOf(src + "-wal")
	if err != nil {
		return [2]fileStamp{}, fmt.Errorf("agentbrowser: checking the cookie database's wal: %w", err)
	}
	return [2]fileStamp{db, wal}, nil
}

func copyCookieDBOnce(src string) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", fsutil.BrowserCookieCopyPrefix+"*")
	if err != nil {
		return "", nil, fmt.Errorf("agentbrowser: temp dir for a cookie copy: %w", err)
	}
	// The hold keeps another process's stale-temp sweep off a live copy: an
	// import can wait on the Keychain prompt for longer than the sweep's age.
	release, err := fsutil.HoldTempHome(dir)
	if err != nil {
		_ = os.RemoveAll(dir) // best effort: a private 0700 dir; the sweep removes a leftover
		return "", nil, fmt.Errorf("agentbrowser: holding the cookie copy: %w", err)
	}
	cleanup = func() {
		_ = os.RemoveAll(dir) // best effort, as above
		release()
	}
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

// hostLookup is one query of a cookie import. A grant lookup (args: the
// domain, "."+domain and a LIKE suffix) reads the cookies of a granted
// domain and its subdomains; a parent lookup (args: "."+parent) reads the
// domain cookies of a parent the browser would send to the granted host
// too (RFC 6265 domain-match) — never the parent's host-only cookies.
type hostLookup struct {
	parent bool
	args   []any
}

// hostLookups are the lookups for the granted domains, grants first.
func hostLookups(domains []string) []hostLookup {
	var out []hostLookup
	for _, d := range domains {
		out = append(out, hostLookup{args: []any{d, "." + d, "%." + escapeLike(d)}})
	}
	for _, d := range domains {
		for _, p := range parentDomains(d) {
			out = append(out, hostLookup{parent: true, args: []any{"." + p}})
		}
	}
	return out
}

// parentDomains are the domains strictly above host up to its registrable
// domain (eTLD+1), nearest first; none for a registrable domain or a public
// suffix.
func parentDomains(host string) []string {
	reg, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || reg == host {
		return nil
	}
	var out []string
	for d := host; d != reg; {
		_, rest, ok := strings.Cut(d, ".")
		if !ok {
			break
		}
		d = rest
		out = append(out, d)
	}
	return out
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
