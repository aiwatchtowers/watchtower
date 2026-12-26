package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// OwnerEdited is the per-file form of the owner-touch signal: whether rel (a
// vault-relative slash path) was ever touched by a memory(owner-edit) commit,
// via go-git's FileName-filtered log. Test-only since 2026-09-25: that log walks
// the WHOLE history for any file never owner-edited (nearly all of them), and
// EvictEpisodes calling it once per candidate held a stopped daemon for ~3 h.
// Production reads the same fact from ownerEditedMemo (one walk per batch); the
// tests keep this form as the independent oracle the memo must agree with.
func (v *Vault) OwnerEdited(rel string) (bool, error) {
	v.ownerEditWalks.Add(1)
	iter, err := v.repo.Log(&git.LogOptions{FileName: &rel})
	if err != nil {
		return false, err
	}
	defer iter.Close()

	found := false
	err = iter.ForEach(func(c *object.Commit) error {
		if strings.HasPrefix(c.Message, "memory(owner-edit)") {
			found = true
			return storer.ErrStop
		}
		return nil
	})
	return found, err
}

// vaultTestNode builds a minimal valid node whose Title matches the body H1,
// so ParseNode(Render(n)) == n holds and round-trip assertions can use
// assert.Equal on the whole struct.
func vaultTestNode(id, typ, title string) Node {
	return Node{
		ID:     id,
		Type:   typ,
		Tier:   "long",
		Status: "active",
		Title:  title,
		Body:   "# " + title + "\n\nBody of " + id + ".\n",
	}
}

func openTestRepo(t *testing.T, path string) *git.Repository {
	t.Helper()
	repo, err := git.PlainOpen(path)
	require.NoError(t, err)
	return repo
}

func headCommit(t *testing.T, repo *git.Repository) *object.Commit {
	t.Helper()
	ref, err := repo.Head()
	require.NoError(t, err)
	commit, err := repo.CommitObject(ref.Hash())
	require.NoError(t, err)
	return commit
}

func commitCount(t *testing.T, repo *git.Repository) int {
	t.Helper()
	iter, err := repo.Log(&git.LogOptions{})
	require.NoError(t, err)
	n := 0
	require.NoError(t, iter.ForEach(func(*object.Commit) error { n++; return nil }))
	return n
}

// commitFiles returns the paths touched by a commit (diff against its parent,
// or against the empty tree for the initial commit).
func commitFiles(t *testing.T, commit *object.Commit) []string {
	t.Helper()
	stats, err := commit.Stats()
	require.NoError(t, err)
	names := make([]string, len(stats))
	for i, s := range stats {
		names[i] = s.Name
	}
	return names
}

func assertPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, want, info.Mode().Perm(), "permissions of %s", path)
}

// TestVaultPermissionsAreOwnerOnly: the vault is the one place the product
// writes AI-synthesised statements about named people alongside Gmail- and
// calendar-derived episodes, so its directories are 0700 and its files 0600 —
// the same owner-only modes as the token stores and the database. The .git
// directory is included: the history holds the same content as the worktree.
func TestVaultPermissionsAreOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")

	v, err := OpenVault(dir)
	require.NoError(t, err)

	n := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5PM1", "entity", "Permissions")
	_, err = v.WriteNodes([]Node{n}, CommitMsg{Op: "seed", Summary: "one entity", Cause: "seed", NodeIDs: []string{n.ID}})
	require.NoError(t, err)

	assertPerm(t, dir, 0o700)
	assertPerm(t, filepath.Join(dir, ".git"), 0o700)
	for _, sub := range vaultSubdirs {
		assertPerm(t, filepath.Join(dir, sub), 0o700)
	}
	assertPerm(t, filepath.Join(dir, "map.md"), 0o600)
	assertPerm(t, filepath.Join(dir, ".gitignore"), 0o600)
	assertPerm(t, filepath.Join(dir, "entities", n.ID+".md"), 0o600)
}

