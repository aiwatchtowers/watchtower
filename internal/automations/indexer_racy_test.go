package automations

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitForFSClockTick returns once a file created now in dir carries a ctime
// later than p's: the filesystem clock has moved past p's last change. dir
// must be on p's filesystem but not the folder under test, whose own mtime
// the probe would change. Linux
// stamps inodes from a coarse clock (a few ms per tick), so two changes made
// back to back can share a ctime; a step that must change p's ctime waits
// for this first.
func waitForFSClockTick(t *testing.T, dir, p string) {
	t.Helper()
	base, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(dir, ".tick-probe")
	t.Cleanup(func() { _ = os.Remove(probe) })
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := os.WriteFile(probe, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Lstat(probe)
		if err != nil {
			t.Fatal(err)
		}
		if changeTimeNanos(fi) > changeTimeNanos(base) || changeTimeNanos(fi) == 0 {
			if err := os.Remove(probe); err != nil {
				t.Fatal(err)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the filesystem clock did not tick in 5 s")
}

// A recipe touched within racyWindow of the fingerprint carries its content
// hash; one settled for longer, one stamped far in the future, a non-recipe
// and an oversized file carry only their stat lines. now is taken from the
// file's own mtime, so a slow machine cannot push it out of the window.
func TestFolderFingerprint_RecentRecipeCarriesItsContent(t *testing.T) {
	dir := t.TempDir()
	content := "recipe body"
	hashOf := func(c string) string {
		sum := sha256.Sum256([]byte(c))
		return hex.EncodeToString(sum[:])
	}
	write := func(name, c string) time.Time {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		return time.Unix(0, max(fi.ModTime().UnixNano(), changeTimeNanos(fi)))
	}
	changed := write("a.md", content)
	write("notes.txt", "not a recipe")
	big := strings.Repeat("x", MaxRecipeBytes+1)
	write("big.md", big)

	fresh, err := folderFingerprint(dir, changed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fresh, hashOf(content)) {
		t.Errorf("a recipe changed just now: fingerprint lacks its content hash")
	}
	if strings.Contains(fresh, hashOf("not a recipe")) || strings.Contains(fresh, hashOf(big)) {
		t.Errorf("a non-recipe or an oversized file was hashed")
	}
	for name, now := range map[string]time.Time{
		"settled an hour":       changed.Add(time.Hour),
		"stamped in the future": changed.Add(-time.Hour),
	} {
		fp, err := folderFingerprint(dir, now)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(fp, hashOf(content)) {
			t.Errorf("%s: the recipe is still hashed", name)
		}
	}
}

// A recipe copied with its mtime preserved far into the future still has a
// fresh ctime: the fingerprint hashes it on that alone.
func TestFolderFingerprint_FutureMtimeRecentCtimeIsHashed(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	if err := os.WriteFile(p, []byte("copied recipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(24 * time.Hour)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	ctime := changeTimeNanos(fi)
	if ctime == 0 {
		t.Skip("no ctime on this platform")
	}
	fp, err := folderFingerprint(dir, time.Unix(0, ctime))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("copied recipe"))
	if !strings.Contains(fp, hex.EncodeToString(sum[:])) {
		t.Errorf("recent ctime, future mtime: fingerprint %q lacks the content hash", fp)
	}
}

// The same-tick edit: a rescan fingerprints a.md, then a same-size rewrite
// with its mtime put back lands within the same coarse clock tick (on Linux,
// ctime too). Changed must still report it.
func TestIndexer_SameTickSameSizeEditIsChanged(t *testing.T) {
	f := newIndexerFixture(t)
	dir := PersonalDir(f.ws)
	p := f.write(t, "a.md", recipeText("one", "1"))
	f.rescan(t)
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(recipeText("two", "1")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !f.ix.Changed(dir) {
		t.Error("a same-size edit right after the rescan: Changed = false, want true")
	}
}

// A read failure of a recent recipe still yields a fingerprint (the folder is
// then rescanned, which reports the file), not an error that skips Changed.
func TestFolderFingerprint_UnreadableRecentFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0o000 file")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	if err := os.WriteFile(p, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	// The file's own stamp as "now": a stalled runner cannot age it out of
	// racyWindow.
	fp, err := folderFingerprint(dir, fi.ModTime())
	if err != nil {
		t.Fatalf("folderFingerprint: %v", err)
	}
	if !strings.Contains(fp, "a.md") || !strings.Contains(fp, ":unreadable") {
		t.Errorf("fingerprint %q lacks the unreadable recipe's marker", fp)
	}
}
