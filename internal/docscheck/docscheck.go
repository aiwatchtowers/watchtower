// Package docscheck keeps the repository's documents from rotting: a link, a
// repo path or a doc citation that leads nowhere, a feature note the index
// does not list, a folder docs/README.md does not explain. Its test runs the
// rules over this checkout (`make docs-check`, and CI's Docs Check job on
// every change).
//
// Standard library only, so that job compiles in seconds.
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

// Exemption leaves one finding out, for a reason. One that no longer matches
// anything is an error of its own, so the list can only shrink.
type Exemption struct {
	File, Target, Reason string
}

// Repo is the set of files the rules look at.
type Repo struct {
	fsys  fs.FS
	files []string
	// known holds every file and every folder that has one.
	known map[string]bool
	pages map[string]map[string]bool
}

// NewRepo takes the repo's files as slash-separated paths from its root.
// Existence is judged by this list, not by the disk: a build output or a
// wrong letter case on macOS must not count as the file.
func NewRepo(fsys fs.FS, files []string) *Repo {
	r := &Repo{fsys: fsys, files: slices.Sorted(slices.Values(files)), known: map[string]bool{".": true}, pages: map[string]map[string]bool{}}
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

// each runs fn over the files that match, and fails when none does: a rule
// that reads nothing would pass for ever.
func (r *Repo) each(rule string, match func(string) bool, fn func(file, text string) []Finding) ([]Finding, error) {
	var found []Finding
	var errs []error
	n := 0
	for _, f := range r.files {
		if !match(f) {
			continue
		}
		n++
		text, err := r.read(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		found = append(found, fn(f, text)...)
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
			if e.File == f.File && e.Target == f.Target {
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

func joinErrs(err error, more []error) error { return errors.Join(append([]error{err}, more...)...) }
