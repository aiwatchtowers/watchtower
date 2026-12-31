package foldertools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"watchtower/internal/codewalk"
)

// ReadLines pages a file through folder_read's own checks.
func TestReadLines(t *testing.T) {
	dir := plainDir(t)
	long := strings.Repeat("x", MaxLineChars+5)
	write(t, dir, "a.txt", "1\r\n2\n"+long+"\n")
	write(t, dir, "empty.txt", "")
	write(t, dir, "key.txt", "k")
	f := openFolder(t, dir, filepath.Join(dir, "key.txt"))
	for _, c := range []struct {
		rel           string
		offset, limit int
		want          []string
		more          bool
	}{
		{"a.txt", 0, 1, []string{"1"}, true},
		{"a.txt", 1, 1, []string{"2"}, true},
		{"a.txt", 0, 2, []string{"1", "2"}, true},
		{"a.txt", 2, 5, []string{cutLine(long)}, false},
		{"a.txt", 3, 5, nil, false},
		{"empty.txt", 0, 5, nil, false},
	} {
		lines, more, err := f.ReadLines(context.Background(), c.rel, c.offset, c.limit)
		must(t, err)
		if !slices.Equal(lines, c.want) || more != c.more {
			t.Errorf("%s from %d, %d lines: %q, more %v", c.rel, c.offset, c.limit, lines, more)
		}
	}
	for rel, want := range map[string]error{"key.txt": errSecret, "../a.txt": codewalk.ErrOutside, "none.txt": errNoFile} {
		if lines, _, err := f.ReadLines(context.Background(), rel, 0, 5); !errors.Is(err, want) || lines != nil {
			t.Errorf("%s: %q, %v", rel, lines, err)
		}
	}
	for _, bad := range []struct {
		rel           string
		offset, limit int
	}{{"", 0, 1}, {"a.txt", -1, 1}, {"a.txt", 0, 0}} {
		if _, _, err := f.ReadLines(context.Background(), bad.rel, bad.offset, bad.limit); err == nil {
			t.Errorf("%+v is not refused", bad)
		}
	}
}

// swapFolder is a repository with src/a.txt, which the tools show, and
// texts of "needle" they must not.
func swapFolder(t *testing.T) (string, *Folder) {
	t.Helper()
	dir := plainDir(t)
	gitInit(t, dir)
	write(t, dir, ".gitignore", "ignored/\n")
	write(t, dir, "src/a.txt", "plain\n")
	write(t, dir, "other/a.txt", "other\n")
	write(t, dir, "ignored/a.txt", "needle ignored\n")
	write(t, dir, "ignored-inside/.gitignore", "a.txt\n")
	write(t, dir, "ignored-inside/a.txt", "needle ignored\n")
	write(t, dir, "nested/a.txt", "needle nested\n")
	gitInit(t, filepath.Join(dir, "nested"))
	return dir, openFolder(t, dir)
}

