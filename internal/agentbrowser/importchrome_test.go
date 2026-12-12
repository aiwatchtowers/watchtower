package agentbrowser

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const chromeSchema = `CREATE TABLE cookies (
	creation_utc INTEGER NOT NULL,
	host_key TEXT NOT NULL,
	top_frame_site_key TEXT NOT NULL,
	name TEXT NOT NULL,
	value TEXT NOT NULL,
	encrypted_value BLOB NOT NULL,
	path TEXT NOT NULL,
	expires_utc INTEGER NOT NULL,
	is_secure INTEGER NOT NULL,
	is_httponly INTEGER NOT NULL,
	last_access_utc INTEGER NOT NULL,
	has_expires INTEGER NOT NULL,
	is_persistent INTEGER NOT NULL,
	priority INTEGER NOT NULL,
	samesite INTEGER NOT NULL,
	source_scheme INTEGER NOT NULL,
	source_port INTEGER NOT NULL,
	last_update_utc INTEGER NOT NULL,
	source_type INTEGER NOT NULL,
	has_cross_site_ancestor INTEGER NOT NULL
)`

const chromeInsert = `INSERT INTO cookies VALUES
	(0, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, 1, ?, 2, 443, 0, 0, 0)`

const testChromePassword = "test-password" // not a real Keychain value

// unixToChrome converts Unix seconds to Chrome's microseconds since 1601.
func unixToChrome(sec int64) int64 { return (sec + 11644473600) * 1_000_000 }

// encryptChrome mirrors Chrome's macOS cookie encryption: optional SHA-256
// host prefix, PKCS7, AES-128-CBC with a 16-space IV, "v10" in front.
func encryptChrome(t *testing.T, password, host, value string, hostPrefix bool) []byte {
	t.Helper()
	key, err := chromeKey(password)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(value)
	if hostPrefix {
		h := sha256.Sum256([]byte(host))
		plain = append(h[:], plain...)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, []byte(chromeIV)).CryptBlocks(out, plain)
	return append([]byte("v10"), out...)
}

type fakeKeychain struct {
	password string
	err      error
	calls    int
}

func (f *fakeKeychain) ChromePassword(context.Context) (string, error) {
	f.calls++
	return f.password, f.err
}

type chromeRow struct {
	host, topFrame, name, value string
	enc                         []byte
	path                        string
	expires                     int64
	secure, httpOnly            int
	hasExpires, persistent      int
	sameSite                    int
}

// chromeFixture writes <root>/Default/Cookies with the given meta version.
func chromeFixture(t *testing.T, version string, rows ...chromeRow) (root, cookies string) {
	t.Helper()
	root = t.TempDir()
	cookies = filepath.Join(root, "Default", "Cookies")
	fixtureDB(t, cookies, chromeSchema,
		`CREATE TABLE meta (key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR)`)
	insertRows(t, cookies, `INSERT INTO meta (key, value) VALUES (?, ?)`, []any{"version", version})
	args := make([][]any, 0, len(rows))
	for _, r := range rows {
		if r.enc == nil {
			r.enc = []byte{}
		}
		args = append(args, []any{r.host, r.topFrame, r.name, r.value, r.enc, r.path, r.expires,
			r.secure, r.httpOnly, r.hasExpires, r.persistent, r.sameSite})
	}
	insertRows(t, cookies, chromeInsert, args...)
	return root, cookies
}

func TestChromeKeyPBKDF2Vector(t *testing.T) {
	// PBKDF2-HMAC-SHA1("peanuts", "saltysalt", 1003, 16), computed with
	// Python's hashlib.pbkdf2_hmac as an independent implementation.
	key, err := chromeKey("peanuts")
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(key); got != "d9a09d499b4e1b7461f28e67972c6dbd" {
		t.Fatalf("key = %s", got)
	}
}

