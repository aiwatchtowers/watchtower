package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
	"unicode/utf8"

	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
)

// agy asks once per exact folder whether the owner trusts it, so once per new
// worktree. Watchtower copies the answer the owner gave for the repository to
// its worktrees, and takes it back with the worktree or with the repository's
// trust (spec D10). It touches only the paths in its own record.

// trustedKey is the key of agy's settings.json with the trusted folders:
// exact paths with links resolved.
const trustedKey = "trustedWorkspaces"

// trustLockWait bounds the wait for another Watchtower process; then nothing
// is written and agy asks. Tests shorten it.
var trustLockWait = 5 * time.Second

// trustLockFile takes the lock (a seam for a test that counts the waits).
var trustLockFile = fsutil.LockFile

// beforeTrustRename runs right before settings.json is compared for the last
// time ahead of its rename (a test seam for a writer that knows no lock).
var beforeTrustRename = func(attempt int) {}

// trustEntry is one trusted path Watchtower added, with the repository folder
// whose trust it copied.
type trustEntry struct {
	Path string `json:"path"`
	Main string `json:"main"`
}

// copyTrust adds folder to agy's trusted folders when mainFolder, the
// repository folder of the worktree it lies in ("" for none), is one and
// folder is not. The record is written first: a crash in between leaves a
// record without an entry, which the next launch or pruneTrust settles.
func copyTrust(ctx context.Context, settings, record, folder, mainFolder string) error {
	if folder == "" || mainFolder == "" {
		return nil
	}
	unlock, err := lockTrust(ctx, record)
	if err != nil {
		return err
	}
	defer unlock()
	return copyLocked(settings, record, folder, mainFolder)
}

// settleTrust is what a launch does: pruneTrust and then copyTrust under one
// lock, so a lock that stays held costs one wait and nothing is written.
func settleTrust(ctx context.Context, settings, record, folder, mainFolder string) error {
	copies := folder != "" && mainFolder != ""
	if !copies && neverRecorded(record) {
		return nil
	}
	unlock, err := lockTrust(ctx, record)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = pruneLocked(settings, record)
	if copies {
		err = errors.Join(err, copyLocked(settings, record, folder, mainFolder))
	}
	return err
}

// copyLocked is copyTrust with the lock held.
func copyLocked(settings, record, folder, mainFolder string) error {
	folder, err := realPath(folder)
	if err != nil {
		return err
	}
	if mainFolder, err = realPath(mainFolder); err != nil {
		return err
	}
	entries, err := readTrustRecord(record)
	if err != nil {
		return err
	}
	recorded, added := entries, false
	wrote, err := editTrusted(settings, func(list []string) ([]string, error) {
		if !slices.Contains(list, mainFolder) || slices.Contains(list, folder) {
			return list, nil
		}
		if !slices.ContainsFunc(recorded, func(e trustEntry) bool { return e.Path == folder }) {
			recorded, added = append(slices.Clone(entries), trustEntry{Path: folder, Main: mainFolder}), true
			if err := writeTrustRecord(record, recorded); err != nil {
				return nil, err
			}
		}
		return append(slices.Clone(list), folder), nil
	})
	if added && !wrote {
		err = errors.Join(err, writeTrustRecord(record, entries)) // no entry of ours after all
	}
	return err
}

// pruneTrust takes back the entries copyTrust added whose path is no worktree
// of their repository any more (noLongerWorktree), or whose repository the
// owner trusts no more. It returns the removed paths. A recorded path that is
// not trusted leaves the record.
func pruneTrust(ctx context.Context, settings, record string) ([]string, error) {
	if neverRecorded(record) {
		return nil, nil
	}
	unlock, err := lockTrust(ctx, record)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return pruneLocked(settings, record)
}

// neverRecorded says that there is no record: nothing was ever added.
func neverRecorded(record string) bool {
	_, err := os.Lstat(record)
	return errors.Is(err, fs.ErrNotExist)
}

