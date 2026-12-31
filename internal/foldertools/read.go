package foldertools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"watchtower/internal/codewalk"
)

// maxReadLines is the most lines of one folder_read, and the default.
const maxReadLines = 2000

type readArgs struct {
	Path     string `json:"path" jsonschema:"the file, relative to the folder"`
	FromLine int    `json:"from_line,omitempty" jsonschema:"first line to return, from 1 (default 1)"`
	Lines    int    `json:"lines,omitempty" jsonschema:"most lines to return, 1 to 2000 (default 2000)"`
}

type readResult struct {
	Path       string `json:"path"`
	FromLine   int    `json:"from_line"`
	TotalLines int    `json:"total_lines"`
	Text       string `json:"text"`
	NextLine   int    `json:"next_line,omitempty"`
}

func (f *Folder) read(ctx context.Context, a readArgs) (readResult, error) {
	return inPlace(f, func() (readResult, error) {
		if a.Path == "" {
			return readResult{}, argError("path is empty")
		}
		from, err := argInRange("from_line", a.FromLine, 1, 1, math.MaxInt)
		if err != nil {
			return readResult{}, argError("from_line must be 1 or more")
		}
		lines, err := argInRange("lines", a.Lines, maxReadLines, 1, maxReadLines)
		if err != nil {
			return readResult{}, err
		}
		rel, data, err := f.readFile(ctx, a.Path)
		if err != nil {
			return readResult{}, err
		}
		return readPage(rel, data, from, lines)
	})
}

// ReadLines is up to limit lines of the file rel after its first offset, and
// whether more follow: folder_read's sandbox and line cut, without its line
// numbers. An offset past the end gives no lines.
func (f *Folder) ReadLines(ctx context.Context, rel string, offset, limit int) (lines []string, more bool, err error) {
	lines, err = inPlace(f, func() ([]string, error) {
		if rel == "" {
			return nil, argError("path is empty")
		}
		if offset < 0 || limit < 1 {
			return nil, argError("offset must be 0 or more and limit 1 or more")
		}
		_, data, err := f.readFile(ctx, rel)
		if err != nil || len(data) == 0 {
			return nil, err
		}
		var page []string
		n := 0
		for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
			if n++; n <= offset {
				continue
			}
			if len(page) == limit {
				more = true
				break
			}
			page = append(page, cutLine(strings.TrimSuffix(line, "\r")))
		}
		return page, nil
	})
	return lines, more && err == nil, err
}

// Found is what Find made of a path.
type Found struct {
	// Rel is the file's real path in the folder, with "/".
	Rel string
	// Missing: nothing is there now. Whether a file ever was, and that Rel
	// was not a folder then, is the caller's to check.
	Missing bool
}

// Find judges rel as ReadLines does, for a caller that has git compare the
// file: the path to give git, which leads through no link. A path where
// nothing is passes too when a file there would.
func (f *Folder) Find(ctx context.Context, rel string) (Found, error) {
	return inPlace(f, func() (Found, error) {
		if rel == "" {
			return Found{}, argError("path is empty")
		}
		found, err := f.resolve(ctx, rel)
		if !errors.Is(err, fs.ErrNotExist) || errors.Is(err, codewalk.ErrGit) {
			return Found{Rel: found}, err
		}
		// resolve has refused a credential's path already.
		missing, err := codewalk.StrictMissing(ctx, f.root, rel)
		return Found{Rel: missing, Missing: true}, err
	})
}

// StillFound is an error unless rel, asked again, is what found says: git
// went by path, and another process can have swapped a file or a folder on
// the way for a link meanwhile.
func (f *Folder) StillFound(ctx context.Context, rel string, found Found) error {
	again, err := f.Find(ctx, rel)
	if err != nil {
		return err
	}
	if again != found {
		return errChanged
	}
	return nil
}