func TestImportChromeDecryptsV10AndDropsHostPrefix(t *testing.T) {
	tmp := privateTempDir(t)
	exp := unixToChrome(2000000000)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "sid", enc: encryptChrome(t, testChromePassword, ".example.com", "secret-1", true),
			path: "/", expires: exp, secure: 1, httpOnly: 1, hasExpires: 1, persistent: 1, sameSite: 2},
		chromeRow{host: "app.example.com", name: "sess", enc: encryptChrome(t, testChromePassword, "app.example.com", "secret-2", true),
			path: "/x", expires: 0, secure: 1, hasExpires: 0, persistent: 0, sameSite: 0},
		chromeRow{host: "www.example.com", name: "plain", value: "clear", path: "/", expires: exp,
			hasExpires: 1, persistent: 1, sameSite: -1},
		chromeRow{host: ".notexample.com", name: "nope", enc: []byte("v99garbage"), path: "/", sameSite: 1},
		chromeRow{host: ".example.com", topFrame: "https://example.net", name: "partitioned",
			enc: []byte("v99garbage"), path: "/", sameSite: 1},
	)
	kc := &fakeKeychain{password: testChromePassword}

	st, err := ImportChrome(context.Background(), root, kc, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	got := cookieNames(st)
	if len(got) != 3 {
		t.Fatalf("cookies = %v, want sid, sess, plain", got)
	}
	sid := got["sid"]
	if sid.Value != "secret-1" || sid.Domain != ".example.com" || sid.Expires != 2000000000 ||
		!sid.Secure || !sid.HTTPOnly || sid.SameSite != "Strict" {
		t.Errorf("sid = %+v", sid)
	}
	sess := got["sess"]
	if sess.Value != "secret-2" || sess.Expires != -1 || sess.SameSite != "None" || sess.Path != "/x" {
		t.Errorf("sess = %+v", sess)
	}
	plain := got["plain"]
	if plain.Value != "clear" || plain.SameSite != "Lax" {
		t.Errorf("plain = %+v", plain)
	}
	if kc.calls != 1 {
		t.Errorf("keychain calls = %d, want 1", kc.calls)
	}
	assertEmptyDir(t, tmp)
}

func TestImportChromeOlderVersionKeepsWholePlaintext(t *testing.T) {
	privateTempDir(t)
	root, _ := chromeFixture(t, "23",
		chromeRow{host: ".example.com", name: "sid", enc: encryptChrome(t, testChromePassword, ".example.com", "v", false),
			path: "/", hasExpires: 0, sameSite: 1})
	st, err := ImportChrome(context.Background(), root, &fakeKeychain{password: testChromePassword}, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cookies) != 1 || st.Cookies[0].Value != "v" {
		t.Fatalf("cookies = %+v", st.Cookies)
	}
}

func TestImportChromeHostPrefixMismatchFails(t *testing.T) {
	privateTempDir(t)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "sid", enc: encryptChrome(t, testChromePassword, ".other.example", "x", true),
			path: "/", sameSite: 1})
	_, err := ImportChrome(context.Background(), root, &fakeKeychain{password: testChromePassword}, []string{"example.com"})
	if err == nil {
		t.Fatal("a cookie whose host prefix does not match decrypted")
	}
}

func TestImportChromeWrongKeyFails(t *testing.T) {
	privateTempDir(t)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "sid", enc: encryptChrome(t, testChromePassword, ".example.com", "x", true),
			path: "/", sameSite: 1})
	_, err := ImportChrome(context.Background(), root, &fakeKeychain{password: "wrong"}, []string{"example.com"})
	if err == nil {
		t.Fatal("decryption with the wrong key succeeded")
	}
}

func TestImportChromeUnknownVersionFailsWholeImport(t *testing.T) {
	tmp := privateTempDir(t)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "good", enc: encryptChrome(t, testChromePassword, ".example.com", "x", true),
			path: "/", sameSite: 1},
		chromeRow{host: "a.example.com", name: "bad", enc: []byte("v20whatever-app-bound"), path: "/", sameSite: 1},
	)
	st, err := ImportChrome(context.Background(), root, &fakeKeychain{password: testChromePassword}, []string{"example.com"})
	if !errors.Is(err, ErrUnknownCookieVersion) {
		t.Fatalf("err = %v, want ErrUnknownCookieVersion", err)
	}
	if len(st.Cookies) != 0 {
		t.Fatalf("cookies returned on error: %d", len(st.Cookies))
	}
	assertEmptyDir(t, tmp)
}

