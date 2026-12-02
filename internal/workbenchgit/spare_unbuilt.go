package workbenchgit

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids, not a security use
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// unbuiltWork is the first path in the unbuilt spare at path that the build
// did not write, "" when there is none: what makes its forced removal safe.
// The tree is compared with its HEAD, entry by entry (`git status`, guarded,
// submodules not entered): a tracked file missing from the tree passes
// (read-tree had not reached it, whether or not its index exists); an
// untracked file passes only when HEAD holds it with exactly its bytes and
// mode (read-tree wrote it before the index); anything else — a modified,
// added or renamed path, an untracked file HEAD does not hold or holds
// otherwise — is work. Ignored files are judged as RepairSpare judges them
// (spareIgnoredWork: include copies and the staging folder pass).
func (r *repo) unbuiltWork(ctx context.Context, p paths, path, prefix string, workbenchID int64) (string, error) {
	in := r.in(path)
	out, err := in.git(ctx, "status", "--porcelain", "-z", "--ignore-submodules=all", "--untracked-files=all", "--ignored=no")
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
	if len(untracked) > 0 {
		head, newHash, err := in.headBlobs(ctx)
		if err != nil {
			return "", err
		}
		for _, rel := range untracked {
			if !fileIsBlob(filepath.Join(path, filepath.FromSlash(rel)), head[rel], newHash) {
				return rel, nil
			}
		}
	}
	return r.spareIgnoredWork(ctx, p, path, prefix, workbenchID)
}

// headEntry is one blob of HEAD's tree.
type headEntry struct{ mode, oid string }

// headBlobs lists HEAD's blobs by path, and the hash git names objects
// with in this repository.
func (r *repo) headBlobs(ctx context.Context) (map[string]headEntry, func() hash.Hash, error) {
	format, err := r.git(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, nil, err
	}
	var newHash func() hash.Hash
	switch strings.TrimSpace(string(format)) {
	case "sha1":
		newHash = sha1.New
	case "sha256":
		newHash = sha256.New
	default:
		return nil, nil, fmt.Errorf("unknown object format %q", strings.TrimSpace(string(format)))
	}
	out, err := r.git(ctx, "ls-tree", "-r", "-z", "--full-tree", "HEAD")
	if err != nil {
		return nil, nil, err
	}
	blobs := map[string]headEntry{}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		meta, rel, ok := strings.Cut(string(entry), "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		blobs[rel] = headEntry{mode: fields[0], oid: fields[2]}
	}
	return blobs, newHash, nil
}

// fileIsBlob: the file at abs is want (a regular file of its bytes and
// executable bit, or a symlink to its target), read without following a
// link. A missing want (HEAD has no such blob) is false.
func fileIsBlob(abs string, want headEntry, newHash func() hash.Hash) bool {
	info, err := os.Lstat(abs)
	if err != nil || want.oid == "" {
		return false
	}
	var content []byte
	switch want.mode {
	case "120000":
		if info.Mode()&fs.ModeSymlink == 0 {
			return false
		}
		target, err := os.Readlink(abs)
		if err != nil {
			return false
		}
		content = []byte(target)
	case "100644", "100755":
		if !info.Mode().IsRegular() || (info.Mode().Perm()&0o111 != 0) != (want.mode == "100755") {
			return false
		}
		if content, err = os.ReadFile(abs); err != nil {
			return false
		}
	default:
		return false
	}
	h := newHash()
	h.Write([]byte("blob " + strconv.Itoa(len(content)) + "\x00"))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil)) == want.oid
}
