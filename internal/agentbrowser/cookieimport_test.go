package agentbrowser

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// privateTempDir points os.TempDir at a fresh directory, so a test can see
// whether an import left its copy of a cookie database behind.
func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	return dir
}

// assertEmptyDir fails when dir holds anything: every import path removes
// its copy.
func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("temp dir not empty: %v", names)
	}
}

// fixtureDB creates a plain SQLite file at path and runs stmts in it.
func fixtureDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("fixture %q: %v", s, err)
		}
	}
}

// insertRows runs one parameterised insert per row.
func insertRows(t *testing.T, path, insert string, rows ...[]any) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, r := range rows {
		if _, err := db.Exec(insert, r...); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
}

func cookieNames(st StorageState) map[string]Cookie {
	m := make(map[string]Cookie, len(st.Cookies))
	for _, c := range st.Cookies {
		m[c.Name] = c
	}
	return m
}

func TestCopyLockedSourceFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	tmp := privateTempDir(t)
	src := filepath.Join(t.TempDir(), "Cookies")
	fixtureDB(t, src, `CREATE TABLE t (x)`)
	if err := os.Chmod(src, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(src, 0o600) })
	_, cleanup, err := copyCookieDB(src)
	if err == nil {
		cleanup()
		t.Fatal("copy of an unreadable database succeeded")
	}
	assertEmptyDir(t, tmp)
}

func TestCopyIncludesWAL(t *testing.T) {
	privateTempDir(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "cookies.sqlite")
	if err := os.WriteFile(src, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src+"-wal", []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	cp, cleanup, err := copyCookieDB(src)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	got, err := os.ReadFile(cp + "-wal")
	if err != nil || string(got) != "wal" {
		t.Fatalf("wal copy = %q, %v", got, err)
	}
}

func TestPlaywrightSameSiteNoneNeedsSecure(t *testing.T) {
	cases := []struct {
		in     string
		secure bool
		want   string
	}{
		{"None", true, "None"},
		{"None", false, "Lax"},
		{"Strict", false, "Strict"},
		{"Lax", true, "Lax"},
	}
	for _, c := range cases {
		if got := sameSiteFor(c.in, c.secure); got != c.want {
			t.Errorf("sameSiteFor(%q, %v) = %q, want %q", c.in, c.secure, got, c.want)
		}
	}
}

func TestNormalizeDomains(t *testing.T) {
	got := normalizeDomains([]string{".Example.com", "", "example.com", "a.example.org "})
	want := []string{"example.com", "a.example.org"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