func TestImportChromeKeychainRefused(t *testing.T) {
	tmp := privateTempDir(t)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "sid", enc: encryptChrome(t, testChromePassword, ".example.com", "x", true),
			path: "/", sameSite: 1})
	kc := securityKeychain{run: func(context.Context, string, ...string) ([]byte, int, error) {
		return nil, 128, nil // the user pressed Deny in the Keychain prompt
	}}
	st, err := ImportChrome(context.Background(), root, kc, []string{"example.com"})
	if !errors.Is(err, ErrKeychainRefused) {
		t.Fatalf("err = %v, want ErrKeychainRefused", err)
	}
	if len(st.Cookies) != 0 {
		t.Fatalf("cookies returned on error: %d", len(st.Cookies))
	}
	assertEmptyDir(t, tmp)
}

func TestImportChromeNoEncryptedRowsSkipsKeychain(t *testing.T) {
	privateTempDir(t)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.org", name: "x", enc: encryptChrome(t, testChromePassword, ".example.org", "x", true),
			path: "/", sameSite: 1})
	kc := &fakeKeychain{err: errors.New("must not be asked")}
	st, err := ImportChrome(context.Background(), root, kc, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cookies) != 0 || kc.calls != 0 {
		t.Fatalf("cookies = %d, keychain calls = %d", len(st.Cookies), kc.calls)
	}
}

func TestImportChromeLockedDBFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	tmp := privateTempDir(t)
	root, cookies := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "sid", enc: encryptChrome(t, testChromePassword, ".example.com", "x", true),
			path: "/", sameSite: 1})
	if err := os.Chmod(cookies, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cookies, 0o600) })
	kc := &fakeKeychain{password: testChromePassword}
	st, err := ImportChrome(context.Background(), root, kc, []string{"example.com"})
	if err == nil {
		t.Fatal("import of a locked database succeeded")
	}
	if len(st.Cookies) != 0 || kc.calls != 0 {
		t.Fatalf("cookies = %d, keychain calls = %d", len(st.Cookies), kc.calls)
	}
	assertEmptyDir(t, tmp)
}

func TestImportChromeOverlappingDomainsReadEachCookieOnce(t *testing.T) {
	privateTempDir(t)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: "app.example.com", name: "sid", value: "clear", path: "/", sameSite: 1},
		chromeRow{host: "a.xyexample.com", name: "wild", value: "clear", path: "/", sameSite: 1})
	st, err := ImportChrome(context.Background(), root, &fakeKeychain{}, []string{"example.com", "app.example.com", "x_example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cookies) != 1 || st.Cookies[0].Name != "sid" {
		t.Fatalf("cookies = %+v, want sid once", st.Cookies)
	}
}

func TestImportChromeParentDomainCookiesOfAGrantedHost(t *testing.T) {
	privateTempDir(t)
	root, _ := chromeFixture(t, "24",
		chromeRow{host: ".example.com", name: "parentdomain", value: "1", path: "/", sameSite: 1},
		chromeRow{host: "example.com", name: "parenthostonly", value: "2", path: "/", sameSite: 1},
		chromeRow{host: ".com", name: "tld", value: "3", path: "/", sameSite: 1},
		chromeRow{host: "app.example.com", name: "self", value: "4", path: "/", sameSite: 1},
		chromeRow{host: ".other.example.com", name: "sibling", value: "5", path: "/", sameSite: 1},
	)
	st, err := ImportChrome(context.Background(), root, &fakeKeychain{}, []string{"app.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	got := cookieNames(st)
	if _, ok := got["parentdomain"]; !ok || len(got) != 2 {
		t.Fatalf("cookies = %v, want parentdomain and self", got)
	}
	if _, ok := got["self"]; !ok {
		t.Fatalf("cookies = %v, want parentdomain and self", got)
	}
}
