package watchmanact

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"watchtower/internal/logredact"
	"watchtower/internal/reviewdiff"
)

// What git and gh say quotes local paths and repository text, so the errors of
// this package's runners have two views (FILES-01): Error(), which the logs
// print, names the failure and fingerprints that text; logredact.Full, which
// the owner's command output prints, shows it whole. The reason stored on an
// item, which its card and its agent show, is reasonText.

// gitError is an error of this package's git and gh runners, or of a path one
// of them used: it prints as safe does, words is the same message whole, and
// errors.Is and errors.As reach cause.
type gitError struct {
	safe, cause error
	words       string
}

func (e *gitError) Error() string   { return e.safe.Error() }
func (e *gitError) Unwrap() []error { return []error{e.safe, e.cause} }

// GitWords is the message whole. Its Error() reads the same but for
// fingerprints; an error it wraps shows there in its own Error() view.
func (e *gitError) GitWords() string { return e.words }

// gitErrorf is logredact.Errorf for such an error. safe holds the %w operands,
// so there is no separate cause.
func gitErrorf(format string, args ...any) error {
	return &gitError{safe: logredact.Errorf(format, args...), words: fmt.Errorf(format, args...).Error()}
}

// reasonText is err as a stored reason tells it (error, park_reason), which
// the owner's card, the item's agent and the goal chat's prompt show: git's
// and gh's words whole (a GitWords method marks them; sessionstart's refused
// worktree has one too), and any other two-view error in the chain, a
// provider's stderr or an HTTP body, in its Error() view. Never log it.
func reasonText(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if g, ok := e.(interface{ GitWords() string }); ok {
			text = strings.ReplaceAll(text, e.Error(), g.GitWords())
		}
		switch u := e.(type) { //nolint:errorlint // walk visits every link itself
		case interface{ Unwrap() []error }:
			for _, n := range u.Unwrap() {
				walk(n)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return text
}

// startError hides the local path of a process that could not be started
// ("chdir <folder>: …"); an exit error passes unchanged.
func startError(err error) error {
	var pe *fs.PathError
	if !errors.As(err, &pe) {
		return err
	}
	return gitErrorf("%s %s: %w", pe.Op, logredact.Text(pe.Path), pe.Err)
}

// hidePaths hides the local paths of a file-system error inside err, and the
// rest of the message stays; a link error, which names two, is hidden whole.
// also are paths an error without a file-system one inside may name in its
// text (fsutil.LockFile's wait does).
func hidePaths(err error, also ...string) error {
	if err == nil {
		return nil
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return &gitError{safe: logredact.Errorf("%s: %s", logredact.Class(err), logredact.Text(err.Error())), cause: err, words: err.Error()}
	}
	var pe *fs.PathError
	path := ""
	if errors.As(err, &pe) {
		path = pe.Path
	} else if i := slices.IndexFunc(also, func(p string) bool { return p != "" && strings.Contains(err.Error(), p) }); i >= 0 {
		path = also[i]
	}
	if path == "" {
		return err
	}
	parts := strings.Split(err.Error(), path)
	format, args := "%s", []any{parts[0]}
	for _, p := range parts[1:] {
		format += "%s%s"
		args = append(args, logredact.Text(path), p)
	}
	return &gitError{safe: logredact.Errorf(format, args...), cause: err, words: err.Error()}
}

// reviewError hides git's stderr in an error of the branch review
// (reviewdiff.GitExitError prints it).
func reviewError(err error) error {
	var ge *reviewdiff.GitExitError
	if !errors.As(err, &ge) {
		return hidePaths(err)
	}
	safe := logredact.Errorf("git %s: exit %d: %s", ge.Subcommand, ge.Code, logredact.Text(err.Error()))
	return &gitError{safe: safe, cause: err, words: err.Error()}
}