// swaps change src/a.txt after it was judged and before it is opened.
var swaps = map[string]func(t *testing.T, dir string, f *Folder){
	"folder for a link leading out": func(t *testing.T, dir string, _ *Folder) {
		outside := plainDir(t)
		write(t, outside, "a.txt", "needle outside\n")
		must(t, os.Rename(filepath.Join(dir, "src"), filepath.Join(dir, "old")))
		must(t, os.Symlink(outside, filepath.Join(dir, "src")))
	},
	"folder for a link to an ignored one": func(t *testing.T, dir string, _ *Folder) {
		must(t, os.Rename(filepath.Join(dir, "src"), filepath.Join(dir, "old")))
		must(t, os.Symlink("ignored", filepath.Join(dir, "src")))
	},
	"folder for one that ignores the file": func(t *testing.T, dir string, _ *Folder) {
		must(t, os.Rename(filepath.Join(dir, "src"), filepath.Join(dir, "old")))
		must(t, os.Rename(filepath.Join(dir, "ignored-inside"), filepath.Join(dir, "src")))
	},
	"folder for a nested repository": func(t *testing.T, dir string, _ *Folder) {
		must(t, os.Rename(filepath.Join(dir, "src"), filepath.Join(dir, "old")))
		must(t, os.Rename(filepath.Join(dir, "nested"), filepath.Join(dir, "src")))
	},
	"file for a link leading out": func(t *testing.T, dir string, _ *Folder) {
		outside := plainDir(t)
		write(t, outside, "a.txt", "needle outside\n")
		must(t, os.Remove(filepath.Join(dir, "src", "a.txt")))
		must(t, os.Symlink(filepath.Join(outside, "a.txt"), filepath.Join(dir, "src", "a.txt")))
	},
	"file for a link to an ignored one": func(t *testing.T, dir string, _ *Folder) {
		must(t, os.Remove(filepath.Join(dir, "src", "a.txt")))
		must(t, os.Symlink("../ignored/a.txt", filepath.Join(dir, "src", "a.txt")))
	},
	// Only the opened file's identity tells: at the recheck all is as before.
	"file for a link, put back before the recheck": func(t *testing.T, dir string, f *Folder) {
		file := filepath.Join(dir, "src", "a.txt")
		must(t, os.Rename(file, file+".old"))
		must(t, os.Symlink("../ignored/a.txt", file))
		onSecrets(f, 1, func() {
			must(t, os.Remove(file))
			must(t, os.Rename(file+".old", file))
		})
	},
	"file for a pipe": func(t *testing.T, dir string, _ *Folder) {
		file := filepath.Join(dir, "src", "a.txt")
		must(t, os.Remove(file))
		must(t, syscall.Mkfifo(file, 0o600))
	},
}

func TestRead_SwapBetweenCheckAndOpen(t *testing.T) {
	for name, swap := range swaps {
		t.Run(name, func(t *testing.T) {
			dir, f := swapFolder(t)
			f.afterResolve = func(string) { swap(t, dir, f) }
			got, err := answer(f.read, readArgs{Path: "src/a.txt"})
			wantError(t, got, err, "the file changed while it was read; try again")
		})
	}
}

func TestRead_FileReplacedAfterOpen(t *testing.T) {
	dir, f := swapFolder(t)
	onSecrets(f, 2, func() {
		must(t, os.Rename(filepath.Join(dir, "other", "a.txt"), filepath.Join(dir, "src", "a.txt")))
	})
	got, err := answer(f.read, readArgs{Path: "src/a.txt"})
	wantError(t, got, err, "the file changed while it was read; try again")
}

// overwrites change src/a.txt in place, once it is open: it stays the same
// file.
var overwrites = map[string]string{
	"shorter":        "x\n",
	"longer":         "plain and more\n",
	"of equal size":  "PLAIN\n",
	"not text":       "\x00\x00\x00\x00\x00\x00",
	"cut to nothing": "",
}

// overwriteFolder is swapFolder whose src/a.txt is overwritten with text
// after its open.
func overwriteFolder(t *testing.T, text string) *Folder {
	t.Helper()
	dir, f := swapFolder(t)
	file := filepath.Join(dir, "src", "a.txt")
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(file, old, old))
	f.afterOpen = func(rel string) {
		if rel != "src/a.txt" {
			return
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Error(err)
		}
	}
	return f
}

func TestRead_OverwrittenInPlace(t *testing.T) {
	for name, text := range overwrites {
		t.Run(name, func(t *testing.T) {
			got, err := answer(overwriteFolder(t, text).read, readArgs{Path: "src/a.txt"})
			wantError(t, got, err, "the file changed while it was read; try again")
		})
	}
}

