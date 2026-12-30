package watchmanact

import (
	"errors"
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
// the owner's cards and command output print, shows it whole. A text an agent
// or a model gets, or that is stored where one is told it later (an item's
// error and park_reason), is Error() too.

// startError hides the local path of a process that could not be started
// ("chdir <folder>: …"); an exit error passes unchanged.
func startError(err error) error {
	var pe *fs.PathError
	if !errors.As(err, &pe) {
		return err
	}
	return logredact.Errorf("%s %s: %w", pe.Op, logredact.Text(pe.Path), pe.Err)
}

// errView is cause seen through safe: it prints as safe does, and errors.Is
// and errors.As still reach cause.
type errView struct{ safe, cause error }

func (e errView) Error() string   { return e.safe.Error() }
func (e errView) Unwrap() []error { return []error{e.safe, e.cause} }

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
		return errView{safe: logredact.Errorf("%s: %s", logredact.Class(err), logredact.Text(err.Error())), cause: err}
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
	return errView{safe: logredact.Errorf(format, args...), cause: err}
}

// reviewError hides git's stderr in an error of the branch review
// (reviewdiff.GitExitError prints it).
func reviewError(err error) error {
	var ge *reviewdiff.GitExitError
	if !errors.As(err, &ge) {
		return hidePaths(err)
	}
	safe := logredact.Errorf("git %s: exit %d: %s", ge.Subcommand, ge.Code, logredact.Text(err.Error()))
	return errView{safe: safe, cause: err}
}
