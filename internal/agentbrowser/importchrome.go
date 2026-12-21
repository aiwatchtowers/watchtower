package agentbrowser

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1" //nolint:gosec // Chrome's macOS cookie key derivation is PBKDF2-HMAC-SHA1
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ChromeDir is Chrome's macOS user data directory under the home directory
// home.
func ChromeDir(home string) string {
	return filepath.Join(home, "Library", "Application Support", "Google", "Chrome")
}

// ErrUnknownCookieVersion is the error when a granted domain's cookie is
// encrypted with a scheme other than macOS's "v10": the whole import fails.
var ErrUnknownCookieVersion = errors.New("unknown Chrome cookie encryption version")

const (
	chromeSalt       = "saltysalt"
	chromeIterations = 1003
	chromeIV         = "                " // 16 spaces
	chromeV10        = "v10"
	// chromeHostPrefixVersion is the cookie DB meta version from which Chrome
	// prepends SHA-256(host_key) to each plaintext.
	chromeHostPrefixVersion = 24
	// chromeEpochOffset is the seconds from 1601-01-01 to 1970-01-01.
	chromeEpochOffset = 11644473600
)

// chromeKey derives Chrome's AES-128 cookie key from the Keychain password.
func chromeKey(password string) ([]byte, error) {
	key, err := pbkdf2.Key(sha1.New, password, []byte(chromeSalt), chromeIterations, aes.BlockSize)
	if err != nil {
		return nil, fmt.Errorf("agentbrowser: deriving the Chrome cookie key: %w", err)
	}
	return key, nil
}

// chromeRaw is a cookie row before decryption.
type chromeRaw struct {
	cookie    Cookie
	encrypted []byte
}

// chromeProfile is the directory name of the profile Chrome used last, from
// root's Local State. A missing or malformed Local State, or a name that is
// not a plain directory name, is "Default". A Local State that cannot be read
// is an error: macOS refuses all of Chrome's folder at once.
func chromeProfile(root string) (string, error) {
	const fallback = "Default"
	raw, err := os.ReadFile(filepath.Join(root, "Local State"))
	if errors.Is(err, fs.ErrNotExist) {
		return fallback, nil
	}
	if err != nil {
		return "", fmt.Errorf("agentbrowser: reading Chrome's Local State: %w", err)
	}
	var state struct {
		Profile struct {
			LastUsed string `json:"last_used"`
		} `json:"profile"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return fallback, nil //nolint:nilerr // a malformed Local State names no profile
	}
	name := state.Profile.LastUsed
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
		return fallback, nil
	}
	return name, nil
}

// ImportChrome reads the cookies of the granted domains from the profile
// used last (chromeProfile) under Chrome's user data directory root
// (ChromeDir), through a temp copy of its Cookies database that is removed on
// every path. The Keychain is asked only when a granted row is encrypted; its
// refusal is ErrKeychainRefused, a non-"v10" value ErrUnknownCookieVersion.
// Partitioned cookies (a non-empty top_frame_site_key) are left out. No
// domains read nothing. On error the returned state is empty.
func ImportChrome(ctx context.Context, root string, kc Keychain, domains []string) (StorageState, error) {
	domains = normalizeDomains(domains)
	if len(domains) == 0 {
		return emptyState(), nil
	}
	profile, err := chromeProfile(root)
	if err != nil {
		return emptyState(), err
	}
	path, cleanup, err := copyCookieDB(filepath.Join(root, profile, "Cookies"))
	if err != nil {
		return emptyState(), err
	}
	defer cleanup()
	db, err := openCookieCopy(path)
	if err != nil {
		return emptyState(), err
	}
	defer db.Close()

	version, err := chromeMetaVersion(ctx, db)
	if err != nil {
		return emptyState(), err
	}
	raws, err := readChromeRows(ctx, db, domains)
	if err != nil {
		return emptyState(), err
	}

	var key []byte
	st := emptyState()
	for i, r := range raws {
		c := r.cookie
		if len(r.encrypted) > 0 {
			if !bytes.HasPrefix(r.encrypted, []byte(chromeV10)) {
				return emptyState(), fmt.Errorf("agentbrowser: Chrome cookie %d: %w", i, ErrUnknownCookieVersion)
			}
			if key == nil {
				pw, err := kc.ChromePassword(ctx)
				if err != nil {
					return emptyState(), err
				}
				if key, err = chromeKey(pw); err != nil {
					return emptyState(), err
				}
			}
			plain, err := decryptChromeV10(key, r.encrypted[len(chromeV10):])
			if err != nil {
				return emptyState(), fmt.Errorf("agentbrowser: decrypting Chrome cookie %d: %w", i, err)
			}
			if version >= chromeHostPrefixVersion {
				h := sha256.Sum256([]byte(c.Domain))
				if len(plain) < len(h) || subtle.ConstantTimeCompare(plain[:len(h)], h[:]) != 1 {
					return emptyState(), fmt.Errorf("agentbrowser: Chrome cookie %d: host prefix does not match", i)
				}
				plain = plain[len(h):]
			}
			c.Value = string(plain)
		}
		st.Cookies = append(st.Cookies, c)
	}
	return st, nil
}

// chromeMetaVersion reads the cookie database's schema version.
func chromeMetaVersion(ctx context.Context, db *sql.DB) (int, error) {
	var v string
	if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'version'`).Scan(&v); err != nil {
		return 0, fmt.Errorf("agentbrowser: reading the Chrome cookie database version: %w", err)
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("agentbrowser: Chrome cookie database version %q: %w", v, err)
	}
	return n, nil
}

