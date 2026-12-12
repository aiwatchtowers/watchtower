package agentbrowser

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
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

// mutateSource appends to src so its size and mtime change.
func mutateSource(t *testing.T, src string) {
	t.Helper()
	f, err := os.OpenFile(src, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("more")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// setCopyHook runs hook between copying the source and checking it again.
func setCopyHook(t *testing.T, hook func(src string)) {
	t.Helper()
	old := afterCopyHook
	afterCopyHook = hook
	t.Cleanup(func() { afterCopyHook = old })
}

func TestCopyRetriesOnceWhenSourceChanges(t *testing.T) {
	privateTempDir(t)
	src := filepath.Join(t.TempDir(), "cookies.sqlite")
	if err := os.WriteFile(src, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	setCopyHook(t, func(s string) {
		calls++
		if calls == 1 {
			mutateSource(t, s)
		}
	})
	cp, cleanup, err := copyCookieDB(src)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	got, err := os.ReadFile(cp)
	if err != nil || string(got) != "dbmore" {
		t.Fatalf("copy = %q, %v; want the second, stable copy", got, err)
	}
	if calls != 2 {
		t.Fatalf("copies = %d, want 2", calls)
	}
}

func TestCopyFailsWhenSourceKeepsChanging(t *testing.T) {
	tmp := privateTempDir(t)
	src := filepath.Join(t.TempDir(), "cookies.sqlite")
	if err := os.WriteFile(src, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src+"-wal", []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	setCopyHook(t, func(s string) { mutateSource(t, s+"-wal") })
	if _, _, err := copyCookieDB(src); err == nil {
		t.Fatal("copy of a database that kept changing succeeded")
	}
	assertEmptyDir(t, tmp)
}

func TestParentDomainsStopAtRegistrableDomain(t *testing.T) {
	cases := map[string][]string{
		"a.b.example.com":   {"b.example.com", "example.com"},
		"app.example.com":   {"example.com"},
		"example.com":       nil,
		"com":               nil,
		"www.example.co.uk": {"example.co.uk"},
	}
	for in, want := range cases {
		if got := parentDomains(in); !slices.Equal(got, want) {
			t.Errorf("parentDomains(%q) = %v, want %v", in, got, want)
		}
	}
}
