package foldertools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"watchtower/internal/codesearch"
)

func rows(r searchResult) []string {
	out := []string{}
	for _, m := range r.Matches {
		out = append(out, fmt.Sprintf("%s:%d:%s", m.Path, m.Line, m.Text))
	}
	return out
}

func TestSearch(t *testing.T) {
	dir := plainDir(t)
	write(t, dir, "b.txt", "one\nneedle b2\nthree\nNeedle b4\n")
	write(t, dir, "a.txt", "needles a1 needles\n")
	write(t, dir, "src/c.go", "a needle.c\n")
	f := openFolder(t, dir)
	for _, tc := range []struct {
		args      searchArgs
		want      []string
		truncated bool
	}{
		// A line with two matches is one row.
		{searchArgs{Query: "needle"}, []string{"a.txt:1:needles a1 needles", "b.txt:2:needle b2", "b.txt:4:Needle b4", "src/c.go:1:a needle.c"}, false},
		{searchArgs{Query: "needle", Case: true, Word: true}, []string{"b.txt:2:needle b2", "src/c.go:1:a needle.c"}, false},
		{searchArgs{Query: `^needle\s`, Regex: true}, []string{"b.txt:2:needle b2", "b.txt:4:Needle b4"}, false},
		{searchArgs{Query: "needle", Under: "src"}, []string{"src/c.go:1:a needle.c"}, false},
		{searchArgs{Query: "needle", Match: "b.*", Max: 2}, []string{"b.txt:2:needle b2", "b.txt:4:Needle b4"}, false},
		{searchArgs{Query: "needle", Match: "b.*", Max: 1}, []string{"b.txt:2:needle b2"}, true},
		{searchArgs{Query: "absent"}, []string{}, false},
	} {
		got, err := f.search(context.Background(), tc.args)
		if err != nil || !slices.Equal(rows(got), tc.want) || got.Truncated != tc.truncated {
			t.Errorf("search(%+v) = %q, truncated %v, %v; want %q, %v", tc.args, rows(got), got.Truncated, err, tc.want, tc.truncated)
		}
	}
	got, err := f.search(context.Background(), searchArgs{Query: "b2", Context: 1})
	if err != nil || len(got.Matches) != 1 || !slices.Equal(got.Matches[0].Before, []string{"one"}) ||
		!slices.Equal(got.Matches[0].After, []string{"three"}) || got.FilesSearched != 3 {
		t.Errorf("search with context = %+v, %v", got, err)
	}
	for _, tc := range []struct {
		args searchArgs
		want string
	}{
		{searchArgs{}, "invalid query: the query is empty"},
		{searchArgs{Query: "(", Regex: true}, "invalid query: parsing the regexp: error parsing regexp: missing closing ): `(`"},
		{searchArgs{Query: "x", Max: 201}, "max must be from 1 to 200"},
		{searchArgs{Query: "x", Max: -1}, "max must be from 1 to 200"},
		{searchArgs{Query: "x", Context: 6}, "context must be from 0 to 5"},
	} {
		_, err := f.search(context.Background(), tc.args)
		wantError(t, fmt.Sprintf("search(%+v)", tc.args), err, tc.want)
	}
}

func TestSearch_DefaultMax(t *testing.T) {
	dir := plainDir(t)
	write(t, dir, "a.txt", strings.Repeat("needle\n", 51))
	got, err := openFolder(t, dir).search(context.Background(), searchArgs{Query: "needle"})
	if err != nil || len(got.Matches) != 50 || !got.Truncated {
		t.Errorf("%d matches, truncated %v, %v; want 50, true", len(got.Matches), got.Truncated, err)
	}
}

// A file swapped after the listing never shows its new text, and the
// result says that it is not complete.
func TestSearch_SwapAfterListing(t *testing.T) {
	for name, swap := range swaps {
		t.Run(name, func(t *testing.T) {
			dir, f := swapFolder(t)
			var once sync.Once
			f.afterResolve = func(rel string) {
				if rel == "src/a.txt" {
					once.Do(func() { swap(t, dir, f) })
				}
			}
			got, err := f.search(context.Background(), searchArgs{Query: "needle"})
			if err != nil || len(got.Matches) != 0 || !got.Truncated {
				t.Errorf("search = %+v, %v; want no match and truncated", got, err)
			}
		})
	}
}

func TestSearch_FileReplacedAfterOpen(t *testing.T) {
	dir, f := swapFolder(t)
	onSecrets(f, 2, func() {
		must(t, os.Rename(filepath.Join(dir, "other", "a.txt"), filepath.Join(dir, "src", "a.txt")))
	})
	got, err := f.search(context.Background(), searchArgs{Query: "plain"})
	if err != nil || len(got.Matches) != 0 || !got.Truncated {
		t.Errorf("search = %+v, %v; want no match and truncated", got, err)
	}
}

func TestSearch_OverwrittenInPlace(t *testing.T) {
	for name, text := range overwrites {
		t.Run(name, func(t *testing.T) {
			got, err := overwriteFolder(t, text).search(context.Background(), searchArgs{Query: "plain"})
			if err != nil || len(got.Matches) != 0 || !got.Truncated {
				t.Errorf("search = %+v, %v; want no match and truncated", got, err)
			}
		})
	}
}