// TestOpenVaultTightensPreExistingPermissions: a vault seeded under the old
// 0755/0644 modes is brought up to 0700/0600 on its next open. Only files
// written after the change pick up the new mode, and a node file is rewritten
// in place, so without this pass an existing vault would stay world-readable
// indefinitely. go-git must keep writing through the tightened .git — proven
// here by committing after the tightening, not merely by reopening.
func TestOpenVaultTightensPreExistingPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")

	v, err := OpenVault(dir)
	require.NoError(t, err)
	n := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5PM2", "entity", "Legacy")
	_, err = v.WriteNodes([]Node{n}, CommitMsg{Op: "seed", Summary: "one entity", Cause: "seed", NodeIDs: []string{n.ID}})
	require.NoError(t, err)

	// Put the vault back the way a pre-0600 installation has it on disk. The
	// modes are set explicitly, not inherited from the test process umask.
	nodePath := filepath.Join(dir, "entities", n.ID+".md")
	require.NoError(t, os.Chmod(nodePath, 0o644))
	require.NoError(t, os.Chmod(filepath.Join(dir, "map.md"), 0o644))
	require.NoError(t, os.Chmod(filepath.Join(dir, "entities"), 0o755))
	require.NoError(t, os.Chmod(filepath.Join(dir, ".git"), 0o755))
	require.NoError(t, os.Chmod(dir, 0o755))

	reopened, err := OpenExistingVault(dir)
	require.NoError(t, err)

	assertPerm(t, dir, 0o700)
	assertPerm(t, filepath.Join(dir, ".git"), 0o700)
	assertPerm(t, filepath.Join(dir, "entities"), 0o700)
	assertPerm(t, nodePath, 0o600)
	assertPerm(t, filepath.Join(dir, "map.md"), 0o600)

	// go-git still reads and writes the repository at 0700.
	require.NoError(t, os.WriteFile(nodePath, append(n.Render(), []byte("\nowner note\n")...), 0o600))
	made, err := reopened.CommitOwnerEdits()
	require.NoError(t, err)
	assert.True(t, made, "go-git must still commit through a tightened .git directory")

	next := vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5PM3", "episode", "After")
	_, err = reopened.WriteNodes([]Node{next}, CommitMsg{Op: "extract", Summary: "one episode", Cause: "run:1", NodeIDs: []string{next.ID}})
	require.NoError(t, err, "machine writes must survive the tightened repository")
}

// TestTightenVaultPermsEmptyVault: a vault with no nodes in it walks to
// nothing but its own root. That is a clean no-op — the root is still brought
// to 0700 and nothing reports an error.
func TestTightenVaultPermsEmptyVault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "empty")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o755))

	tightenVaultPerms(dir)

	assertPerm(t, dir, 0o700)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "tightening must not create anything")
}

