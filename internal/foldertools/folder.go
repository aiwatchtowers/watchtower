// Package foldertools serves one folder to a model through three read-only
// MCP tools: folder_list, folder_search and folder_read. They show the files
// codewalk's strict set lists, minus the account's credentials: not an
// ignored, hidden or outside file, and not through a link. Each answer is
// checked again after the files were read, so that another process that swaps
// a file, or the whole folder, during a call does not change this.
//
// Known limits. One swap and restore of a file, or of the whole folder,
// within one call is not seen, by any of the three tools. It takes write
// access to the folder or its parent. For a replaced folder the text can then
// come from an ignored file of the opened folder, never from outside it.
// A credential linked into the folder is not recognised when the link is more
// than one level inside a secret folder, when it spells the name in another
// Unicode normalisation, or when the target is in a folder macOS protects
// (~/Documents) and the opened folder is not inside that one, or the link
// passes through another folder there than the opened one.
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
	// MaxResultBytes is the most text one result holds, as it is sent. Copilot
	// CLI writes a tool result of more than 20 KiB to a file and shows the model
	// a preview of it alone, so a longer result would lose lines unseen. A single
	// search match over the limit loses context lines; a list entry or a read
	// line comes whole, and is over it only with a path of many hundred
	// characters that JSON escapes.
	MaxResultBytes = 16 << 10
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
	// folders are the spellings of the folder, where a link may lead.
	secrets func(folders []string) []chatsandbox.SecretPath
	// afterResolve, in tests, runs between a file's check and its open.
	// folder_search calls it from several goroutines.
	afterResolve func(rel string)
	// afterOpen, in tests, runs between a file's open and its read, for
	// folder_search also from several goroutines.
	afterOpen func(rel string)
}

// accountHomes are the homes whose credentials Open hides; tests put a fake
// home here.
var accountHomes = chatsandbox.AccountHomes

// Open opens the folder for the life of the server. path must be absolute
// and an existing folder.
func Open(path string) (*Folder, error) {
	return openWith(path, accountHomes(), os.Getenv)
}

// openWith is Open for the credentials of the given homes. getenv says where
// another agent's folder was moved to.
func openWith(path string, homes []string, getenv func(string) string) (*Folder, error) {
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
	secrets := append(chatsandbox.ExpandSecrets(homes), chatsandbox.AgentSignIns(homes, getenv)...)
	return &Folder{
		root: root,
		secrets: func(folders []string) []chatsandbox.SecretPath {
			list := append(chatsandbox.WithAliases(secrets, homes, folders...), // a new slice
				chatsandbox.MemberAliases(secrets, homes, folders...)...)
			// A link can spell its target below /System/Volumes/Data, and in
			// ~/Documents that spelling is kept; MatchSecret folds only the
			// path it is asked about.
			for i := range list {
				list[i].Path = chatsandbox.Lexical(list[i].Path)
			}
			return list
		},
		afterResolve: func(string) {},
		afterOpen:    func(string) {},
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
	// First: it can wrap fs.ErrNotExist, when git itself is gone.
	if errors.Is(err, codewalk.ErrGit) {
		log.Printf("folder tools: %v", err)
		return codewalk.ErrGit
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
	return errUnreadable
}

// secretCheck tells the account's credential files at one moment.
type secretCheck struct {
	// opened and resolved are the folder's spellings: as opened, and with
	// its links resolved.
	opened, resolved string
	list             []chatsandbox.SecretPath
}

func (f *Folder) newSecretCheck() (secretCheck, error) {
	opened := f.root.Name()
	resolved, err := filepath.EvalSymlinks(opened)
	if err != nil {
		return secretCheck{}, fmt.Errorf("resolving the folder: %w", err)
	}
	// The real spelling alone may tell that the folder is in ~/Documents,
	// which links are followed into only for it.
	return secretCheck{opened: opened, resolved: resolved, list: f.secrets([]string{opened, resolved})}, nil
}

// holds reports whether rel, a path in the folder, is a credential file.
func (c secretCheck) holds(rel string) bool {
	for _, folder := range []string{c.opened, c.resolved} {
		if _, secret := chatsandbox.MatchSecret(c.list, filepath.Join(folder, filepath.FromSlash(rel))); secret {
			return true
		}
	}
	return false
}

// holdsTarget is holds for the file that rel leads to through links; false
// when that file is gone.
func (c secretCheck) holdsTarget(rel string) bool {
	// Not joined: that would drop a ".." after a link.
	target, err := filepath.EvalSymlinks(c.resolved + "/" + rel)
	if err != nil {
		return false
	}
	inFolder, err := filepath.Rel(c.resolved, target)
	return err == nil && c.holds(inFolder)
}

// isFile reports whether rel itself, not a link there, is the opened file.
func (f *Folder) isFile(rel string, opened fs.FileInfo) bool {
	named, err := f.root.Lstat(filepath.FromSlash(rel))
	return err == nil && os.SameFile(named, opened)
}

// maxQuoted is the most characters of an argument an error gives back.
const maxQuoted = 200

// clip is s, or its first maxQuoted characters.
func clip(s string) string {
	chars := 0
	for i := range s {
		if chars == maxQuoted {
			return s[:i]
		}
		chars++
	}
	return s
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