// chromeGrantQuery and chromeParentQuery read a hostLookup's unpartitioned
// cookies; the values stay encrypted.
const (
	chromeColumns = `SELECT rowid, name, value, encrypted_value, host_key, path, expires_utc,
	has_expires, is_persistent, is_secure, is_httponly, samesite FROM cookies `
	chromeGrantQuery  = chromeColumns + `WHERE top_frame_site_key = '' AND (host_key = ? OR host_key = ? OR host_key LIKE ? ESCAPE '\') ORDER BY rowid`
	chromeParentQuery = chromeColumns + `WHERE top_frame_site_key = '' AND host_key = ? ORDER BY rowid`
)

// readChromeRows reads the granted domains' cookie rows, each once.
func readChromeRows(ctx context.Context, db *sql.DB, domains []string) ([]chromeRaw, error) {
	var out []chromeRaw
	seen := make(map[int64]bool)
	for _, l := range hostLookups(domains) {
		var err error
		if out, err = readChromeLookup(ctx, db, l, seen, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readChromeLookup(ctx context.Context, db *sql.DB, l hostLookup, seen map[int64]bool, out []chromeRaw) ([]chromeRaw, error) {
	query := chromeGrantQuery
	if l.parent {
		query = chromeParentQuery
	}
	rows, err := db.QueryContext(ctx, query, l.args...)
	if err != nil {
		return nil, fmt.Errorf("agentbrowser: reading Chrome cookies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r chromeRaw
		var rowid, expiresUTC int64
		var hasExpires, persistent bool
		var sameSite int
		if err := rows.Scan(&rowid, &r.cookie.Name, &r.cookie.Value, &r.encrypted, &r.cookie.Domain, &r.cookie.Path,
			&expiresUTC, &hasExpires, &persistent, &r.cookie.Secure, &r.cookie.HTTPOnly, &sameSite); err != nil {
			return nil, fmt.Errorf("agentbrowser: reading a Chrome cookie: %w", err)
		}
		if seen[rowid] {
			continue
		}
		seen[rowid] = true
		r.cookie.Expires = -1
		if hasExpires && persistent && expiresUTC > 0 {
			r.cookie.Expires = float64(expiresUTC/1_000_000 - chromeEpochOffset)
		}
		r.cookie.SameSite = sameSiteFor(chromeSameSite(sameSite), r.cookie.Secure)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agentbrowser: reading Chrome cookies: %w", err)
	}
	return out, nil
}

// chromeSameSite maps Chrome's samesite column (-1 unspecified, 0 no
// restriction, 1 lax, 2 strict) to Playwright's; unspecified is "Lax".
func chromeSameSite(v int) string {
	switch v {
	case 0:
		return "None"
	case 2:
		return "Strict"
	default:
		return "Lax"
	}
}

// decryptChromeV10 decrypts a "v10" value (prefix already cut): AES-128-CBC
// with a 16-space IV and PKCS7 padding.
func decryptChromeV10(key, data []byte) ([]byte, error) {
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, errors.New("ciphertext is not a whole number of blocks")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, []byte(chromeIV)).CryptBlocks(plain, data)
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("bad padding")
	}
	for _, b := range plain[len(plain)-pad:] {
		if int(b) != pad {
			return nil, errors.New("bad padding")
		}
	}
	return plain[:len(plain)-pad], nil
}