// readFile is the file that asked names, by its real path. It is judged
// before the open and again after it, since another process can swap a file
// or a folder for a link in between.
func (f *Folder) readFile(ctx context.Context, asked string) (rel string, data []byte, err error) {
	if rel, err = f.resolve(ctx, asked); err != nil {
		return "", nil, err
	}
	f.afterResolve(rel)
	data, opened, err := f.openAndRead(rel)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errChanged, err) // resolve had opened it
	}
	again, err := f.resolve(ctx, asked)
	if isRefusal(err) {
		return "", nil, fmt.Errorf("%w: %w", errChanged, err)
	}
	if err != nil {
		return "", nil, err
	}
	if again != rel || !f.isFile(rel, opened) {
		return "", nil, errChanged
	}
	return rel, data, nil
}

// resolve is the real path of the file asked for, if the tools may show it.
func (f *Folder) resolve(ctx context.Context, asked string) (string, error) {
	secrets, err := f.newSecretCheck()
	if err != nil {
		return "", err
	}
	// Before the file is looked at: whether a credential is text, or there at
	// all, is not to be told. A path that leaves the folder is ErrOutside.
	if filepath.IsLocal(asked) && secrets.holds(asked) {
		return "", errSecret
	}
	rel, err := codewalk.StrictResolve(ctx, f.root, asked)
	if errors.Is(err, codewalk.ErrSkipped) && secrets.holdsTarget(asked) {
		return "", errSecret
	}
	if err != nil {
		return "", err
	}
	if secrets.holds(rel) {
		return "", errSecret
	}
	return rel, nil
}

// isRefusal reports whether err is an answer about the file, not a failure
// to find one.
func isRefusal(err error) bool {
	if errors.Is(err, codewalk.ErrGit) { // can wrap fs.ErrNotExist
		return false
	}
	for _, refusal := range []error{errSecret, codewalk.ErrOutside, codewalk.ErrNotListed, codewalk.ErrSkipped, fs.ErrNotExist} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// openAndRead is the text at rel and the file it is from, or errChanged when
// the file was written meanwhile and the text may be of two versions. The path
// may lead through a link by now: the caller judges it again before the text
// is used.
func (f *Folder) openAndRead(rel string) ([]byte, fs.FileInfo, error) {
	file, info, err := codewalk.OpenText(f.root, rel)
	if err != nil {
		return nil, nil, fmt.Errorf("opening the file: %w", err)
	}
	defer file.Close()
	f.afterOpen(rel)
	// The file can grow after OpenText has looked at its size.
	data, err := io.ReadAll(io.LimitReader(file, codewalk.MaxSearchBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("reading the file: %w", err)
	}
	if len(data) > codewalk.MaxSearchBytes {
		return nil, nil, codewalk.ErrSkipped
	}
	after, err := file.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("reading the file: %w", err)
	}
	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return nil, nil, errChanged
	}
	return data, info, nil
}

// readPage is one page of data: at most the given count of lines, from line
// from, each as "<number><tab><text>". A final newline starts no line.
func readPage(rel string, data []byte, from, lines int) (readResult, error) {
	total := 0
	var shown []string
	if len(data) > 0 {
		for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
			total++
			if total >= from && len(shown) < lines {
				shown = append(shown, fmt.Sprintf("%d\t%s", total, cutLine(strings.TrimSuffix(line, "\r"))))
			}
		}
	}
	if len(shown) == 0 && from > 1 {
		return readResult{}, argError(fmt.Sprintf("from_line %d is past the end: total_lines is %d", from, total))
	}
	return fit(len(shown), func(k int) readResult {
		r := readResult{Path: rel, FromLine: from, TotalLines: total, Text: strings.Join(shown[:k], "\n")}
		if k > 0 && from+k <= total {
			r.NextLine = from + k
		}
		return r
	})
}

// cutLine is line, or its first MaxLineChars characters and a mark.
func cutLine(line string) string {
	if utf8.RuneCountInString(line) <= MaxLineChars {
		return line
	}
	chars := 0
	for i := range line {
		if chars == MaxLineChars {
			return fmt.Sprintf("%s [line cut at %d characters]", line[:i], MaxLineChars)
		}
		chars++
	}
	return line
}
