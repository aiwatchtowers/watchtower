package secretstoretest

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"watchtower/internal/secretstore"
)

// Failing is Backend with the calls that have an error set failing with it.
type Failing struct {
	secretstore.Backend
	GetErr, HasErr, PutErr, DeleteErr error
}

// Get implements secretstore.Backend.
func (f *Failing) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	if f.GetErr != nil {
		// As the real one: no row, no failure; else the row's time.
		_, at, err := f.Backend.Get(dir, k, id)
		if err != nil {
			return nil, at, err
		}
		return nil, at, f.GetErr
	}
	return f.Backend.Get(dir, k, id)
}

// Has implements secretstore.Backend.
func (f *Failing) Has(dir string, k secretstore.Kind, id int64) (bool, error) {
	if f.HasErr != nil {
		return false, f.HasErr
	}
	return f.Backend.Has(dir, k, id)
}

// Put implements secretstore.Backend.
func (f *Failing) Put(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (bool, error) {
	if f.PutErr != nil {
		return false, f.PutErr
	}
	return f.Backend.Put(dir, k, id, value, at)
}

// Delete implements secretstore.Backend.
func (f *Failing) Delete(dir string, k secretstore.Kind, id int64) error {
	if f.DeleteErr != nil {
		return f.DeleteErr
	}
	return f.Backend.Delete(dir, k, id)
}

// InstallFailing puts a Failing over the installed backend until the test
// ends: what was saved before stays there. Never with t.Parallel().
func InstallFailing(t testing.TB) *Failing {
	t.Helper()
	under := secretstore.SetBackend(nil)
	f := &Failing{Backend: under}
	secretstore.SetBackend(f)
	t.Cleanup(func() { secretstore.SetBackend(under) })
	return f
}

// Item is the sign-in whose old file was at path.
func Item(t testing.TB, path string) secretstore.Item {
	t.Helper()
	name := filepath.Base(path)
	i := strings.LastIndex(name, "_")
	id, err := strconv.ParseInt(strings.TrimSuffix(name[i+1:], ".json"), 10, 64)
	if err != nil || i < 0 {
		t.Fatalf("%s names no sign-in", name)
	}
	return secretstore.Item{Dir: filepath.Dir(path), Kind: secretstore.Kind(name[:i]), AccountID: id}
}

// Save saves value as the sign-in whose old file was at path.
func Save(t testing.TB, path, value string) {
	t.Helper()
	if err := Item(t, path).Save([]byte(value)); err != nil {
		t.Fatalf("saving %s: %v", filepath.Base(path), err)
	}
}

// Saved says whether that sign-in is there, as a row or as the old file.
func Saved(t testing.TB, path string) bool {
	t.Helper()
	return Has(t, Item(t, path))
}

// Value is what is saved as that sign-in; the test fails when nothing is.
func Value(t testing.TB, path string) string {
	t.Helper()
	value, err := Item(t, path).Load()
	if err != nil {
		t.Fatalf("loading %s: %v", filepath.Base(path), err)
	}
	return string(value)
}

// NoFiles fails the test when dir holds a sign-in file, or a half-written
// one; lock files are fine.
func NoFiles(t testing.TB, dir string) {
	t.Helper()
	for _, k := range secretstore.Kinds() {
		found, err := filepath.Glob(filepath.Join(dir, string(k)+"_*.json*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range found {
			if !strings.HasSuffix(path, ".lock") {
				t.Errorf("sign-in file on disk: %s", filepath.Base(path))
			}
		}
	}
}
