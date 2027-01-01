// Package docscheck keeps the repository's documents from rotting: a link, a
// repo path or a doc citation that leads nowhere, a feature note the index
// does not list, a folder docs/README.md does not explain. Its test runs the
// rules over this checkout (`make docs-check`, and CI's Docs Check job on
// every change).
//
// No dependency on the product's packages, so that job compiles in seconds.
//
// Known limits: of `path.Symbol` only the path is verified; paths in fenced
// code are not checked; an undefined [x][y] and a definition nothing uses are
// not reported; srcset is not read; in a test, only the first line of a block
// comment is.
package docscheck

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Finding is one thing wrong in one place.
type Finding struct {
	File string
	Line int
	// Target is what the line names; Exemptions match on it.
	Target  string
	Message string
}

func (f Finding) String() string { return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Message) }

// Exemption leaves findings out, for a reason. A Target that ends in /... also
// stands for everything below that folder. One that no longer matches anything
// is an error of its own.
type Exemption struct {
	File, Target, Reason string
}

// Repo is the set of files the rules look at.
type Repo struct {
	fsys  fs.FS
	files []string
	// known holds every file and every folder that has one.
	known map[string]bool
	docs  map[string]*document
}

// NewRepo takes the repo's files as slash-separated paths from its root.
// Existence is judged by this list, not by the disk: a build output or a
// wrong letter case on macOS must not count as the file.
func NewRepo(fsys fs.FS, files []string) *Repo {
	r := &Repo{fsys: fsys, files: slices.Sorted(slices.Values(files)), known: map[string]bool{".": true}, docs: map[string]*document{}}
	for _, f := range r.files {
		for p := f; p != "."; p = path.Dir(p) {
			r.known[p] = true
		}
	}
	return r
}

func (r *Repo) exists(p string) bool { return r.known[path.Clean(p)] }

func (r *Repo) read(file string) (string, error) {
	b, err := fs.ReadFile(r.fsys, file)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", file, err)
	}
	return string(b), nil
}

// document reads and parses a Markdown file, once.
func (r *Repo) document(file string) (*document, error) {
	if r.docs[file] == nil {
		raw, err := r.read(file)
		if err != nil {
			return nil, err
		}
		r.docs[file] = parseMarkdown(raw)
	}
	return r.docs[file], nil
}

// each runs fn over the files that match, and fails when none does: a rule
// that reads nothing would pass for ever.
func (r *Repo) each(rule string, match func(string) bool, fn func(file string) ([]Finding, error)) ([]Finding, error) {
	var found []Finding
	var errs []error
	n := 0
	for _, f := range r.files {
		if !match(f) {
			continue
		}
		n++
		out, err := fn(f)
		found = append(found, out...)
		errs = append(errs, err)
	}
	if n == 0 {
		errs = append(errs, fmt.Errorf("%s: found no files to check", rule))
	}
	return found, errors.Join(errs...)
}

// Check runs every rule. Errors are what kept a rule from doing its work, and
// must fail the caller just as findings do.
func (r *Repo) Check() ([]Finding, error) {
	var found []Finding
	var errs []error
	for _, rule := range []func() ([]Finding, error){r.Links, r.Paths, r.FeatureIndex, r.DocsTable, r.Citations} {
		f, err := rule()
		found = append(found, f...)
		errs = append(errs, err)
	}
	slices.SortFunc(found, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Message, b.Message))
	})
	return slices.Compact(found), errors.Join(errs...)
}

// Apply drops the exempt findings and reports the exemptions nothing needs.
func Apply(found []Finding, exempt []Exemption) (left []Finding, stale []Exemption) {
	used := make([]bool, len(exempt))
	for _, f := range found {
		skip := false
		for i, e := range exempt {
			target, tree := strings.CutSuffix(e.Target, "/...")
			if e.File == f.File && (f.Target == target || tree && under(f.Target, target)) {
				used[i], skip = true, true
			}
		}
		if !skip {
			left = append(left, f)
		}
	}
	for i, e := range exempt {
		if !used[i] {
			stale = append(stale, e)
		}
	}
	return left, stale
}

func under(p string, dirs ...string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return strings.HasPrefix(p, d+"/") })
}