// TestTightenVaultPermsLeavesSymlinkTargets: a symlink in the vault is not
// followed: the directory it points to keeps its mode.
func TestTightenVaultPermsLeavesSymlinkTargets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	outside := t.TempDir()
	require.NoError(t, os.Chmod(outside, 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link")))

	tightenVaultPerms(dir)

	assertPerm(t, outside, 0o755)
}

func TestOpenVaultInitializesRepo(t *testing.T) {
	dir := t.TempDir()

	v, err := OpenVault(dir)
	require.NoError(t, err)
	require.NotNil(t, v)

	// Repo and layout exist on disk.
	assert.DirExists(t, filepath.Join(dir, ".git"))
	assert.FileExists(t, filepath.Join(dir, "map.md"))
	assert.FileExists(t, filepath.Join(dir, ".gitignore"))
	for _, sub := range []string{"entities", "episodes", "rollups", "beliefs"} {
		assert.DirExists(t, filepath.Join(dir, sub))
	}

	// Exactly one initial commit, containing map.md and .gitignore, by the
	// daemon author.
	repo := openTestRepo(t, dir)
	assert.Equal(t, 1, commitCount(t, repo))
	commit := headCommit(t, repo)
	assert.ElementsMatch(t, []string{"map.md", ".gitignore"}, commitFiles(t, commit))
	assert.Equal(t, "watchtower", commit.Author.Name)
	assert.Equal(t, "daemon@local", commit.Author.Email)
	assert.True(t, strings.HasPrefix(commit.Message, "memory(init): "), "message %q", commit.Message)

	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.False(t, made, "fresh vault has a clean worktree")
}

func TestOpenVaultReopensExistingRepo(t *testing.T) {
	dir := t.TempDir()

	_, err := OpenVault(dir)
	require.NoError(t, err)
	v2, err := OpenVault(dir)
	require.NoError(t, err)
	require.NotNil(t, v2)

	// Reopen must not create a second initial commit.
	repo := openTestRepo(t, dir)
	assert.Equal(t, 1, commitCount(t, repo))
}

// TestLogMemoryCommits: the reflection churn read returns only the belief /
// rewrite / owner-edit commit subjects since the window, with their Nodes ids,
// and excludes extract/seed/init subjects and anything older than the window.
func TestLogMemoryCommits(t *testing.T) {
	v := newTestVault(t)
	bel := Node{ID: "bel_00000000000000000000000001", Type: "belief", Tier: "long", Status: "active",
		Title: "Alice ships fast", Body: "# Alice ships fast\n\n## Evidence\n\n## History\n- 2026-01-01: seeded\n"}
	ent := Node{ID: "ent_00000000000000000000000001", Type: "entity", Tier: "long", Status: "active",
		Title: "Acme", Body: "# Acme\n\n## What\nx\n\n## Current\n\n## Facts\n\n## Links\n\n## Open loops\n"}

	// Counted ops.
	_, err := v.WriteNodes([]Node{bel}, CommitMsg{Op: "beliefs", Summary: "revised", Cause: "beliefs", NodeIDs: []string{bel.ID}})
	require.NoError(t, err)
	_, err = v.WriteNodes([]Node{ent}, CommitMsg{Op: "rewrite", Summary: "1 page", Cause: "rewrite", NodeIDs: []string{ent.ID}})
	require.NoError(t, err)
	// Uncounted op (extraction).
	ep := Node{ID: "ep_00000000000000000000000001", Type: "episode", Tier: "short", Status: "active",
		Title: "E", Body: "# E\n\n## Story\ns\n\n## Provenance\n- C1 1.0\n"}
	_, err = v.WriteNodes([]Node{ep}, CommitMsg{Op: "extract", Summary: "1 ep", Cause: "run:1", NodeIDs: []string{ep.ID}})
	require.NoError(t, err)
	// Owner edit (dirty worktree → CommitOwnerEdits).
	require.NoError(t, os.WriteFile(filepath.Join(v.path, "beliefs", bel.ID+".md"),
		append(bel.Render(), []byte("\nhand edit\n")...), 0o644))
	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	require.True(t, made)

	got, err := v.LogMemoryCommits(time.Now().Add(-24 * time.Hour))
	require.NoError(t, err)
	ops := map[string][]string{}
	for _, c := range got {
		ops[c.Op] = c.NodeIDs
	}
	assert.Contains(t, ops, "beliefs")
	assert.Contains(t, ops, "rewrite")
	assert.Contains(t, ops, "owner-edit")
	assert.NotContains(t, ops, "extract", "extraction is not a reflected op")
	assert.NotContains(t, ops, "init", "the init commit is not a reflected op")
	assert.Equal(t, []string{bel.ID}, ops["beliefs"], "Nodes line parsed into ids")

	// The window lower-bound excludes everything when since is in the future.
	none, err := v.LogMemoryCommits(time.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, none, "no commit is at or after a future window start")
}

func TestVaultWriteNodesSingleCommit(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	a := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5FA1", "entity", "Alpha")
	b := vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5FA2", "episode", "Beta")
	hash, err := v.WriteNodes([]Node{a, b}, CommitMsg{
		Op:      "seed",
		Summary: "seed initial nodes",
		Cause:   "run:42",
		NodeIDs: []string{a.ID, b.ID},
	})
	require.NoError(t, err)
	require.NotEmpty(t, hash)

	repo := openTestRepo(t, dir)
	assert.Equal(t, 2, commitCount(t, repo), "init + exactly one machine commit")

	commit := headCommit(t, repo)
	assert.Equal(t, hash, commit.Hash.String())
	assert.Equal(t, "watchtower", commit.Author.Name)
	assert.Equal(t, "daemon@local", commit.Author.Email)

	wantMsg := "memory(seed): seed initial nodes\n\n" +
		"Nodes: ent_01ARZ3NDEKTSV4RRFFQ69G5FA1 ep_01ARZ3NDEKTSV4RRFFQ69G5FA2\n" +
		"Cause: run:42\n"
	assert.Equal(t, wantMsg, commit.Message)

	assert.ElementsMatch(t,
		[]string{"entities/ent_01ARZ3NDEKTSV4RRFFQ69G5FA1.md", "episodes/ep_01ARZ3NDEKTSV4RRFFQ69G5FA2.md"},
		commitFiles(t, commit))

	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.False(t, made, "machine write leaves a clean worktree")
}

// Re-writing nodes whose rendered bytes equal what is already committed is a
// no-op, not an error: go-git refuses an empty commit, and that error used to
// abort the whole memory run (and freeze the chat-turn floor behind it).
func TestVaultWriteNodesUnchangedIsNoop(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	a := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5FA1", "entity", "Alpha")
	msg := CommitMsg{Op: "seed", Summary: "seed", Cause: "run:1", NodeIDs: []string{a.ID}}
	_, err = v.WriteNodes([]Node{a}, msg)
	require.NoError(t, err)

	hash, err := v.WriteNodes([]Node{a}, msg)
	require.NoError(t, err, "an unchanged re-write must not fail")
	assert.Empty(t, hash, "no commit is made when nothing changed")

	repo := openTestRepo(t, dir)
	assert.Equal(t, 2, commitCount(t, repo), "init + the first write only")
}

func TestVaultReadNodeRoundTrip(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	n := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5FB1", "entity", "Billing v2")
	n.Aliases = []string{"billing-v2", "C0123ABC"}
	n.Refs.PeopleCard = 42
	n.Refs.Targets = []int64{7, 13}

	_, err = v.WriteNodes([]Node{n}, CommitMsg{Op: "seed", Summary: "one entity", Cause: "seed", NodeIDs: []string{n.ID}})
	require.NoError(t, err)

	got, err := v.ReadNode(n.ID)
	require.NoError(t, err)
	assert.Equal(t, n, got)
}

func TestVaultReadNodeErrors(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	_, err = v.ReadNode("bogus_01ARZ3NDEKTSV4RRFFQ69G5FC1")
	assert.Error(t, err, "unknown id prefix")

	_, err = v.ReadNode("ent_01ARZ3NDEKTSV4RRFFQ69G5FC2")
	assert.Error(t, err, "node file does not exist")
}

// The vault .gitignore shields Obsidian/OS churn from owner-edit detection:
// ignored files never make the tree dirty and are never committed.
func TestVaultGitignoreShieldsEditorChurn(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte("finder junk"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".obsidian"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".obsidian", "workspace.json"), []byte("{}"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "entities", "scratch.tmp"), []byte("tmp"), 0o644))

	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.False(t, made, "ignored files must not trigger an owner-edit commit")

	repo := openTestRepo(t, dir)
	assert.Equal(t, 1, commitCount(t, repo), "still only the init commit")

	// A real owner edit next to the churn is still picked up — and the
	// resulting commit contains only the edit, never the ignored files.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "map.md"), []byte("# Edited by owner\n"), 0o644))
	made, err = v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.True(t, made)
	assert.Equal(t, []string{"map.md"}, commitFiles(t, headCommit(t, repo)))
}

