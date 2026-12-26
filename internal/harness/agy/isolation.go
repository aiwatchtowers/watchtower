package agy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"watchtower/internal/aiconsent"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// Every LLM call of ours, chat and background alike, runs on a private agy
// root, never on the owner's ~/.gemini. So none of the owner's settings, MCP
// servers, hooks or saved approvals reach a call, and our conversations stay
// out of the owner's list. A call whose root cannot be made, or that agy
// refuses, fails: it is never repeated on the normal root.
//
// agy's sign-in works from any root, but not from another HOME. So HOME stays,
// and the root is given by two flags that must be relative to it (L0 facts).
//
// Writers of the root: Watchtower, which only creates it and narrows its mode
// (any number of our processes at once: both steps give the same end state),
// and every agy process that Watchtower starts for a call, which writes its
// configuration and its conversations, prompts included. agy offers no delete
// of a session and those files can be in use by another call, so nothing
// removes them in v1. What a killed run left is used again as it is.

// ErrIsolationUnavailable is why a call did not run: agy could not be kept
// apart from the owner's own root.
var ErrIsolationUnavailable = errors.New("isolation_unavailable")

// privateHome is the private root, relative to HOME. It is under
// config.DataRoot; its dot keeps it from being taken for a workspace.
const privateHome = ".local/share/watchtower/.agy-home"

// The two folders agy gets in the private root.
const (
	geminiFolder = "gemini" // --gemini-dir
	dataFolder   = "data"   // --app-data-dir
)

// privateRoot makes the private root in the HOME of env ready and returns it
// with the flags that put agy there.
func privateRoot(env []string) (root string, args []string, err error) {
	home := envValue(env, "HOME")
	if !filepath.IsAbs(home) {
		return "", nil, errors.New("HOME is not an absolute path")
	}
	root = filepath.Join(home, privateHome)
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return "", nil, err
	}
	if err := os.Mkdir(root, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", nil, err
	}
	if err := narrow(root); err != nil {
		return "", nil, err
	}
	// agy makes these itself. One that is a link would lead out of the root.
	for _, name := range []string{geminiFolder, dataFolder} {
		if err := narrow(filepath.Join(root, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", nil, err
		}
	}
	return root, []string{"--gemini-dir", privateHome + "/" + geminiFolder, "--app-data-dir", privateHome + "/" + dataFolder}, nil
}

// narrow makes the folder at path 0700. It fails on a link, on anything that
// is no folder and on a folder of another user. All steps are on one open
// folder, so nothing can be swapped in between them.
func narrow(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Geteuid() {
		return errors.New("the private folder belongs to another user")
	}
	if info.Mode().Perm() == 0o700 {
		return nil
	}
	if err := f.Chmod(0o700); err != nil {
		return err
	}
	if info, err = f.Stat(); err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 { // a volume without modes
		return fmt.Errorf("the private folder has the mode %o", info.Mode().Perm())
	}
	return nil
}

// isolationError types cause as a call that could not be isolated.
func isolationError(chat bool, cause error) error {
	text := "Antigravity can't run background tasks on this Mac"
	if chat {
		text = "Antigravity can't run on this Mac"
	}
	return providers.WithFailure(string(ID), providers.Capability, digest.WithCause(logredact.Errorf(
		text+": its private folder cannot be used (%w): %s", ErrIsolationUnavailable, logredact.Text(cause.Error())), digest.ErrAICall))
}

// callEnv is base for an agy child: the origin of ctx and no workbench row.
// With the row, an agy hook could write the state of a call made inside a
// workbench terminal to that terminal's session. HOME stays (privateRoot).
func callEnv(ctx context.Context, base []string) []string {
	env := make([]string, 0, len(base)+2)
	for _, kv := range aiconsent.OwnerEnv(base) {
		if !strings.HasPrefix(kv, aiconsent.TerminalSessionEnv+"=") {
			env = append(env, kv)
		}
	}
	return append(env, aiconsent.ChildEnv(ctx)...)
}

// envValue is the value of name in env, the last one when it is there twice.
func envValue(env []string, name string) string {
	value := ""
	for _, kv := range env {
		if v, found := strings.CutPrefix(kv, name+"="); found {
			value = v
		}
	}
	return value
}

// callFolder is a fresh 0700 folder for one agent, under root ("" = the temp
// folder), with the empty folder work in it for agy to run in: agy reads its
// working folder without asking. A killed process leaves it. In the temp
// folder the stale-temp sweep knows the name and passes over a held one; under
// a media root its own sweep knows the other name and goes by age alone.
func callFolder(root string) (work string, remove func(), err error) {
	pattern := "media-call-"
	if root == "" {
		pattern = fsutil.AgentCallTempPrefix
	}
	dir, err := os.MkdirTemp(root, pattern)
	if err != nil {
		return "", nil, err
	}
	release, err := fsutil.HoldTempHome(dir)
	remove = func() { _ = os.RemoveAll(dir); release() }
	work = filepath.Join(dir, "work")
	if err == nil {
		err = os.Mkdir(work, 0o700)
	}
	if err != nil {
		remove()
		return "", nil, err
	}
	return work, remove, nil
}
