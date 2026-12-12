package agentbrowser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const firefoxSchema = `CREATE TABLE moz_cookies (
	id INTEGER PRIMARY KEY,
	originAttributes TEXT NOT NULL DEFAULT '',
	name TEXT,
	value TEXT,
	host TEXT,
	path TEXT,
	expiry INTEGER,
	lastAccessed INTEGER,
	creationTime INTEGER,
	isSecure INTEGER,
	isHttpOnly INTEGER,
	inBrowserElement INTEGER DEFAULT 0,
	sameSite INTEGER DEFAULT 0,
	rawSameSite INTEGER DEFAULT 0,
	schemeMap INTEGER DEFAULT 0,
	isPartitionedAttributeSet INTEGER DEFAULT 0,
	CONSTRAINT moz_uniqueid UNIQUE (name, host, path, originAttributes)
)`

const firefoxInsert = `INSERT INTO moz_cookies
	(originAttributes, name, value, host, path, expiry, lastAccessed, creationTime, isSecure, isHttpOnly, sameSite)
	VALUES (?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?)`

// firefoxFixture builds a Firefox root with two profiles; the install
// section names the second as default.
func firefoxFixture(t *testing.T) (root, cookies string) {
	t.Helper()
	root = t.TempDir()
	ini := `[Profile1]
Name=other
IsRelative=1
Path=Profiles/bbb.other
Default=1

[Profile0]
Name=default-release
IsRelative=1
Path=Profiles/aaa.default-release

[General]
StartWithLastProfile=1
Version=2

[Install0123456789ABCDEF]
Default=Profiles/aaa.default-release
Locked=1
`
	if err := os.WriteFile(filepath.Join(root, "profiles.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	cookies = filepath.Join(root, "Profiles", "aaa.default-release", "cookies.sqlite")
	fixtureDB(t, cookies, firefoxSchema)
	insertRows(t, cookies, firefoxInsert,
		[]any{"", "sid", "s1", ".example.com", "/", int64(2000000000), 1, 1, 2},
		[]any{"", "pref", "p1", "app.example.com", "/app", int64(2000000000000), 0, 0, 0}, // milliseconds
		[]any{"", "lax", "l1", "www.example.com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "other", "o1", ".notexample.com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "foreign", "f1", ".example.org", "/", int64(2000000000), 1, 0, 1},
		[]any{"^partitionKey=%28https%2Cexample.net%29", "part", "x1", ".example.com", "/", int64(2000000000), 1, 0, 1},
	)
	// The non-default profile carries a cookie that must not appear.
	other := filepath.Join(root, "Profiles", "bbb.other", "cookies.sqlite")
	fixtureDB(t, other, firefoxSchema)
	insertRows(t, other, firefoxInsert,
		[]any{"", "wrongprofile", "w", ".example.com", "/", int64(2000000000), 1, 0, 1})
	return root, cookies
}

func TestImportFirefoxReadsDefaultProfileGrantedDomainsOnly(t *testing.T) {
	tmp := privateTempDir(t)
	root, _ := firefoxFixture(t)

	st, err := ImportFirefox(context.Background(), root, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	got := cookieNames(st)
	if len(got) != 3 {
		t.Fatalf("cookies = %v, want sid, pref, lax", got)
	}
	sid := got["sid"]
	if sid.Value != "s1" || sid.Domain != ".example.com" || sid.Path != "/" || sid.Expires != 2000000000 ||
		!sid.Secure || !sid.HTTPOnly || sid.SameSite != "Strict" {
		t.Errorf("sid = %+v", sid)
	}
	pref := got["pref"]
	if pref.Expires != 2000000000 || pref.SameSite != "Lax" || pref.Secure || pref.Path != "/app" {
		t.Errorf("pref = %+v (milliseconds expiry, None without Secure becomes Lax)", pref)
	}
	if got["lax"].SameSite != "Lax" {
		t.Errorf("lax = %+v", got["lax"])
	}
	if st.Origins == nil {
		t.Error("origins must encode as [] not null")
	}
	assertEmptyDir(t, tmp)
}

func TestImportFirefoxNoDomainsReadsNothing(t *testing.T) {
	tmp := privateTempDir(t)
	st, err := ImportFirefox(context.Background(), filepath.Join(t.TempDir(), "missing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cookies) != 0 {
		t.Fatalf("cookies = %v", st.Cookies)
	}
	assertEmptyDir(t, tmp)
}

func TestImportFirefoxProfileDefaultFlagWithoutInstallSection(t *testing.T) {
	privateTempDir(t)
	root := t.TempDir()
	ini := "[Profile0]\nName=a\nIsRelative=1\nPath=Profiles/a\n\n[Profile1]\nName=b\nIsRelative=1\nPath=Profiles/b\nDefault=1\n"
	if err := os.WriteFile(filepath.Join(root, "profiles.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := firefoxDefaultProfile(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "Profiles", "b"); got != want {
		t.Fatalf("profile = %s, want %s", got, want)
	}
}

func TestImportFirefoxAbsoluteProfilePath(t *testing.T) {
	root := t.TempDir()
	abs := filepath.Join(t.TempDir(), "elsewhere")
	ini := "[Profile0]\nName=a\nIsRelative=0\nPath=" + abs + "\nDefault=1\n"
	if err := os.WriteFile(filepath.Join(root, "profiles.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := firefoxDefaultProfile(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != abs {
		t.Fatalf("profile = %s, want %s", got, abs)
	}
}

func TestImportFirefoxMissingProfilesIniFails(t *testing.T) {
	tmp := privateTempDir(t)
	_, err := ImportFirefox(context.Background(), t.TempDir(), []string{"example.com"})
	if err == nil {
		t.Fatal("import without profiles.ini succeeded")
	}
	assertEmptyDir(t, tmp)
}

func TestImportFirefoxLockedDBFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	tmp := privateTempDir(t)
	root, cookies := firefoxFixture(t)
	if err := os.Chmod(cookies, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cookies, 0o600) })
	st, err := ImportFirefox(context.Background(), root, []string{"example.com"})
	if err == nil {
		t.Fatal("import of a locked database succeeded")
	}
	if len(st.Cookies) != 0 {
		t.Fatalf("cookies returned on error: %d", len(st.Cookies))
	}
	assertEmptyDir(t, tmp)
}

func TestImportFirefoxOverlappingDomainsReadEachCookieOnce(t *testing.T) {
	privateTempDir(t)
	root, cookies := firefoxFixture(t)
	insertRows(t, cookies, firefoxInsert,
		[]any{"", "wild", "w1", "a.xyexample.com", "/", int64(2000000000), 1, 0, 1})
	st, err := ImportFirefox(context.Background(), root, []string{"example.com", "app.example.com", "x_example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cookies) != 3 {
		t.Fatalf("cookies = %+v, want sid, pref, lax once each", st.Cookies)
	}
}

func TestImportFirefoxAmbiguousInstallDefaults(t *testing.T) {
	root := t.TempDir()
	ini := "[Install1111]\nDefault=Profiles/a\n\n[Install2222]\nDefault=Profiles/b\n\n[Profile0]\nPath=Profiles/a\nIsRelative=1\n"
	if err := os.WriteFile(filepath.Join(root, "profiles.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := firefoxDefaultProfile(root); !errors.Is(err, ErrFirefoxProfileAmbiguous) {
		t.Fatalf("err = %v, want ErrFirefoxProfileAmbiguous", err)
	}
}

func TestImportFirefoxRepeatedSameInstallDefault(t *testing.T) {
	root := t.TempDir()
	ini := "[Install1111]\nDefault=Profiles/a\n\n[Install2222]\nDefault=Profiles/a\n"
	if err := os.WriteFile(filepath.Join(root, "profiles.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := firefoxDefaultProfile(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "Profiles", "a"); got != want {
		t.Fatalf("profile = %s, want %s", got, want)
	}
}

func TestImportFirefoxParentDomainCookiesOfAGrantedHost(t *testing.T) {
	privateTempDir(t)
	root, cookies := firefoxFixture(t)
	fixtureDB(t, cookies, `DELETE FROM moz_cookies`)
	insertRows(t, cookies, firefoxInsert,
		[]any{"", "parentdomain", "1", ".example.com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "parenthostonly", "2", "example.com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "tld", "3", ".com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "self", "4", "app.example.com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "selfdomain", "5", ".app.example.com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "sibling", "6", "other.example.com", "/", int64(2000000000), 1, 0, 1},
		[]any{"", "siblingdomain", "7", ".other.example.com", "/", int64(2000000000), 1, 0, 1},
	)
	st, err := ImportFirefox(context.Background(), root, []string{"app.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	got := cookieNames(st)
	for _, want := range []string{"parentdomain", "self", "selfdomain"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %s", want)
		}
	}
	if len(got) != 3 {
		t.Fatalf("cookies = %v, want parentdomain, self, selfdomain", got)
	}
}

func TestImportFirefoxSameInstallDefaultRelativeAndAbsolute(t *testing.T) {
	root := t.TempDir()
	abs := filepath.Join(root, "Profiles", "a")
	ini := "[Install1111]\nDefault=Profiles/a\n\n[Install2222]\nDefault=" + abs + "/\n"
	if err := os.WriteFile(filepath.Join(root, "profiles.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := firefoxDefaultProfile(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != abs {
		t.Fatalf("profile = %s, want %s", got, abs)
	}
}