// One match whose context alone is over the limit loses the lines farthest
// from it, and says so.
func TestResultSize_SearchOneMatch(t *testing.T) {
	for name, char := range map[string]string{"not UTF-8": "\xff", "four bytes": "\U0001F600", "escaped": "\x01"} {
		t.Run(name, func(t *testing.T) {
			line := func(i int) string { return fmt.Sprint(i) + strings.Repeat(char, 398) }
			page := func(path string, further int) searchResult {
				found := []codesearch.Match{{Path: path, Line: 6, Text: line(5),
					Before: []string{line(0), line(1), line(2), line(3), line(4)}, After: []string{line(6), line(7), line(8), line(9), line(10)}}}
				for i := range further {
					found = append(found, codesearch.Match{Path: path, Line: 50 + i, Text: "x", Before: []string{}, After: []string{}})
				}
				r, err := searchPage(found, 7, false)
				must(t, err)
				if n := sizeOf(t, r); n > MaxResultBytes {
					t.Errorf("a result of %d bytes", n)
				}
				if len(r.Matches) == 0 || r.Matches[0].Text != line(5) {
					t.Fatalf("the matched line is not there: %d matches", len(r.Matches))
				}
				return r
			}
			if name == "four bytes" { // 11 lines are 17.6 KB
				if r := page("a", 0); len(r.Matches[0].Before) != 4 || len(r.Matches[0].After) != 5 || !r.Truncated {
					t.Errorf("%d lines before and %d after, truncated %v; want 4, 5, true", len(r.Matches[0].Before), len(r.Matches[0].After), r.Truncated)
				}
				return
			}
			// A line is 2.4 KB: six fit.
			for _, further := range []int{0, 1} {
				r := page("a", further)
				m := r.Matches[0]
				if !slices.Equal(m.Before, []string{line(3), line(4)}) || !slices.Equal(m.After, []string{line(6), line(7), line(8)}) || !r.Truncated {
					t.Errorf("%d lines before and %d after, truncated %v; want the 2 and 3 nearest, true", len(m.Before), len(m.After), r.Truncated)
				}
			}
		})
	}
}

// A match that fills the limit to the byte is whole; one byte more costs it
// one line.
func TestResultSize_SearchOneMatchAtTheLimit(t *testing.T) {
	for name, char := range map[string]string{"not UTF-8": "\xff", "four bytes": "\U0001F600"} {
		t.Run(name, func(t *testing.T) {
			line := strings.Repeat(char, 1200/len(strings.Trim(jsonOf(t, char), `"`)))
			page := func(pad string) searchResult {
				r, err := searchPage([]codesearch.Match{{Path: "a.txt", Line: 6, Text: line + pad,
					Before: slices.Repeat([]string{line}, 5), After: slices.Repeat([]string{line}, 5)}}, 7, false)
				must(t, err)
				return r
			}
			pad := exactly(t, "&", func(pad string) int { return sizeOf(t, page(pad)) })
			if r := page(pad); sizeOf(t, r) != MaxResultBytes || r.Truncated || len(r.Matches[0].Before) != 5 || len(r.Matches[0].After) != 5 {
				t.Errorf("at the limit: %d bytes, %d lines before and %d after, truncated %v", sizeOf(t, r), len(r.Matches[0].Before), len(r.Matches[0].After), r.Truncated)
			}
			r := page(pad + "&")
			if sizeOf(t, r) > MaxResultBytes || !r.Truncated || r.Matches[0].Text != line+pad+"&" || len(r.Matches[0].Before) != 4 || len(r.Matches[0].After) != 5 {
				t.Errorf("one over: %d bytes, %d lines before and %d after, truncated %v", sizeOf(t, r), len(r.Matches[0].Before), len(r.Matches[0].After), r.Truncated)
			}
		})
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	text, err := encode(v)
	must(t, err)
	return text
}

// The same through the tool, on a file.
func TestResultSize_SearchOneMatchInAFile(t *testing.T) {
	dir := plainDir(t)
	lines := slices.Repeat([]string{strings.Repeat("\xff", 400)}, 11)
	lines[5] = "needle" + strings.Repeat("\xff", 394)
	write(t, dir, "a.txt", strings.Join(lines, "\n"))
	r, err := openFolder(t, dir).search(context.Background(), searchArgs{Query: "needle", Context: 5})
	must(t, err)
	if n := sizeOf(t, r); n > MaxResultBytes || !r.Truncated || len(r.Matches) != 1 || !strings.HasPrefix(r.Matches[0].Text, "needle") {
		t.Errorf("%d bytes, %d matches, truncated %v", n, len(r.Matches), r.Truncated)
	}
}

func TestResultSize_Search(t *testing.T) {
	page := func(pad string) searchResult {
		var found []codesearch.Match
		for i := range 100 {
			found = append(found, codesearch.Match{Path: "a.txt", Line: i + 1, Text: strings.Repeat("<", 90), Before: []string{}, After: []string{}})
		}
		found[99].Text += pad
		r, err := searchPage(found, 7, false)
		must(t, err)
		return r
	}
	pad := exactly(t, "&", func(pad string) int { return sizeOf(t, page(pad)) })
	if r := page(pad); len(r.Matches) != 100 || r.Truncated {
		t.Errorf("at the limit: %d matches, truncated %v; want all", len(r.Matches), r.Truncated)
	}
	r := page(pad + "&")
	if len(r.Matches) != 99 || !r.Truncated || r.FilesSearched != 7 {
		t.Errorf("one over: %d matches, truncated %v; want 99, true", len(r.Matches), r.Truncated)
	}
}
