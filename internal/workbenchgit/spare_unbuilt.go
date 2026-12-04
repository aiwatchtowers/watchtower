package workbenchgit

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids, not a security use
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// unbuiltWork is the first path in the unbuilt spare at path that the build
// did not write, "" when there is none: what makes its forced removal safe.
// The tree is compared with its HEAD, entry by entry (`git status`, guarded,
// submodules not entered): a tracked file missing from the tree passes
// (read-tree had not reached it, whether or not its index exists); an
// untracked file passes only when HEAD holds it with exactly its bytes and
// mode (read-tree wrote it before the index); anything else — a modified,
// added or renamed path, an untracked file HEAD does not hold or holds
// otherwise — is work. A submodule path (a gitlink of HEAD) passes only as
// a missing or empty folder: status does not look inside one. Ignored files
// are judged as RepairSpare judges them (spareIgnoredWork: include copies
// and the staging folder pass).
func (r *repo) unbuiltWork(ctx context.Context, p paths, path, prefix string, workbenchID int64) (string, error) {
	if work, err := r.checkoutLeftWork(ctx, path, false); work != "" || err != nil {
		return work, err
	}
	return r.spareIgnoredWork(ctx, p, path, prefix, workbenchID)
}

// checkoutLeftWork is unbuiltWork's check of the tracked and untracked
// files of a checkout that read-tree may have stopped part-way: the first
// path its writer did not put there, "" when there is none. ignored also
// counts every ignored path as work (a populate that failed made none).
func (r *repo) checkoutLeftWork(ctx context.Context, path string, ignored bool) (string, error) {
	in := r.in(path)
	ignoredFlag := "--ignored=no"
	if ignored {
		ignoredFlag = "--ignored=matching"
	}
	out, err := in.git(ctx, "status", "--porcelain", "-z", "--ignore-submodules=all", "--untracked-files=all", ignoredFlag)
	if err != nil {
		return "", err
	}
	var untracked []string
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		if len(entry) < 4 {
			return string(entry), nil
		}
		xy, rel := string(entry[:2]), string(entry[3:])
		switch xy {
		case "D ", " D", "DD":
			continue // not written yet
		case "??":
			untracked = append(untracked, rel)
		default:
			return rel, nil
		}
	}
	head, gitlinks, newHash, err := in.headTree(ctx)
	if err != nil {
		return "", err
	}
	for _, rel := range untracked {
		if !fileIsBlob(filepath.Join(path, filepath.FromSlash(rel)), head[rel], newHash) {
			return rel, nil
		}
	}
	// Status never enters a submodule (--ignore-submodules=all), so what is
	// inside a gitlink's folder is invisible to it; the build never
	// populates one (read-tree makes it an empty folder at most).
	for _, rel := range gitlinks {
		if !emptyOrMissingDir(filepath.Join(path, filepath.FromSlash(rel))) {
			return rel, nil
		}
	}
	return "", nil
}

// emptyOrMissingDir: nothing is at abs, or a real (not symlinked) empty
// folder. Anything else, or a read that fails, is false.
func emptyOrMissingDir(abs string) bool {
	info, err := os.Lstat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !info.IsDir() {
		return false
	}
	f, err := os.Open(abs)
	if err != nil {
		return false
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	return len(names) == 0 && errors.Is(err, io.EOF)
}

// headEntry is one blob of HEAD's tree.
type headEntry struct{ mode, oid string }

// headTree lists HEAD's blobs by path and its gitlinks (submodule paths),
// and the hash git names objects with in this repository.
func (r *repo) headTree(ctx context.Context) (map[string]headEntry, []string, func() hash.Hash, error) {
	format, err := r.git(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, nil, nil, err
	}
	var newHash func() hash.Hash
	switch strings.TrimSpace(string(format)) {
	case "sha1":
		newHash = sha1.New
	case "sha256":
		newHash = sha256.New
	default:
		return nil, nil, nil, fmt.Errorf("unknown object format %q", strings.TrimSpace(string(format)))
	}
	out, err := r.git(ctx, "ls-tree", "-r", "-z", "--full-tree", "HEAD")
	if err != nil {
		return nil, nil, nil, err
	}
	blobs := map[string]headEntry{}
	var gitlinks []string
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		meta, rel, ok := strings.Cut(string(entry), "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			continue
		}
		switch fields[1] {
		case "blob":
			blobs[rel] = headEntry{mode: fields[0], oid: fields[2]}
		case "commit":
			gitlinks = append(gitlinks, rel)
		}
	}
	return blobs, gitlinks, newHash, nil
}

// fileIsBlob: the file at abs is want (a regular file of its bytes and
// executable bit, or a symlink to its target), read without following a
// link. A missing want (HEAD has no such blob) is false. A regular file is
// hashed as a stream (hashFileAsBlob), never read whole.
func fileIsBlob(abs string, want headEntry, newHash func() hash.Hash) bool {
	info, err := os.Lstat(abs)
	if err != nil || want.oid == "" {
		return false
	}
	h := newHash()
	switch want.mode {
	case "120000":
		if info.Mode()&fs.ModeSymlink == 0 {
			return false
		}
		target, err := os.Readlink(abs)
		if err != nil {
			return false
		}
		h.Write([]byte("blob " + strconv.Itoa(len(target)) + "\x00"))
		h.Write([]byte(target))
	case "100644", "100755":
		if !info.Mode().IsRegular() || (info.Mode().Perm()&0o111 != 0) != (want.mode == "100755") {
			return false
		}
		if !hashFileAsBlob(abs, info, h) {
			return false
		}
	default:
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == want.oid
}

// blobReadBuffer bounds what fileIsBlob holds of a file at once.
const blobReadBuffer = 64 << 10

// hashFileAsBlob writes git's blob header (the size Lstat read) and the
// file's bytes into h through a bounded buffer. The file is opened without
// following a link and must still be the one Lstat saw (os.SameFile) and
// hold exactly info.Size() bytes; anything else — swapped, grown, cut — is
// false.
func hashFileAsBlob(abs string, info fs.FileInfo, h hash.Hash) bool {
	f, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !os.SameFile(now, info) || !now.Mode().IsRegular() {
		return false
	}
	size := info.Size()
	h.Write([]byte("blob " + strconv.FormatInt(size, 10) + "\x00"))
	buf := make([]byte, blobReadBuffer)
	n, err := io.CopyBuffer(h, io.LimitReader(f, size), buf)
	if err != nil || n != size {
		return false
	}
	// One byte more means the file grew since Lstat: not the blob.
	extra, err := f.Read(buf[:1])
	return extra == 0 && errors.Is(err, io.EOF)
}
