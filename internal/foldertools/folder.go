// Package foldertools serves one folder to a model through three read-only
// MCP tools: folder_list, folder_search and folder_read. They show the files
// codewalk's strict set lists, minus the account's credentials, and no other:
// not an ignored, hidden or outside file, not through a link, and not while
// another process swaps files or the whole folder.
package foldertools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"

	"watchtower/internal/chatsandbox"
	"watchtower/internal/codewalk"
)

const (
	// MaxResultBytes is the most text one result holds, as it is sent.
	MaxResultBytes = 40 << 10
	// MaxLineChars is where folder_read cuts a line.
	MaxLineChars = 2000
)

var (
	errMoved      = errors.New("the folder was moved or replaced")
	errChanged    = errors.New("the file changed while it was read; try again")
	errSecret     = errors.New("a credentials file, which is never shown")
	errNoFile     = errors.New("no such file in the folder")
	errNotText    = errors.New("not a text file of at most 5 MB")
	errUnreadable = errors.New("the folder could not be read")
)

// argError refuses an argument; its text names nothing but the arguments
// and what the tools show anyway.
type argError string

func (e argError) Error() string { return string(e) }

// Folder is the one folder the tools show.
type Folder struct {
	// root is the folder as it was opened; its Name is the path to it.
	root *os.Root
	// secrets lists the account's credential paths, as their links lead now.
	secrets func() []chatsandbox.SecretPath
	// afterResolve, in tests, runs between a file's check and its open.
	// folder_search calls it from several goroutines.
	afterResolve func(rel string)
}

// Open opens the folder for the life of the server. path must be absolute
// and an existing folder.
func Open(path string) (*Folder, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("the folder must be an absolute path, got %q", path)
	}
	// Clean first: codewalk cleans the root's name, and "link/.." would then
	// be another folder for git than for the handle.
	path = filepath.Clean(path)
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("opening the folder: %w", err)
	}
	homes := chatsandbox.AccountHomes()
	secrets := chatsandbox.ExpandSecrets(homes)
	return &Folder{
		root:         root,
		secrets:      func() []chatsandbox.SecretPath { return chatsandbox.WithAliases(secrets, homes, path) },
		afterResolve: func(string) {},
	}, nil
}

// Close closes the folder; a call after it fails.
func (f *Folder) Close() error { return f.root.Close() }

// inPlace runs one tool call. git and the directory walk go by path, so the
// path must be the opened folder before the call and still after it;
// otherwise another folder's ignore rules may have decided.
func inPlace[R any](f *Folder, call func() (R, error)) (R, error) {
	var none R
	if err := f.checkPlace(); err != nil {
		return none, err
	}
	r, err := call()
	if moved := f.checkPlace(); moved != nil {
		return none, moved
	}
	if err != nil {
		return none, publicError(err)
	}
	return r, nil
}

// checkPlace is errMoved unless the folder's path is the opened folder.
func (f *Folder) checkPlace() error {
	opened, err := f.root.Stat(".")
	if err != nil {
		return publicError(err)
	}
	named, err := os.Stat(f.root.Name())
	if err != nil || !os.SameFile(named, opened) {
		return errMoved
	}
	return nil
}

// publicError is what the model gets for err: a fixed text, since a cause can
// name local paths. A cause worth a look goes to the log.
func publicError(err error) error {
	var arg argError
	if errors.As(err, &arg) {
		return arg
	}
	for _, known := range []struct{ is, as error }{
		{errChanged, errChanged},
		{errSecret, errSecret},
		{codewalk.ErrOutside, codewalk.ErrOutside},
		{codewalk.ErrNotListed, codewalk.ErrNotListed},
		{codewalk.ErrFolderIgnored, codewalk.ErrFolderIgnored},
		{codewalk.ErrSkipped, errNotText},
		{fs.ErrNotExist, errNoFile},
		{context.Canceled, context.Canceled},
		{context.DeadlineExceeded, context.DeadlineExceeded},
	} {
		if errors.Is(err, known.is) {
			return known.as
		}
	}
	log.Printf("folder tools: %v", err)
	if errors.Is(err, codewalk.ErrGit) {
		return codewalk.ErrGit
	}
	return errUnreadable
}

// secretCheck tells the account's credential files at one moment.
type secretCheck struct {
	// folders are the folder's spellings: as opened, and links resolved.
	folders []string
	list    []chatsandbox.SecretPath
}

func (f *Folder) newSecretCheck() (secretCheck, error) {
	list := f.secrets()
	name := f.root.Name()
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return secretCheck{}, fmt.Errorf("resolving the folder: %w", err)
	}
	return secretCheck{folders: []string{name, resolved}, list: list}, nil
}

// holds reports whether rel, a path in the folder, is a credential file.
func (c secretCheck) holds(rel string) bool {
	for _, folder := range c.folders {
		if _, secret := chatsandbox.MatchSecret(c.list, filepath.Join(folder, filepath.FromSlash(rel))); secret {
			return true
		}
	}
	return false
}

// isFile reports whether rel itself, not a link there, is the opened file.
func (f *Folder) isFile(rel string, opened fs.FileInfo) bool {
	named, err := f.root.Lstat(filepath.FromSlash(rel))
	return err == nil && os.SameFile(named, opened)
}

// encode is the JSON text a result is sent as; "<", ">" and "&" in it stay
// as they are in the file.
func encode(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", fmt.Errorf("encoding the result: %w", err)
	}
	return string(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), nil
}

// fit is result(k), the result with the first k of n items, for the k that
// keeps its text within MaxResultBytes while one item more does not. One item
// is always given, so that paging goes on.
func fit[R any](n int, result func(k int) R) (R, error) {
	var failed error
	over := func(k int) bool {
		text, err := encode(result(k))
		if err != nil {
			failed = err
		}
		return len(text) > MaxResultBytes
	}
	k := n
	if over(n) {
		k = max(1, sort.Search(n-1, func(i int) bool { return over(i + 1) }))
	}
	return result(k), failed
}

// argInRange is an integer argument's value: def when it is left out (0).
func argInRange(name string, v, def, low, high int) (int, error) {
	if v == 0 {
		return def, nil
	}
	if v < low || v > high {
		return 0, argError(fmt.Sprintf("%s must be from %d to %d", name, low, high))
	}
	return v, nil
}