// OpenExistingVault never creates a vault: absent path → typed error, no
// directory or repo left behind.
func TestOpenExistingVaultRefusesToInit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")

	_, err := OpenExistingVault(dir)
	assert.ErrorIs(t, err, ErrVaultNotInitialized)
	_, statErr := os.Stat(dir)
	assert.True(t, os.IsNotExist(statErr), "read path must not create the vault directory")

	// After a real init, it opens fine.
	_, err = OpenVault(dir)
	require.NoError(t, err)
	v, err := OpenExistingVault(dir)
	require.NoError(t, err)
	assert.NotNil(t, v)
}

// Node IDs are used to build file paths: separators or dot-dot segments are
// rejected before any file IO (redirect_to chasing included).
func TestNodeIDPathTraversalRejected(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	for _, id := range []string{"ent_../../x", "ent_a/b", `ent_a\b`, "ep_.."} {
		_, err := nodeRelPath(id)
		assert.Error(t, err, "id %q must be rejected", id)
		_, err = v.ReadNode(id)
		assert.Error(t, err, "ReadNode(%q) must be rejected", id)
	}
}

// The memory lock is exclusive across handles: a second Lock fails with
// ErrLocked until the first is released.
func TestVaultLockExcludesSecondHolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	v, err := OpenVault(dir)
	require.NoError(t, err)

	unlock, err := v.Lock()
	require.NoError(t, err)

	v2, err := OpenExistingVault(dir)
	require.NoError(t, err)
	_, err = v2.Lock()
	assert.ErrorIs(t, err, ErrLocked)

	unlock()
	unlock2, err := v2.Lock()
	require.NoError(t, err)
	unlock2()
}

