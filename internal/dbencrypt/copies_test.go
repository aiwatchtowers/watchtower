package dbencrypt

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func layBytes(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.WriteFile(path, make([]byte, n), 0o600); err != nil {
		t.Fatal(err)
	}
}

func copyNames(cs []Copy) []string {
	names := make([]string, 0, len(cs))
	for _, c := range cs {
		names = append(names, c.Name)
	}
	return names
}

func TestFindCopies_Rule(t *testing.T) {
	dir := t.TempDir()
	// Listed: plaintext SQLite files directly in the folder, by header.
	layFile(t, filepath.Join(dir, "watchtower.db.bak-1"), kindPlaintext)
	layFile(t, filepath.Join(dir, "notes.sqlite"), kindPlaintext)
	// A plaintext set-aside is a copy too.
	layFile(t, filepath.Join(dir, "watchtower.db.unreadable-20261214-101500"), kindPlaintext)

	// Not listed: the databases, their companions and the step's temps.
	for _, name := range []string{
		"watchtower.db", "agentlog.db",
		"watchtower.db-wal", "watchtower.db-shm", "watchtower.db-journal",
		"agentlog.db-wal", "agentlog.db-journal",
		"watchtower.db" + SuffixEncrypting, "agentlog.db" + SuffixEncrypting,
		"watchtower.db" + SuffixEncrypting + "-journal",
	} {
		layFile(t, filepath.Join(dir, name), kindPlaintext)
	}
	// The same names in another case are the same files on a case-insensitive disk.
	layFile(t, filepath.Join(dir, "Agentlog.DB.Encrypting"), kindPlaintext)
	// An encrypted set-aside.
	layFile(t, filepath.Join(dir, "watchtower.db.unreadable-20261214-101501"), kindEncrypted)
	// A symlink to a plaintext database.
	if err := os.Symlink(filepath.Join(dir, "watchtower.db.bak-1"), filepath.Join(dir, "link.db")); err != nil {
		t.Fatal(err)
	}
	// A plaintext database in a subfolder.
	if err := os.MkdirAll(filepath.Join(dir, ".hub"), 0o700); err != nil {
		t.Fatal(err)
	}
	layFile(t, filepath.Join(dir, ".hub", "hubstate.db"), kindPlaintext)
	// A text file, a zero-byte file and a short file.
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello, a text file of some length"), 0o600); err != nil {
		t.Fatal(err)
	}
	layFile(t, filepath.Join(dir, "empty.db"), kindZero)
	if err := os.WriteFile(filepath.Join(dir, "short.db"), []byte("SQLite"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := FindCopies(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"notes.sqlite", "watchtower.db.bak-1", "watchtower.db.unreadable-20261214-101500"}
	if !reflect.DeepEqual(copyNames(got), want) {
		t.Fatalf("FindCopies = %v, want %v", copyNames(got), want)
	}
}

func TestFindCopies_EmptyAndMissingDir(t *testing.T) {
	got, err := FindCopies(t.TempDir())
	if err != nil || len(got) != 0 {
		t.Fatalf("empty dir: %v, %v", got, err)
	}
	if got == nil {
		t.Fatal("empty dir: want an empty slice, not nil (JSON [] not null)")
	}
	if _, err := FindCopies(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing dir: want an error")
	}
}

func TestFindCopies_SizeIncludesCompanions(t *testing.T) {
	dir := t.TempDir()
	layFile(t, filepath.Join(dir, "watchtower.db.bak-1"), kindPlaintext) // 4096 bytes
	layBytes(t, filepath.Join(dir, "watchtower.db.bak-1-wal"), 100)
	layBytes(t, filepath.Join(dir, "watchtower.db.bak-1-shm"), 20)
	layBytes(t, filepath.Join(dir, "watchtower.db.bak-1-journal"), 3)
	layFile(t, filepath.Join(dir, "old.db"), kindPlaintext)

	got, err := FindCopies(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []Copy{{Name: "old.db", Bytes: 4096}, {Name: "watchtower.db.bak-1", Bytes: 4096 + 100 + 20 + 3}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FindCopies = %+v, want %+v", got, want)
	}
}

func TestDeleteCopies_AllOrNothing(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.db")
	b := filepath.Join(dir, "b.db")
	layFile(t, a, kindPlaintext)
	layFile(t, b, kindPlaintext)
	listed, err := FindCopies(dir)
	if err != nil || len(listed) != 2 {
		t.Fatalf("FindCopies = %v, %v", listed, err)
	}
	// b stops being a SQLite file after the listing.
	if err := os.WriteFile(b, []byte("not a database any more"), 0o600); err != nil {
		t.Fatal(err)
	}

	err = DeleteCopies(dir, []string{"a.db", "b.db"})
	if !errors.Is(err, ErrNotACopy) {
		t.Fatalf("DeleteCopies = %v, want ErrNotACopy", err)
	}
	var nac *NotACopyError
	if !errors.As(err, &nac) || nac.Name != "b.db" {
		t.Fatalf("DeleteCopies = %v, want the name b.db", err)
	}
	for _, p := range []string{a, b} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s: %v (nothing may be deleted)", filepath.Base(p), err)
		}
	}
}

func TestDeleteCopies_RemovesCompanions(t *testing.T) {
	dir := t.TempDir()
	layFile(t, filepath.Join(dir, "watchtower.db.bak-1"), kindPlaintext)
	for _, s := range []string{"-wal", "-shm", "-journal"} {
		layBytes(t, filepath.Join(dir, "watchtower.db.bak-1"+s), 10)
	}
	layFile(t, filepath.Join(dir, "notes.sqlite"), kindPlaintext) // only the main file
	layFile(t, filepath.Join(dir, "keep.db"), kindPlaintext)
	layFile(t, filepath.Join(dir, "watchtower.db"), kindPlaintext)

	if err := DeleteCopies(dir, []string{"watchtower.db.bak-1", "notes.sqlite", "notes.sqlite"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if want := []string{"keep.db", "watchtower.db"}; !reflect.DeepEqual(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
}

func TestDeleteCopies_RefusesPathTricks(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ws")
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	layFile(t, filepath.Join(root, "x.db"), kindPlaintext)
	layFile(t, filepath.Join(dir, "a", "b"), kindPlaintext)
	layFile(t, filepath.Join(dir, "copy.db"), kindPlaintext)
	layFile(t, filepath.Join(dir, "watchtower.db"), kindPlaintext)

	for _, name := range []string{
		"../x.db", "a/b", "..", ".", "", `a\b`, "a", // tricks and a folder
		"watchtower.db", "WATCHTOWER.DB", "watchtower.db" + SuffixEncrypting, // the database itself
		"missing.db",
	} {
		err := DeleteCopies(dir, []string{"copy.db", name})
		if !errors.Is(err, ErrNotACopy) {
			t.Errorf("DeleteCopies(%q) = %v, want ErrNotACopy", name, err)
		}
	}
	for _, p := range []string{filepath.Join(root, "x.db"), filepath.Join(dir, "a", "b"), filepath.Join(dir, "copy.db"), filepath.Join(dir, "watchtower.db")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s: %v (nothing may be deleted)", p, err)
		}
	}
}
