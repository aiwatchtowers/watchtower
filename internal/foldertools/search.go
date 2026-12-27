package foldertools

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"sync"

	"watchtower/internal/codesearch"
)

const (
	defaultMatches = 50
	maxMatches     = 200
	maxContext     = 5
)

type searchArgs struct {
	Query   string `json:"query" jsonschema:"text to find in a line"`
	Regex   bool   `json:"regex,omitempty" jsonschema:"read query as a Go (RE2) regular expression"`
	Case    bool   `json:"case,omitempty" jsonschema:"match letter case; without it, case counts only when query has an upper-case letter"`
	Word    bool   `json:"word,omitempty" jsonschema:"whole words only"`
	Under   string `json:"under,omitempty" jsonschema:"only files below this subfolder"`
	Match   string `json:"match,omitempty" jsonschema:"glob on the path, or on the file name when it has no /; ** matches any number of folders"`
	Context int    `json:"context,omitempty" jsonschema:"lines to show before and after each match, 0 to 5 (default 0)"`
	Max     int    `json:"max,omitempty" jsonschema:"most matches to return, 1 to 200 (default 50)"`
}

type searchResult struct {
	Matches       []foundLine `json:"matches"`
	FilesSearched int         `json:"files_searched"`
	Truncated     bool        `json:"truncated"`
}

type foundLine struct {
	Path   string   `json:"path"`
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Before []string `json:"before"`
	After  []string `json:"after"`
}

func (f *Folder) search(ctx context.Context, a searchArgs) (searchResult, error) {
	return inPlace(f, func() (searchResult, error) {
		limit, err := argInRange("max", a.Max, defaultMatches, 1, maxMatches)
		if err != nil {
			return searchResult{}, err
		}
		around, err := argInRange("context", a.Context, 0, 0, maxContext)
		if err != nil {
			return searchResult{}, err
		}
		want, err := newFilter(a.Under, a.Match)
		if err != nil {
			return searchResult{}, err
		}
		reader := searchReader{folder: f, opened: map[string]fs.FileInfo{}}
		var found []codesearch.Match
		sum, err := codesearch.Run(ctx, f.root.Name(), codesearch.Options{
			Query: a.Query, Word: a.Word, Case: a.Case, Regex: a.Regex, Max: limit, Context: around,
			Files: f.files(ctx, want), Read: reader.read,
		}, func(m codesearch.Match) error {
			found = append(found, m)
			return nil
		})
		if errors.Is(err, codesearch.ErrInvalidQuery) {
			return searchResult{}, argError(clip(err.Error()))
		}
		if err != nil {
			return searchResult{}, err
		}
		kept, err := reader.recheck(ctx, found)
		if err != nil {
			return searchResult{}, err
		}
		missed := reader.failed || len(kept) < len(found)
		return searchPage(kept, sum.Files, sum.Truncated || missed)
	})
}

// searchReader opens the files of one search and remembers which file each
// path was.
type searchReader struct {
	folder *Folder
	mu     sync.Mutex
	opened map[string]fs.FileInfo
	// failed: a listed file could not be read, so its matches are missing.
	failed bool
}

// read is codesearch's Options.Read. The path is from this search's list,
// but the file may have been swapped since: recheck decides on what matched.
func (r *searchReader) read(rel string) ([]byte, error) {
	r.folder.afterResolve(rel)
	data, info, err := r.folder.openAndRead(rel)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.failed = true
		return nil, err
	}
	r.opened[rel] = info
	return data, nil
}

// recheck keeps the matches of files that a second listing still has and
// that are the files read. One listing answers for all of them, where asking
// for each path would start several git processes a file.
func (r *searchReader) recheck(ctx context.Context, found []codesearch.Match) ([]codesearch.Match, error) {
	unseen := map[string]bool{}
	for _, m := range found {
		unseen[m.Path] = true
	}
	if len(unseen) == 0 {
		return nil, nil
	}
	same := map[string]bool{}
	for file, err := range r.folder.files(ctx, filter{}) {
		if err != nil {
			return nil, err
		}
		if !unseen[file.Rel] {
			continue
		}
		delete(unseen, file.Rel)
		same[file.Rel] = r.folder.isFile(file.Rel, r.opened[file.Rel])
		if len(unseen) == 0 {
			break
		}
	}
	return slices.DeleteFunc(slices.Clone(found), func(m codesearch.Match) bool { return !same[m.Path] }), nil
}

// searchPage is the result for the matches found, one row for each line.
func searchPage(found []codesearch.Match, files int, truncated bool) (searchResult, error) {
	slices.SortFunc(found, func(x, y codesearch.Match) int {
		return cmp.Or(cmp.Compare(x.Path, y.Path), cmp.Compare(x.Line, y.Line), cmp.Compare(x.Col, y.Col))
	})
	rows := make([]foundLine, 0, len(found))
	for _, m := range found {
		// A further match in a line repeats the row, unless the line is long
		// and the text shown is another part of it.
		if n := len(rows); n > 0 && rows[n-1].Path == m.Path && rows[n-1].Line == m.Line && rows[n-1].Text == m.Text {
			continue
		}
		rows = append(rows, foundLine{Path: m.Path, Line: m.Line, Text: m.Text, Before: m.Before, After: m.After})
	}
	page := func(k int) searchResult {
		return searchResult{Matches: rows[:k], FilesSearched: files, Truncated: truncated || k < len(rows)}
	}
	// fit always gives one row, so the first must fit alone.
	for len(rows) > 0 {
		text, err := encode(page(1))
		if err != nil {
			return searchResult{}, err
		}
		if len(text) <= MaxResultBytes || !rows[0].dropContext() {
			break
		}
		truncated = true
	}
	return fit(len(rows), page)
}

// dropContext takes away the context line farthest from the match, of two as
// far the one before it. It is false when there is none.
func (l *foundLine) dropContext() bool {
	switch {
	case len(l.Before)+len(l.After) == 0:
		return false
	case len(l.Before) >= len(l.After):
		l.Before = l.Before[1:]
	default:
		l.After = l.After[:len(l.After)-1]
	}
	return true
}