// WriteNodes stages only the node paths it wrote: owner dirt (modified or
// untracked files) stays in the worktree, never swept into a machine commit.
func TestVaultWriteNodesStagingIsolation(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	// Owner dirt: a modified tracked file and a stray untracked file.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "map.md"), []byte("# Owner edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte("scratch\n"), 0o644))

	n := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5FD1", "entity", "Gamma")
	_, err = v.WriteNodes([]Node{n}, CommitMsg{Op: "seed", Summary: "one entity", Cause: "seed", NodeIDs: []string{n.ID}})
	require.NoError(t, err)

	repo := openTestRepo(t, dir)
	commit := headCommit(t, repo)
	assert.Equal(t, []string{"entities/ent_01ARZ3NDEKTSV4RRFFQ69G5FD1.md"}, commitFiles(t, commit))

	// Owner dirt is still uncommitted in the worktree: committing owner edits
	// now picks up exactly the two dirty files.
	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.True(t, made)
	assert.ElementsMatch(t, []string{"map.md", "notes.md"}, commitFiles(t, headCommit(t, repo)))
}

// WriteFile stages only the one file it writes: owner dirt sitting elsewhere
// in the worktree stays uncommitted, mirroring TestVaultWriteNodesStagingIsolation
// for WriteFile's own SkipStatus staging.
func TestVaultWriteFileStagingIsolation(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	// Owner dirt: a modified tracked file (map.md, part of the init scaffold)
	// and a stray untracked file.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "map.md"), []byte("# Owner edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte("owner note\n"), 0o644))

	changed, err := v.WriteFile("index.md", []byte("# Memory Index\n\ncontent\n"), CommitMsg{Op: "index", Summary: "render index", Cause: "run:1"})
	require.NoError(t, err)
	require.True(t, changed)

	repo := openTestRepo(t, dir)
	assert.Equal(t, []string{"index.md"}, commitFiles(t, headCommit(t, repo)))

	// Owner dirt is still uncommitted in the worktree: committing owner edits
	// now picks up exactly the two dirty files.
	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.True(t, made)
	assert.ElementsMatch(t, []string{"map.md", "notes.md"}, commitFiles(t, headCommit(t, repo)))
}

