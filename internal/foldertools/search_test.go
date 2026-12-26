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

func TestResultSize_Search(t *testing.T) {
	page := func(pad string) searchResult {
		var found []codesearch.Match
		for i := range 100 {
			found = append(found, codesearch.Match{Path: "a.txt", Line: i + 1, Text: strings.Repeat("<", 300), Before: []string{}, After: []string{}})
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