// readAll follows next_line to the end and returns the lines' texts,
// checking their numbers.
func readAll(t *testing.T, f *Folder, path string, lines int) []string {
	t.Helper()
	var out []string
	for from := 1; ; {
		r, err := f.read(context.Background(), readArgs{Path: path, FromLine: from, Lines: lines})
		must(t, err)
		if n := sizeOf(t, r); n > MaxResultBytes {
			t.Errorf("a page of %d bytes", n)
		}
		for row := range strings.SplitSeq(r.Text, "\n") {
			number, text, _ := strings.Cut(row, "\t")
			out = append(out, text)
			if number != strconv.Itoa(len(out)) {
				t.Fatalf("line %q at place %d", number, len(out))
			}
		}
		if r.NextLine == 0 {
			if r.TotalLines != len(out) {
				t.Errorf("total_lines = %d, want %d", r.TotalLines, len(out))
			}
			return out
		}
		from = r.NextLine
	}
}

func TestRead_Pages(t *testing.T) {
	dir := plainDir(t)
	var text strings.Builder
	for i := range 4500 {
		fmt.Fprintf(&text, "line %d <é>\n", i+1)
	}
	write(t, dir, "a.txt", text.String())
	f := openFolder(t, dir)
	for _, lines := range []int{0, 7, 2000} {
		got := readAll(t, f, "a.txt", lines)
		if strings.Join(got, "\n")+"\n" != text.String() || len(got) != 4500 {
			t.Errorf("pages of %d lines gave %d lines, not each line once", lines, len(got))
		}
	}
	r, err := f.read(context.Background(), readArgs{Path: "a.txt", FromLine: 4499, Lines: 1})
	if err != nil || r.Text != "4499\tline 4499 <é>" || r.FromLine != 4499 || r.TotalLines != 4500 || r.NextLine != 4500 {
		t.Errorf("read of one line = %+v, %v", r, err)
	}
	for _, tc := range []struct {
		args readArgs
		want string
	}{
		{readArgs{Path: "a.txt", FromLine: 4501}, "from_line 4501 is past the end: total_lines is 4500"},
		{readArgs{Path: "a.txt", FromLine: -1}, "from_line must be 1 or more"},
		{readArgs{Path: "a.txt", Lines: 2001}, "lines must be from 1 to 2000"},
		{readArgs{Path: "a.txt", Lines: -1}, "lines must be from 1 to 2000"},
	} {
		_, err := f.read(context.Background(), tc.args)
		wantError(t, fmt.Sprintf("read(%+v)", tc.args), err, tc.want)
	}
}

func TestRead_Text(t *testing.T) {
	dir := plainDir(t)
	f := openFolder(t, dir)
	for _, tc := range []struct {
		name, text string
		total      int
		want       string
	}{
		{"empty", "", 0, ""},
		{"no final newline", "a\nb", 2, "1\ta\n2\tb"},
		{"empty lines", "\na\n\n", 3, "1\t\n2\ta\n3\t"},
		{"CRLF", "a\r\nb\r\n", 2, "1\ta\n2\tb"},
		{"markup", "<a & b>\n", 1, "1\t<a & b>"},
		{"invalid UTF-8", "a\xffb\n", 1, "1\ta\ufffdb"},
	} {
		write(t, dir, "a.txt", tc.text)
		raw, err := answer(f.read, readArgs{Path: "a.txt"})
		must(t, err)
		var got readResult
		if err := json.Unmarshal([]byte(raw), &got); err != nil || !utf8.ValidString(raw) {
			t.Errorf("%s: %q is not valid JSON: %v", tc.name, raw, err)
		}
		if got.Text != tc.want || got.TotalLines != tc.total || got.NextLine != 0 || got.FromLine != 1 {
			t.Errorf("%s: read = %+v, want %q of %d lines", tc.name, got, tc.want, tc.total)
		}
		if tc.name == "markup" && !strings.Contains(raw, "<a & b>") {
			t.Errorf("markup arrives as %s", raw)
		}
	}
	write(t, dir, "a.txt", "")
	_, err := f.read(context.Background(), readArgs{Path: "a.txt", FromLine: 2})
	wantError(t, "empty file", err, "from_line 2 is past the end: total_lines is 0")
}