// MEM-03: manual vault edits are committed as a separate memory(owner-edit)
// commit; a subsequent machine commit contains only machine paths.
func TestMemory03_OwnerEditsSeparateCommit(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(dir)
	require.NoError(t, err)

	a := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5FE1", "entity", "Delta")
	_, err = v.WriteNodes([]Node{a}, CommitMsg{Op: "seed", Summary: "one entity", Cause: "seed", NodeIDs: []string{a.ID}})
	require.NoError(t, err)

	// Clean tree: no owner-edit commit is made.
	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.False(t, made)

	// Hand-edit the node file the way an owner would (plain file write).
	aPath := filepath.Join(dir, "entities", a.ID+".md")
	raw, err := os.ReadFile(aPath)
	require.NoError(t, err)
	edited := string(raw) + "\nOwner note.\n"
	require.NoError(t, os.WriteFile(aPath, []byte(edited), 0o644))

	made, err = v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.True(t, made)

	repo := openTestRepo(t, dir)
	ownerCommit := headCommit(t, repo)
	wantMsg := "memory(owner-edit): manual changes\n\nCause: owner-edit\n"
	assert.Equal(t, wantMsg, ownerCommit.Message)
	assert.Equal(t, []string{"entities/" + a.ID + ".md"}, commitFiles(t, ownerCommit))

	// The owner-edit commit actually contains the edit.
	file, err := ownerCommit.File("entities/" + a.ID + ".md")
	require.NoError(t, err)
	contents, err := file.Contents()
	require.NoError(t, err)
	assert.Equal(t, edited, contents)

	// Tree is clean after the owner-edit commit: a second pass commits nothing.
	made, err = v.CommitOwnerEdits()
	require.NoError(t, err)
	assert.False(t, made)
	assert.Equal(t, ownerCommit.Hash, headCommit(t, repo).Hash)

	// A machine write of a different node lands in its own commit whose tree
	// diff contains only the machine path.
	b := vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5FE2", "episode", "Epsilon")
	hash, err := v.WriteNodes([]Node{b}, CommitMsg{Op: "extract", Summary: "one episode", Cause: "run:7", NodeIDs: []string{b.ID}})
	require.NoError(t, err)

	machineCommit := headCommit(t, repo)
	assert.Equal(t, hash, machineCommit.Hash.String())
	assert.Equal(t, []string{"episodes/" + b.ID + ".md"}, commitFiles(t, machineCommit))
	assert.NotEqual(t, ownerCommit.Hash, machineCommit.Hash)
}