// pruneLocked is pruneTrust with the lock held.
func pruneLocked(settings, record string) ([]string, error) {
	entries, err := readTrustRecord(record)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	var kept []trustEntry
	var removed []string
	if _, err := editTrusted(settings, func(list []string) ([]string, error) {
		kept, removed = nil, nil
		for _, e := range entries {
			switch {
			case !slices.Contains(list, e.Path):
			case !slices.Contains(list, e.Main) || noLongerWorktree(e):
				removed = append(removed, e.Path)
			default:
				kept = append(kept, e)
			}
		}
		return slices.DeleteFunc(slices.Clone(list), func(p string) bool { return slices.Contains(removed, p) }), nil
	}); err != nil {
		return nil, err
	}
	if len(kept) == len(entries) {
		return removed, nil
	}
	return removed, writeTrustRecord(record, kept)
}

// pathGone says that path is certainly not there; an error of the look (a
// folder above it that cannot be read) is no proof.
func pathGone(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// noLongerWorktree says that e's path is certainly no worktree of its
// repository any more: gone, or taken by something else since (another clone
// at the same path). Known only while the repository can be read: a volume
// that is not mounted takes the worktree's proof with it.
func noLongerWorktree(e trustEntry) bool {
	if _, err := os.ReadDir(filepath.Join(e.Main, ".git")); err != nil {
		return false
	}
	if pathGone(e.Path) {
		return true
	}
	linked, err := devpack.WorktreeOf(e.Path, e.Main)
	return err == nil && !linked
}

// realPath is path as agy stores a folder: absolute, links resolved.
func realPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("agy trust: a folder is not an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("agy trust: resolving a folder: %w", err)
	}
	if !utf8.ValidString(resolved) {
		return "", errors.New("agy trust: a folder's name is not UTF-8") // JSON would name another one
	}
	return resolved, nil
}

// lockTrust takes the lock every Watchtower process of this user takes before
// it touches the record or agy's list.
func lockTrust(ctx context.Context, record string) (func(), error) {
	dir := filepath.Dir(record)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("agy trust: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, trustLockWait)
	defer cancel()
	unlock, err := trustLockFile(ctx, filepath.Join(dir, "agy-trust.lock"))
	if err != nil {
		return nil, fmt.Errorf("agy trust: %w", err)
	}
	return unlock, nil
}

// readTrustRecord is the record's entries, none for a missing file. One it
// does not fully understand is an error: nothing may be changed by it.
func readTrustRecord(record string) ([]trustEntry, error) {
	b, err := os.ReadFile(record)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("agy trust: reading the record: %w", err)
	}
	var entries []trustEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("agy trust: reading the record: %w", err)
	}
	for _, e := range entries {
		if !filepath.IsAbs(e.Path) || !filepath.IsAbs(e.Main) {
			return nil, errors.New("agy trust: the record has an entry without its folders")
		}
	}
	return entries, nil
}

func writeTrustRecord(record string, entries []trustEntry) error {
	if entries == nil {
		entries = []trustEntry{}
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return fmt.Errorf("agy trust: %w", err)
	}
	if err := fsutil.WriteFileAtomic(record, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("agy trust: %w", err)
	}
	return nil
}

// editTrusted replaces the trusted folders in agy's settings file by edit's
// answer, every other byte kept, and says whether it wrote. agy and the owner
// take no lock: the file is read again right before the rename, a change is
// merged once (edit runs again on the new list), a second one gives up. A
// linked file is written at its target, its mode kept. A file that is missing,
// read-only or not understood is an error and stays as it is.
func editTrusted(settings string, edit func([]string) ([]string, error)) (wrote bool, err error) {
	target, err := filepath.EvalSymlinks(settings)
	if err != nil {
		return false, fmt.Errorf("agy trust: %w", err)
	}
	text, err := os.ReadFile(target)
	if err != nil {
		return false, fmt.Errorf("agy trust: %w", err)
	}
	for attempt := range 2 {
		doc, err := parseTrusted(text)
		if err != nil {
			return false, err
		}
		list, err := edit(slices.Clone(doc.list))
		if err != nil {
			return false, err
		}
		if slices.Equal(list, doc.list) {
			return false, nil
		}
		next, err := doc.with(list)
		if err != nil {
			return false, err
		}
		now, err := replaceIfSame(target, text, next, attempt)
		if err != nil {
			return false, err
		}
		if now == nil {
			return true, nil
		}
		text = now
	}
	return false, errors.New("agy trust: settings.json keeps changing")
}

