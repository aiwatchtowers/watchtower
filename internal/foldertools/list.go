package foldertools

import (
	"cmp"
	"context"
	"fmt"
	"iter"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"watchtower/internal/codewalk"
	"watchtower/internal/pathglob"
)

// maxListFiles is the most files on one page of folder_list.
const maxListFiles = 500

type listArgs struct {
	Under string `json:"under,omitempty" jsonschema:"only files below this subfolder"`
	Match string `json:"match,omitempty" jsonschema:"glob on the path, or on the file name when it has no /; ** matches any number of folders"`
	After string `json:"after,omitempty" jsonschema:"next_after of the previous page"`
}

type listResult struct {
	Files     []listedFile `json:"files"`
	NextAfter string       `json:"next_after,omitempty"`
}

type listedFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

func (f *Folder) list(ctx context.Context, a listArgs) (listResult, error) {
	return inPlace(f, func() (listResult, error) {
		want, err := newFilter(a.Under, a.Match)
		if err != nil {
			return listResult{}, err
		}
		var files []codewalk.File
		for file, err := range f.files(ctx, want) {
			if err != nil {
				return listResult{}, err
			}
			if file.Rel > a.After {
				files = append(files, file)
			}
		}
		slices.SortFunc(files, func(x, y codewalk.File) int { return cmp.Compare(x.Rel, y.Rel) })
		return listPage(files)
	})
}

// listPage is the first page of files, sorted by path.
func listPage(files []codewalk.File) (listResult, error) {
	shown := make([]listedFile, 0, maxListFiles)
	for _, file := range files[:min(len(files), maxListFiles)] {
		shown = append(shown, listedFile{Path: file.Rel, Size: file.Size})
	}
	return fit(len(shown), func(k int) listResult {
		r := listResult{Files: shown[:k]}
		if k > 0 && k < len(files) {
			r.NextAfter = shown[k-1].Path
		}
		return r
	})
}

// files yields the files the tools may show, in no fixed order, that want
// asks for. It ends with an error when none lies below want.under.
func (f *Folder) files(ctx context.Context, want filter) iter.Seq2[codewalk.File, error] {
	return func(yield func(codewalk.File, error) bool) {
		secrets, err := f.newSecretCheck()
		if err != nil {
			yield(codewalk.File{}, err)
			return
		}
		below := want.under == ""
		for file, err := range codewalk.StrictFiles(ctx, f.root) {
			if err != nil {
				yield(codewalk.File{}, err)
				return
			}
			if !want.covers(file.Rel) {
				continue
			}
			matches := want.matches(file.Rel)
			// Past the first file below under, only a match needs the check.
			if (below && !matches) || secrets.holds(file.Rel) {
				continue
			}
			below = true
			if matches && !yield(file, nil) {
				return
			}
		}
		if !below {
			yield(codewalk.File{}, errNoneUnder)
		}
	}
}

// errNoneUnder is the same for a folder that is not there and for one whose
// files are not shown: which of the two it is must not be told.
const errNoneUnder = argError("under names no folder with files shown here")

// filter is the under and match arguments of a list or search.
type filter struct {
	// under is "" or a subfolder with a final "/".
	under string
	// match is a glob, "" for every file.
	match string
}

func newFilter(under, match string) (filter, error) {
	if match != "" && !pathglob.Valid(match) {
		return filter{}, argError(fmt.Sprintf("match is not a valid glob: %q", clip(match)))
	}
	dir := path.Clean(under)
	if path.IsAbs(dir) || dir == ".." || strings.HasPrefix(dir, "../") {
		return filter{}, codewalk.ErrOutside
	}
	if dir == "." {
		return filter{match: match}, nil
	}
	return filter{under: dir + "/", match: match}, nil
}

// covers reports whether rel is below under. A name that is not valid UTF-8
// never is: JSON would carry another name, which reads nothing.
func (w filter) covers(rel string) bool {
	return utf8.ValidString(rel) && strings.HasPrefix(rel, w.under)
}

// matches reports whether rel fits match.
func (w filter) matches(rel string) bool {
	if w.match == "" {
		return true
	}
	if !strings.Contains(w.match, "/") {
		rel = path.Base(rel)
	}
	return pathglob.Match(w.match, rel)
}