// TestVaultOwnerEditedFilesAggregatesAcrossHistory: OwnerEditedFiles returns
// every vault-relative path ever touched by a memory(owner-edit) commit,
// across the WHOLE history in one walk — the set computeNodeImportance's
// Reconcile-side callers memoize against instead of paying OwnerEdited's
// per-file FileName-filtered log walk once per node on every write
// (whole-branch review follow-up, added 2026-07-18, MEM-16). Machine
// commits (seed/extract) never contribute; a second, later owner-edit of a
// DIFFERENT file adds to the set rather than replacing it.
func TestVaultOwnerEditedFilesAggregatesAcrossHistory(t *testing.T) {
	v := newTestVault(t)

	a := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5OF1", "entity", "Alpha")
	b := vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5OF2", "episode", "Beta")
	_, err := v.WriteNodes([]Node{a, b}, CommitMsg{Op: "seed", Summary: "seed", Cause: "seed", NodeIDs: []string{a.ID, b.ID}})
	require.NoError(t, err)

	// Owner edits A only.
	require.NoError(t, os.WriteFile(filepath.Join(v.path, "entities", a.ID+".md"),
		append(a.Render(), []byte("\nhand edit one\n")...), 0o644))
	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	require.True(t, made)

	// A machine write in between — must not contribute to the set.
	c := vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5OF3", "episode", "Gamma")
	_, err = v.WriteNodes([]Node{c}, CommitMsg{Op: "extract", Summary: "extract", Cause: "run:1", NodeIDs: []string{c.ID}})
	require.NoError(t, err)

	// A second, later owner edit of a DIFFERENT file (B).
	require.NoError(t, os.WriteFile(filepath.Join(v.path, "episodes", b.ID+".md"),
		append(b.Render(), []byte("\nhand edit two\n")...), 0o644))
	made, err = v.CommitOwnerEdits()
	require.NoError(t, err)
	require.True(t, made)

	files, err := v.OwnerEditedFiles()
	require.NoError(t, err)
	assert.True(t, files["entities/"+a.ID+".md"], "A's owner edit is in the set")
	assert.True(t, files["episodes/"+b.ID+".md"], "B's LATER owner edit is also in the set, not just the most recent one")
	assert.False(t, files["episodes/"+c.ID+".md"], "a machine write must not appear in the owner-edited set")
}

// TestOwnerEditedMemoCachesAcrossLookups: ownerEditedMemo loads
// OwnerEditedFiles() at most ONCE and reuses it for every subsequent lookup
// in the same instance — proven by committing a NEW owner-edit AFTER the
// memo's first lookup and showing a second lookup on the SAME memo instance
// still does not see it (a fresh, uncached lookup against the vault would).
// This is the shared helper every genuine batch upsertIndexNode caller uses
// instead of reconcilePass's own ad hoc fields (second whole-branch review
// follow-up, 2026-07-19, MEM-16 addendum).
func TestOwnerEditedMemoCachesAcrossLookups(t *testing.T) {
	v := newTestVault(t)

	a := vaultTestNode("ent_01ARZ3NDEKTSV4RRFFQ69G5MO1", "entity", "Alpha")
	b := vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5MO2", "episode", "Beta")
	_, err := v.WriteNodes([]Node{a, b}, CommitMsg{Op: "seed", Summary: "seed", Cause: "seed", NodeIDs: []string{a.ID, b.ID}})
	require.NoError(t, err)

	// Owner edits A only, BEFORE the memo is created.
	require.NoError(t, os.WriteFile(filepath.Join(v.path, "entities", a.ID+".md"),
		append(a.Render(), []byte("\nhand edit\n")...), 0o644))
	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	require.True(t, made)

	mem := newOwnerEditedMemo(v)
	gotA, err := mem.lookup("entities/" + a.ID + ".md")
	require.NoError(t, err)
	assert.True(t, gotA, "A's owner edit predates the memo — must be seen on first lookup")
	gotB, err := mem.lookup("episodes/" + b.ID + ".md")
	require.NoError(t, err)
	assert.False(t, gotB, "B has no owner edit yet")

	// A SECOND owner edit, of B, AFTER the memo already loaded.
	require.NoError(t, os.WriteFile(filepath.Join(v.path, "episodes", b.ID+".md"),
		append(b.Render(), []byte("\nhand edit two\n")...), 0o644))
	made, err = v.CommitOwnerEdits()
	require.NoError(t, err)
	require.True(t, made)

	gotB, err = mem.lookup("episodes/" + b.ID + ".md")
	require.NoError(t, err)
	assert.False(t, gotB, "the SAME memo instance must stay cached — a fresh lookup would see B's new owner edit, a memoized one must not")

	// A brand-new memo over the SAME vault DOES see it — proving the miss
	// above is memoization, not a bug in OwnerEditedFiles itself.
	fresh := newOwnerEditedMemo(v)
	gotB, err = fresh.lookup("episodes/" + b.ID + ".md")
	require.NoError(t, err)
	assert.True(t, gotB, "sanity: a FRESH memo over the same vault does see B's owner edit")
}