// replaceIfSame renames next over path while the file still holds old; when
// it does not, nothing is written and the answer is what it holds now.
func replaceIfSame(path string, old, next []byte, attempt int) (now []byte, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("agy trust: %w", err)
	}
	if info.Mode().Perm()&0o200 == 0 {
		return nil, errors.New("agy trust: settings.json is read-only")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("agy trust: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone after the rename
	_, err = tmp.Write(next)
	if err = errors.Join(err, tmp.Chmod(info.Mode().Perm()), tmp.Sync(), tmp.Close()); err != nil {
		return nil, fmt.Errorf("agy trust: %w", err)
	}
	beforeTrustRename(attempt)
	now, err = os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("agy trust: %w", err)
	}
	if !bytes.Equal(now, old) {
		return now, nil
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, fmt.Errorf("agy trust: %w", err)
	}
	return nil, nil
}

// trustedDoc is a settings file cut at its trusted list: before and after are
// the bytes around the list, raw its elements as written.
type trustedDoc struct {
	before, after []byte
	list          []string
	raw           map[string]json.RawMessage
	lead, tail    string // the white space before an element and before "]"
}

// parseTrusted reads a settings file. A file without the key has an empty
// list that cannot be written (nothing is ever added to it: no folder is
// trusted there); a list that is not one of strings, or the key twice, is an
// error.
func parseTrusted(text []byte) (trustedDoc, error) {
	bad := func(what string) (trustedDoc, error) {
		return trustedDoc{}, errors.New("agy trust: settings.json: " + what)
	}
	dec := json.NewDecoder(bytes.NewReader(text))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return bad("not a JSON object")
	}
	doc, found := trustedDoc{raw: map[string]json.RawMessage{}}, false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return bad("not valid JSON")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return bad("not valid JSON")
		}
		if key != trustedKey {
			continue
		}
		if found {
			return bad("two lists of trusted folders")
		}
		found = true
		end := int(dec.InputOffset())
		doc.before, doc.after = text[:end-len(value)], text[end:]
		if err := doc.readList(value); err != nil {
			return bad("the trusted folders are no list of paths")
		}
	}
	if _, err := dec.Token(); err != nil {
		return bad("not valid JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad("more than one JSON value")
	}
	return doc, nil
}

const jsonSpace = " \t\r\n"

func (d *trustedDoc) readList(value []byte) error {
	var raws []json.RawMessage
	if len(value) == 0 || value[0] != '[' {
		return errors.New("no list")
	}
	if err := json.Unmarshal(value, &raws); err != nil {
		return err //nolint:wrapcheck // the caller says what it means
	}
	for _, r := range raws {
		if len(r) == 0 || r[0] != '"' {
			return errors.New("not a string")
		}
		var s string
		if err := json.Unmarshal(r, &s); err != nil {
			return err //nolint:wrapcheck // the caller says what it means
		}
		d.list = append(d.list, s)
		d.raw[s] = r
	}
	inner := value[1 : len(value)-1]
	d.tail = string(inner[len(bytes.TrimRight(inner, jsonSpace)):])
	if len(raws) > 0 {
		d.lead = string(inner[:len(inner)-len(bytes.TrimLeft(inner, jsonSpace))])
	}
	return nil
}

// with is the file with list as its trusted folders: the elements it had keep
// their bytes, and all are laid out as the first one was.
func (d trustedDoc) with(list []string) ([]byte, error) {
	out := append(slices.Clone(d.before), '[')
	for i, p := range list {
		if i > 0 {
			out = append(out, ',')
		}
		raw, ok := d.raw[p]
		if !ok {
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(p); err != nil {
				return nil, fmt.Errorf("agy trust: %w", err)
			}
			raw = bytes.TrimSpace(b.Bytes())
		}
		out = append(append(out, d.lead...), raw...)
	}
	return append(append(append(out, d.tail...), ']'), d.after...), nil
}