func TestRead_LongLine(t *testing.T) {
	dir := plainDir(t)
	whole := strings.Repeat("é", 2000)
	write(t, dir, "a.txt", whole+"\n"+whole+"x\nend\n")
	got := readAll(t, openFolder(t, dir), "a.txt", 0)
	want := []string{whole, whole + " [line cut at 2000 characters]", "end"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("the lines of 2000 and 2001 characters are not whole and cut")
	}
}

func TestRead_NotText(t *testing.T) {
	dir := plainDir(t)
	write(t, dir, "nul", "a\x00b")
	write(t, dir, "max", strings.Repeat("a", codewalk.MaxSearchBytes))
	write(t, dir, "over", strings.Repeat("a", codewalk.MaxSearchBytes+1))
	must(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
	f := openFolder(t, dir)
	if _, err := f.read(context.Background(), readArgs{Path: "max"}); err != nil {
		t.Errorf("a file of 5 MB: %v", err)
	}
	for _, rel := range []string{"nul", "over", "pipe"} {
		done := make(chan error, 1)
		go func() {
			_, err := f.read(context.Background(), readArgs{Path: rel})
			done <- err
		}()
		select {
		case err := <-done:
			wantError(t, rel, err, "not a text file of at most 5 MB")
		case <-time.After(10 * time.Second):
			t.Fatalf("read(%s) hangs", rel)
		}
	}
}

func TestResultSize_Read(t *testing.T) {
	page := func(pad string) readResult {
		text := strings.Repeat(strings.Repeat("\"", 199)+"\n", 40) + pad + "\n"
		r, err := readPage("a.txt", []byte(text), 1, 2000)
		must(t, err)
		return r
	}
	pad := exactly(t, "&", func(pad string) int { return sizeOf(t, page(pad)) })
	if r := page(pad); r.NextLine != 0 || !strings.HasSuffix(r.Text, pad) {
		t.Errorf("at the limit: next_line %d; want the whole file", r.NextLine)
	}
	r := page(pad + "&")
	if r.NextLine != 41 || strings.Count(r.Text, "\n") != 39 || sizeOf(t, r) > MaxResultBytes {
		t.Errorf("one over: next_line %d, %d bytes; want 41", r.NextLine, sizeOf(t, r))
	}
}

// TestFind: the real path of a file, and of one that is gone; a credential
// is refused there or not.
func TestFind(t *testing.T) {
	dir := plainDir(t)
	gitInit(t, dir)
	write(t, dir, "sub/a.txt", "a")
	write(t, dir, "key.txt", "k")
	must(t, os.Symlink("sub/a.txt", filepath.Join(dir, "link")))
	f := openFolder(t, dir, filepath.Join(dir, "key.txt"), filepath.Join(dir, "gone-key.txt"))
	ctx := context.Background()
	for rel, want := range map[string]Found{
		"sub/a.txt":    {Rel: "sub/a.txt"},
		"link":         {Rel: "sub/a.txt"},
		"sub/gone.txt": {Rel: "sub/gone.txt", Missing: true},
	} {
		got, err := f.Find(ctx, rel)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v, want %+v", rel, got, err, want)
		}
		must(t, f.StillFound(ctx, rel, got))
	}
	for _, rel := range []string{"key.txt", "gone-key.txt"} {
		if _, err := f.Find(ctx, rel); !errors.Is(err, errSecret) {
			t.Errorf("%s: %v, want a refusal", rel, err)
		}
	}
	if _, err := f.Find(ctx, ""); err == nil {
		t.Error("an empty path passed")
	}

	// Changed since: gone, or leading elsewhere.
	found, err := f.Find(ctx, "link")
	must(t, err)
	must(t, os.Remove(filepath.Join(dir, "link")))
	if err := f.StillFound(ctx, "link", found); !errors.Is(err, errChanged) {
		t.Errorf("a file that is gone: %v", err)
	}
	must(t, os.Symlink(t.TempDir(), filepath.Join(dir, "link")))
	if err := f.StillFound(ctx, "link", found); err == nil {
		t.Error("a link out of the folder passed")
	}
}
