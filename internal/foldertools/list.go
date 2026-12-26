package foldertools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"path"
	"path/filepath"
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
		want, err := f.newFilter(a.Under, a.Match)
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
// keeps.
func (f *Folder) files(ctx context.Context, want filter) iter.Seq2[codewalk.File, error] {
	return func(yield func(codewalk.File, error) bool) {
		secrets, err := f.newSecretCheck()
		if err != nil {
			yield(codewalk.File{}, err)
			return
		}
		for file, err := range codewalk.StrictFiles(ctx, f.root) {
			if err == nil && (!want.keeps(file.Rel) || secrets.holds(file.Rel)) {
				continue
			}
			if !yield(file, err) {
				return
			}
		}
	}
}

// filter is the under and match arguments of a list or search.
type filter struct {
	// under is "" or a subfolder with a final "/".
	under string
	// match is a glob, "" for every file.
	match string
}

func (f *Folder) newFilter(under, match string) (filter, error) {
	if match != "" && !pathglob.Valid(match) {
		return filter{}, argError(fmt.Sprintf("match is not a valid glob: %q", match))
	}
	dir := path.Clean(under)
	if path.IsAbs(dir) || dir == ".." || strings.HasPrefix(dir, "../") {
		return filter{}, codewalk.ErrOutside
	}
	if dir == "." {
		return filter{match: match}, nil
	}
	// Each step, since a link on the way would silently match nothing: files
	// are listed under their own path only.
	for i := range len(dir) + 1 {
		if i < len(dir) && dir[i] != '/' {
			continue
		}
		info, err := f.root.Lstat(filepath.FromSlash(dir[:i]))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return filter{}, fmt.Errorf("looking at the subfolder: %w", err)
		}
		if err != nil || !info.IsDir() {
			return filter{}, argError(fmt.Sprintf("under names no folder here: %q", under))
		}
	}
	return filter{under: dir + "/", match: match}, nil
}

// keeps reports whether rel is asked for. A name that is not valid UTF-8 is
// never: JSON would carry another name, which reads nothing.
func (w filter) keeps(rel string) bool {
	if !utf8.ValidString(rel) || !strings.HasPrefix(rel, w.under) {
		return false
	}
	if w.match == "" {
		return true
	}
	if !strings.Contains(w.match, "/") {
		rel = path.Base(rel)
	}
	return pathglob.Match(w.match, rel)
}