// TestOwnerEditedMemoMatchesPerFileWalk: the memo's one-walk owner-edited set
// answers exactly what the per-file walk (OwnerEdited) answers, path by path —
// the equivalence EvictEpisodes relies on since it moved onto the memo
// (MEM-03/MEM-07: an owner-edited episode keeps its eviction protection). The
// owner edits cover a modify, a rename (both its old and new path count, as in
// the per-file walk), a delete and an add, next to machine commits, an
// untouched file, and a path a LATER machine commit rewrites after the owner
// touched it (controller addendum, 2026-09-25): "ever edited by the owner" is
// a set membership, not "who touched it last" — a machine commit landing on
// top must not clear the protection.
func TestOwnerEditedMemoMatchesPerFileWalk(t *testing.T) {
	v := newTestVault(t)
	nodes := []Node{
		vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME1", "episode", "Modified"),
		vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME2", "episode", "Renamed"),
		vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME3", "episode", "Deleted"),
		vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME4", "episode", "Untouched"),
		vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME8", "episode", "OwnerThenMachine"),
	}
	writeNodes(t, v, nodes...)
	path := func(id string) string { return "episodes/" + id + ".md" }
	abs := func(rel string) string { return filepath.Join(v.path, filepath.FromSlash(rel)) }

	require.NoError(t, os.WriteFile(abs(path(nodes[0].ID)), append(nodes[0].Render(), []byte("\nhand edit\n")...), 0o644))
	renamedTo := path("ep_01ARZ3NDEKTSV4RRFFQ69G5ME5")
	require.NoError(t, os.Rename(abs(path(nodes[1].ID)), abs(renamedTo)))
	require.NoError(t, os.Remove(abs(path(nodes[2].ID))))
	added := path("ep_01ARZ3NDEKTSV4RRFFQ69G5ME6")
	require.NoError(t, os.WriteFile(abs(added), vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME6", "episode", "Added").Render(), 0o644))
	require.NoError(t, os.WriteFile(abs(path(nodes[4].ID)), append(nodes[4].Render(), []byte("\nhand edit\n")...), 0o644))
	made, err := v.CommitOwnerEdits()
	require.NoError(t, err)
	require.True(t, made)
	writeNodes(t, v, vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME7", "episode", "Machine"))

	// A machine commit rewrites the path the owner just touched — the owner's
	// earlier edit must still count.
	writeNodes(t, v, vaultTestNode("ep_01ARZ3NDEKTSV4RRFFQ69G5ME8", "episode", "OwnerThenMachine rewritten"))

	mem := newOwnerEditedMemo(v)
	for _, rel := range []string{
		path(nodes[0].ID), path(nodes[1].ID), renamedTo, path(nodes[2].ID), added,
		path(nodes[3].ID), path("ep_01ARZ3NDEKTSV4RRFFQ69G5ME7"), path(nodes[4].ID),
	} {
		want, err := v.OwnerEdited(rel)
		require.NoError(t, err)
		got, err := mem.lookup(rel)
		require.NoError(t, err)
		assert.Equal(t, want, got, "memo and per-file walk disagree on %s", rel)
	}
	got, err := mem.lookup(renamedTo)
	require.NoError(t, err)
	assert.True(t, got, "sanity: the fixture exercises an owner-edited path")

	gotOwnerThenMachine, err := mem.lookup(path(nodes[4].ID))
	require.NoError(t, err)
	assert.True(t, gotOwnerThenMachine, "a later machine commit on the same path must not clear owner-edit protection")
	wantOwnerThenMachine, err := v.OwnerEdited(path(nodes[4].ID))
	require.NoError(t, err)
	assert.True(t, wantOwnerThenMachine, "sanity: the per-file oracle agrees")
}
