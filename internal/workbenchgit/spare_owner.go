package workbenchgit

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// A spare's ownership marker (#2544): the file spareMarkerName in the
// spare's own admin dir (<common dir>/worktrees/<name>/, which git keeps
// through a `worktree move` and deletes with the worktree), written by
// RegisterSpare under the repository's worktree lock right after `git
// worktree add`. Its first field is the workbench id; then
//
//   - "building": registered, its files not all written yet. A tree in this
//     state holds only the build's own half-made output (a prep killed
//     mid-checkout or mid-copy), so the repair removes it even when it reads
//     as dirty — never one whose HEAD is found nowhere else (R7).
//   - nothing: built (Populate finished).
//   - "claim <branch>": a claim unlocked it and is switching it to the
//     session branch it names; a claim that fails before its move leaves
//     the spare on that branch, still Watchtower's.
//
// The spare is the workbench's only when the marker names the workbench
// AND the tree is on wt/spare-<id> (or on the branch a claim recorded).
// Anything else at the spare's path — no marker, another branch, detached —
// is someone else's: never claimed, never removed, reported.
const spareMarkerName = "watchtower-spare"

const (
	spareMarkerBuilding = "building"
	spareMarkerClaim    = "claim"
)

// spareMarker is a read marker.
type spareMarker struct {
	found    bool
	id       int64
	building bool
	claim    string // the session branch a claim switched the spare to
}

// readSpareMarker reads admin's marker. Only the exact forms writeSpareMarker
// writes are valid — "<id>", "<id> building", "<id> claim wt/<slug>" (a valid session slug), each
// with one line end — so anything else (another state, an extra field, a
// hand edit) is found false: the tree is then nobody's spare.
func readSpareMarker(admin string) spareMarker {
	raw, err := os.ReadFile(filepath.Join(admin, spareMarkerName))
	if err != nil {
		return spareMarker{}
	}
	line, ok := strings.CutSuffix(string(raw), "\n")
	if !ok || strings.ContainsAny(line, "\n\r\t") {
		return spareMarker{}
	}
	fields := strings.Split(line, " ")
	id, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != fields[0] {
		return spareMarker{}
	}
	m := spareMarker{found: true, id: id}
	switch {
	case len(fields) == 1:
	case len(fields) == 2 && fields[1] == spareMarkerBuilding:
		m.building = true
	case len(fields) == 3 && fields[1] == spareMarkerClaim && isSessionBranch(fields[2]):
		m.claim = fields[2]
	default:
		return spareMarker{}
	}
	return m
}

// isSessionBranch: b is wt/<slug> with a slug a claim could have chosen
// (validSlug), never a spare's own name or anything outside wt/.
func isSessionBranch(b string) bool {
	slug, ok := strings.CutPrefix(b, worktreeBranchRoot)
	return ok && validSlug(slug)
}

// writeSpareMarker replaces admin's marker with "<id>[ state…]" through a
// rename, so a reader never sees half a marker.
func writeSpareMarker(admin string, workbenchID int64, state ...string) error {
	content := strings.Join(append([]string{strconv.FormatInt(workbenchID, 10)}, state...), " ") + "\n"
	tmp := filepath.Join(admin, spareMarkerName+".tmp")
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(admin, spareMarkerName)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// adminDirOf is the admin dir (<common dir>/worktrees/<name>) whose gitdir
// record names <path>/.git — read from the repository's own records, so it
// is found with the worktree's directory gone too, and never through the
// tree itself.
func adminDirOf(p paths, path string) (string, error) {
	root := filepath.Join(p.commonDir, "worktrees")
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	want := filepath.Join(path, ".git")
	for _, ent := range entries {
		admin := filepath.Join(root, ent.Name())
		rec, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if err != nil {
			continue
		}
		got := strings.TrimSpace(string(rec))
		if !filepath.IsAbs(got) { // worktree.useRelativePaths
			got = filepath.Join(admin, got)
		}
		if got == want || sameFile(got, want) {
			return admin, nil
		}
	}
	return "", fmt.Errorf("no registration of the worktree %s found", path)
}

// spareOwned reads e's marker: owned when it names workbenchID and the tree
// is on wt/spare-<id> or on the branch a claim recorded in it.
func spareOwned(p paths, e spareEntry, workbenchID int64) (spareMarker, bool) {
	if !e.found {
		return spareMarker{}, false
	}
	admin, err := adminDirOf(p, e.path)
	if err != nil {
		return spareMarker{}, false
	}
	m := readSpareMarker(admin)
	if !m.found || m.id != workbenchID {
		return m, false
	}
	return m, e.branch == spareBranch(workbenchID) || m.claim != "" && e.branch == m.claim
}

// built: the marker says the spare's build finished and no claim began.
func (m spareMarker) built() bool { return m.found && !m.building && m.claim == "" }
