package foldertools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/codewalk"
)

func paths(r listResult) []string {
	out := []string{}
	for _, f := range r.Files {
		out = append(out, f.Path)
	}
	return out
}

// allPages follows next_after to the end.
func allPages(t *testing.T, f *Folder) (sizes []int, all []string) {
	t.Helper()
	for after := ""; ; {
		r, err := f.list(context.Background(), listArgs{After: after})
		must(t, err)
		if n := sizeOf(t, r); n > MaxResultBytes {
			t.Errorf("a page of %d bytes", n)
		}
		sizes = append(sizes, len(r.Files))
		all = append(all, paths(r)...)
		if r.NextAfter == "" || len(r.Files) == 0 {
			return sizes, all
		}
		after = r.NextAfter
	}
}

func TestList_Pages(t *testing.T) {
	dir := plainDir(t)
	var want []string
	for i := range 1001 {
		want = append(want, fmt.Sprintf("%04d.txt", i))
		write(t, dir, want[i], "x")
	}
	sizes, all := allPages(t, openFolder(t, dir))
	if !slices.Equal(sizes, []int{500, 500, 1}) || !slices.Equal(all, want) {
		t.Errorf("pages of %v files, %d in all; want 500, 500, 1 and each file once, sorted", sizes, len(all))
	}
}

func TestList_PagesCutBySize(t *testing.T) {
	dir := plainDir(t)
	var want []string
	for i := range 450 {
		want = append(want, fmt.Sprintf("%04d%s.txt", i, strings.Repeat("&", 150)))
		write(t, dir, want[i], "x")
	}
	sizes, all := allPages(t, openFolder(t, dir))
	if len(sizes) < 2 || !slices.Equal(all, want) {
		t.Errorf("pages of %v files, %d in all; want each file once", sizes, len(all))
	}
}

func TestList_Empty(t *testing.T) {
	got, err := answer(openFolder(t, plainDir(t)).list, listArgs{})
	if err != nil || got != `{"files":[]}` {
		t.Errorf("list = %s, %v", got, err)
	}
}

func TestList_Match(t *testing.T) {
	dir := plainDir(t)
	for _, rel := range []string{"a.go", "a.txt", "src/a.go", "src/sub/b.go", "src/sub/b.txt", "srcs/c.go"} {
		write(t, dir, rel, "12345")
	}
	must(t, os.Symlink("src", filepath.Join(dir, "link")))
	must(t, os.Symlink(t.TempDir(), filepath.Join(dir, "out")))
	f := openFolder(t, dir)
	for _, tc := range []struct {
		under, match string
		want         []string
	}{
		{"", "*.go", []string{"a.go", "src/a.go", "src/sub/b.go", "srcs/c.go"}},
		{"", "src/**/*.go", []string{"src/a.go", "src/sub/b.go"}},
		{"", "src/*.go", []string{"src/a.go"}},
		{"", "**/b.*", []string{"src/sub/b.go", "src/sub/b.txt"}},
		{"src", "", []string{"src/a.go", "src/sub/b.go", "src/sub/b.txt"}},
		{"./src/", "*.txt", []string{"src/sub/b.txt"}},
		{"src/sub", "src/**/*.go", []string{"src/sub/b.go"}},
		{".", "a.*", []string{"a.go", "a.txt", "src/a.go"}},
		{"src", "nothing", []string{}},
	} {
		got, err := f.list(context.Background(), listArgs{Under: tc.under, Match: tc.match})
		if err != nil || !slices.Equal(paths(got), tc.want) {
			t.Errorf("list(under %q, match %q) = %q, %v; want %q", tc.under, tc.match, paths(got), err, tc.want)
		}
		if err == nil && len(got.Files) > 0 && got.Files[0].Size != 5 {
			t.Errorf("size = %d, want 5", got.Files[0].Size)
		}
	}
	const badGlob = `match is not a valid glob: "%s"`
	const noFolder = `under names no folder here: "%s"`
	for _, tc := range []struct{ under, match, want string }{
		{"", "[", fmt.Sprintf(badGlob, "[")},
		{"", "/a.go", fmt.Sprintf(badGlob, "/a.go")},
		{"..", "", "outside the folder"},
		{"src/../../x", "", "outside the folder"},
		{dir, "", "outside the folder"},
		{"missing", "", fmt.Sprintf(noFolder, "missing")},
		{"a.go", "", fmt.Sprintf(noFolder, "a.go")},
		{"link", "", fmt.Sprintf(noFolder, "link")},
		{"link/sub", "", fmt.Sprintf(noFolder, "link/sub")},
		{"out", "", fmt.Sprintf(noFolder, "out")},
	} {
		_, err := f.list(context.Background(), listArgs{Under: tc.under, Match: tc.match})
		wantError(t, fmt.Sprintf("list(under %q, match %q)", tc.under, tc.match), err, tc.want)
		_, err = f.search(context.Background(), searchArgs{Query: "1", Under: tc.under, Match: tc.match})
		wantError(t, fmt.Sprintf("search(under %q, match %q)", tc.under, tc.match), err, tc.want)
	}
}

// JSON would carry such a name as another one, which reads nothing.
func TestFilter_NameThatIsNoText(t *testing.T) {
	if (filter{}).keeps("a\xff.txt") || !(filter{}).keeps("é.txt") {
		t.Error("only the name that is not valid UTF-8 is to be left out")
	}
}

func TestResultSize_List(t *testing.T) {
	files := func(pad string) []codewalk.File {
		var out []codewalk.File
		for i := range 300 {
			out = append(out, codewalk.File{Rel: fmt.Sprintf("%03d%s", i, strings.Repeat("<", 90)), Size: 7})
		}
		out[299].Rel += pad
		return out
	}
	page := func(pad string) listResult {
		r, err := listPage(files(pad))
		must(t, err)
		return r
	}
	pad := exactly(t, "&", func(pad string) int { return sizeOf(t, page(pad)) })
	if r := page(pad); len(r.Files) != 300 || r.NextAfter != "" {
		t.Errorf("at the limit: %d files, next_after %q; want all", len(r.Files), r.NextAfter)
	}
	r := page(pad + "&")
	if n := len(r.Files); n != 299 || r.NextAfter != r.Files[n-1].Path || sizeOf(t, r) > MaxResultBytes {
		t.Errorf("one over: %d files, next_after %q, %d bytes; want 299 files", n, r.NextAfter, sizeOf(t, r))
	}
}
