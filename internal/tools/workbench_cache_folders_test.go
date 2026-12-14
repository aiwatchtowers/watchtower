package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// The engine's texts the fake rules answer with (spec §4.4, §8.1); the real
// rules' texts are pinned against the engine in cmd
// (TestSetCacheFolder_RefusalTextMatchesTheCLI).
const (
	fakeDetectedRemove = "detected folders can only be switched off by the owner, in Project setup"
	fakeOwnerRowRemove = "%s was added by the owner; only the owner removes it, in Project setup"
)

// fakeCacheRules stands in for the engine: node_modules is the one kind,
// refuse names the paths CheckAdd refuses, and folders records what
// CheckAdd was asked about.
type fakeCacheRules struct {
	refuse  map[string]*CacheFolderRefusal
	folders []string
}

func (f *fakeCacheRules) rules() CacheFolderRules {
	isKind := func(name string) bool { return name == "node_modules" }
	clean := func(raw string) (string, *CacheFolderRefusal) {
		raw = strings.TrimSpace(raw)
		switch {
		case raw == "":
			return "", &CacheFolderRefusal{Code: "empty", Message: "Give a folder inside the worktree, like .cache."}
		case strings.HasPrefix(raw, "/"):
			return "", &CacheFolderRefusal{Code: "absolute", Message: "not an absolute path"}
		}
		p := path.Clean(raw)
		if isKind(p) {
			return "", &CacheFolderRefusal{Code: "already_detected", Message: p + " is already a detected cache folder."}
		}
		return p, nil
	}
	return CacheFolderRules{
		Clean: clean,
		CheckAdd: func(_ context.Context, folders []string, raw string) *CacheFolderRefusal {
			f.folders = folders
			p, r := clean(raw)
			if r != nil {
				return r
			}
			return f.refuse[p]
		},
		IsKind: isKind,
		// The column's fold: ASCII letters only (the real rule and its
		// cases are pinned in cmd's TestSetCacheFolder_* with the engine).
		SamePath: func(a, b string) bool {
			lower := func(s string) string {
				return strings.Map(func(r rune) rune {
					if 'A' <= r && r <= 'Z' {
						return r + 'a' - 'A'
					}
					return r
				}, s)
			}
			return lower(a) == lower(b)
		},
		DetectedRemoveRefusal: fakeDetectedRemove,
		OwnerRowRemoveRefusal: func(p string) string { return fmt.Sprintf(fakeOwnerRowRemove, p) },
	}
}

type cacheFolderFixture struct {
	workbenchFixture
	fake    *fakeCacheRules
	reg     *Registry
	session int64
}

func newCacheFolderFixture(t *testing.T) cacheFolderFixture {
	t.Helper()
	fx := cacheFolderFixture{workbenchFixture: newWorkbenchFixture(t), fake: &fakeCacheRules{}}
	fx.reg = New(fx.d)
	require.NoError(t, fx.reg.Register(NewSetCacheFolder(fx.fake.rules())))
	fx.session = seedTerminalSession(t, fx.d, fx.a)
	_, err := fx.d.Exec(`UPDATE terminal_sessions SET title = 'Phone tabs' WHERE id = ?`, fx.session)
	require.NoError(t, err)
	return fx
}

// call runs set_cache_folder in workbench a as `mcp --workbench` does,
// from terminal session sessionID (0 = none).
func (fx cacheFolderFixture) call(t *testing.T, sessionID int64, args string) (map[string]any, error) {
	t.Helper()
	b := directBinding(fx.a)
	b.TerminalSessionID = sessionID
	rc, err := fx.reg.Propose(context.Background(), SetCacheFolderTool, json.RawMessage(args), b)
	if err != nil {
		return nil, err
	}
	require.Equal(t, "applied", rc.Status, "receipt: %+v", rc)
	out, ok := rc.Result.(map[string]any)
	require.True(t, ok, "result %T", rc.Result)
	return out, nil
}

func (fx cacheFolderFixture) mustCall(t *testing.T, sessionID int64, args string) map[string]any {
	t.Helper()
	out, err := fx.call(t, sessionID, args)
	require.NoError(t, err)
	return out
}

func (fx cacheFolderFixture) rows(t *testing.T) []db.CacheFolderRow {
	t.Helper()
	s, err := fx.d.WorktreeCleanup(context.Background(), fx.a)
	require.NoError(t, err)
	return s.Rows
}

func cacheFolderArgs(action, p string) string {
	return fmt.Sprintf(`{"action":%q,"path":%q,"reason":"the build regenerates it"}`, action, p)
}

func TestSetCacheFolder_AddNamesTheSession(t *testing.T) {
	fx := newCacheFolderFixture(t)
	out := fx.mustCall(t, fx.session, cacheFolderArgs("add", "./.derived-mobile/"))
	assert.Equal(t, ".derived-mobile", out["path"], "stored cleaned")
	assert.Equal(t, "agent", out["added_by"])
	assert.Equal(t, "Phone tabs", out["session"])
	assert.Equal(t, false, out["existing"])
	addedAt, err := time.Parse(time.RFC3339, out["added_at"].(string))
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), addedAt, time.Hour)

	rows := fx.rows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, db.CacheFolderRow{Path: ".derived-mobile", State: "added", AddedBy: "agent",
		SessionLabel: "Phone tabs", CreatedAt: addedAt}, rows[0])
	wbFolders, err := fx.d.WorkbenchFolders(context.Background(), fx.a, false)
	require.NoError(t, err)
	require.Len(t, wbFolders, 1)
	assert.Equal(t, []string{wbFolders[0].FolderPath}, fx.fake.folders, "checked against the bound workbench's folders")

	// The label is a snapshot: a renamed session leaves the row as written.
	_, err = fx.d.Exec(`UPDATE terminal_sessions SET title = 'Renamed' WHERE id = ?`, fx.session)
	require.NoError(t, err)
	assert.Equal(t, "Phone tabs", fx.rows(t)[0].SessionLabel)

	// No terminal session: NULL, shown "an agent".
	out = fx.mustCall(t, 0, cacheFolderArgs("add", ".cache"))
	assert.Nil(t, out["session"])
	assert.Contains(t, out, "session", "session is null, not absent")
	assert.Empty(t, fx.rows(t)[1].SessionLabel)

	// Another workbench's session names nothing here.
	theirs := seedTerminalSession(t, fx.d, fx.b)
	out = fx.mustCall(t, theirs, cacheFolderArgs("add", ".tmp-build"))
	assert.Nil(t, out["session"])
}

// F4: the server dies after the insert; the agent's retry gets the stored
// row back (existing: true), and a second agent's add of the same path
// keeps the first writer.
func TestSetCacheFolder_RetryReturnsTheStoredRow(t *testing.T) {
	fx := newCacheFolderFixture(t)
	first := fx.mustCall(t, fx.session, cacheFolderArgs("add", ".derived"))
	other := seedTerminalSession(t, fx.d, fx.a)
	again := fx.mustCall(t, other, cacheFolderArgs("add", ".Derived"))
	assert.Equal(t, true, again["existing"])
	assert.Equal(t, ".derived", again["path"], "the first writer's spelling")
	assert.Equal(t, "Phone tabs", again["session"], "the first writer's session")
	assert.Equal(t, first["added_at"], again["added_at"])
	assert.Len(t, fx.rows(t), 1)

	// The owner's row added first stands too.
	_, _, err := fx.d.AddCacheFolder(context.Background(), fx.a, db.CacheFolderRow{Path: ".owner-cache",
		State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner})
	require.NoError(t, err)
	out := fx.mustCall(t, fx.session, cacheFolderArgs("add", ".owner-cache"))
	assert.Equal(t, true, out["existing"])
	assert.Equal(t, "owner", out["added_by"])
	assert.Nil(t, out["session"])
}

func TestSetCacheFolder_HasNoModeArgument(t *testing.T) {
	fx := newCacheFolderFixture(t)
	tool, ok := fx.reg.Get(SetCacheFolderTool)
	require.True(t, ok)
	assert.ElementsMatch(t, []string{"action", "path", "reason"}, keysOf(tool.InputSchema.Properties))
	assert.NotContains(t, tool.InputSchema.Properties, "mode")
	assert.Equal(t, []string{WorkbenchSurface}, tool.Surfaces, "the project surface only")

	for _, args := range []string{
		`{"mode":"leave","reason":"r"}`,
		`{"action":"add","path":".cache","mode":"leave","reason":"r"}`,
	} {
		// The schema gate refuses it first; decodeStrict refuses it behind
		// that gate too.
		_, err := fx.call(t, fx.session, args)
		assert.Contains(t, refusal(t, err), `"mode"`, args)
		err = tool.Validate(context.Background(), fx.d, json.RawMessage(args))
		assert.Contains(t, refusal(t, err), `unknown field "mode"`, args)
	}
	s, err := fx.d.WorktreeCleanup(context.Background(), fx.a)
	require.NoError(t, err)
	assert.True(t, s.ModeIsDefault, "the mode is untouched")
	assert.Empty(t, s.Rows)
	assert.Zero(t, countActions(t, fx.d), "a refused call leaves no audit row")
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestSetCacheFolder_ValidatesItsArguments(t *testing.T) {
	fx := newCacheFolderFixture(t)
	for args, want := range map[string]string{
		`{"action":"move","path":".cache","reason":"r"}`: "action",
		`{"path":".cache","reason":"r"}`:                 "action",
		`{"action":"add","path":"  ","reason":"r"}`:      "path is required",
	} {
		_, err := fx.call(t, fx.session, args)
		assert.Contains(t, refusal(t, err), want, args)
	}
	assert.Empty(t, fx.rows(t))
}

// A refusal of the engine reaches the agent verbatim, and nothing is
// written.
func TestSetCacheFolder_AddRefusalIsTheEnginesText(t *testing.T) {
	fx := newCacheFolderFixture(t)
	fx.fake.refuse = map[string]*CacheFolderRefusal{"src/gen": {Code: "tracked",
		Message: "git tracks files in src/gen. Only folders git ignores can be caches."}}
	_, err := fx.call(t, fx.session, cacheFolderArgs("add", "src/gen"))
	assert.Equal(t, "git tracks files in src/gen. Only folders git ignores can be caches.", refusal(t, err))
	assert.Empty(t, fx.rows(t))
	assert.Zero(t, countActions(t, fx.d))
}

func TestSetCacheFolder_CannotRemoveADetectedKind(t *testing.T) {
	fx := newCacheFolderFixture(t)
	for _, p := range []string{"node_modules", "./node_modules/"} {
		_, err := fx.call(t, fx.session, cacheFolderArgs("remove", p))
		assert.Equal(t, "detected folders can only be switched off by the owner, in Project setup", refusal(t, err), p)
	}
	// Nor an off one: the owner's switch stays.
	require.NoError(t, fx.d.SetCacheKindOff(context.Background(), fx.a, "node_modules", true))
	_, err := fx.call(t, fx.session, cacheFolderArgs("remove", "node_modules"))
	assert.Equal(t, fakeDetectedRemove, refusal(t, err))
	rows := fx.rows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, db.CacheFolderOff, rows[0].State)
}

// An agent's add of a kind the owner switched off is refused
// (already_detected) and the off row stays.
func TestSetCacheFolder_CannotOverrideAnOff(t *testing.T) {
	fx := newCacheFolderFixture(t)
	require.NoError(t, fx.d.SetCacheKindOff(context.Background(), fx.a, "node_modules", true))
	_, err := fx.call(t, fx.session, cacheFolderArgs("add", "node_modules"))
	assert.Equal(t, "node_modules is already a detected cache folder.", refusal(t, err))
	rows := fx.rows(t)
	require.Len(t, rows, 1)
	assert.Equal(t, db.CacheFolderRow{Path: "node_modules", State: "off", AddedBy: "owner", CreatedAt: rows[0].CreatedAt}, rows[0])

	// Another spelling slips past a case-sensitive kind check but meets the
	// off row (the path compares without case): an error, nothing written.
	b := directBinding(fx.a)
	tool, _ := fx.reg.Get(SetCacheFolderTool)
	_, err = tool.Execute(context.Background(), fx.d, Call{Args: json.RawMessage(cacheFolderArgs("add", "Node_Modules")), Binding: b})
	assert.ErrorContains(t, err, "switched off")
	assert.Equal(t, rows, fx.rows(t))
}

func TestSetCacheFolder_CannotRemoveAnOwnersRow(t *testing.T) {
	fx := newCacheFolderFixture(t)
	_, _, err := fx.d.AddCacheFolder(context.Background(), fx.a, db.CacheFolderRow{Path: ".derived",
		State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner})
	require.NoError(t, err)
	for _, p := range []string{".derived", "./.Derived/"} {
		_, err = fx.call(t, fx.session, cacheFolderArgs("remove", p))
		assert.Equal(t, ".derived was added by the owner; only the owner removes it, in Project setup", refusal(t, err), p)
	}
	require.Len(t, fx.rows(t), 1)

	// Even past the check (an owner re-add racing the agent), the agent's
	// delete never takes the owner's row.
	tool, _ := fx.reg.Get(SetCacheFolderTool)
	out, err := tool.Execute(context.Background(), fx.d, Call{Args: json.RawMessage(cacheFolderArgs("remove", ".derived")),
		Binding: directBinding(fx.a)})
	require.NoError(t, err)
	assert.Equal(t, cacheFolderRemoveResult{Removed: false}, out)
	require.Len(t, fx.rows(t), 1)
}

func TestSetCacheFolder_RemovesAnotherAgentsRow(t *testing.T) {
	fx := newCacheFolderFixture(t)
	fx.mustCall(t, fx.session, cacheFolderArgs("add", ".derived"))
	other := seedTerminalSession(t, fx.d, fx.a)
	out := fx.mustCall(t, other, cacheFolderArgs("remove", "./.Derived"))
	assert.Equal(t, map[string]any{"removed": true}, out)
	assert.Empty(t, fx.rows(t))

	// A path not on the list is removed: false, not an error.
	out = fx.mustCall(t, other, cacheFolderArgs("remove", ".derived"))
	assert.Equal(t, map[string]any{"removed": false}, out)

	// Only this workbench's rows: b's agent row of the same path stays.
	_, _, err := fx.d.AddCacheFolder(context.Background(), fx.b, db.CacheFolderRow{Path: ".derived",
		State: db.CacheFolderAdded, AddedBy: db.CacheAddedByAgent})
	require.NoError(t, err)
	out = fx.mustCall(t, fx.session, cacheFolderArgs("remove", ".derived"))
	assert.Equal(t, map[string]any{"removed": false}, out)
	s, err := fx.d.WorktreeCleanup(context.Background(), fx.b)
	require.NoError(t, err)
	assert.Len(t, s.Rows, 1)
	assert.Equal(t, 4, countActions(t, fx.d), "one audit row per applied call")
}

// F16: a workbench deleted before the call is a refusal; one deleted
// between the check and the write fails the insert (foreign key). Nothing
// is stored either way.
func TestSetCacheFolder_DeletedWorkbenchIsAnError(t *testing.T) {
	fx := newCacheFolderFixture(t)
	require.NoError(t, fx.d.DeleteWorkbench(fx.a))
	_, err := fx.call(t, fx.session, cacheFolderArgs("add", ".derived"))
	assert.Equal(t, fmt.Sprintf("workbench %d no longer exists", fx.a), refusal(t, err))

	tool, _ := fx.reg.Get(SetCacheFolderTool)
	_, err = tool.Execute(context.Background(), fx.d, Call{Args: json.RawMessage(cacheFolderArgs("add", ".derived")),
		Binding: directBinding(fx.a)})
	require.Error(t, err)
	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM workbench_cache_folders`).Scan(&n))
	assert.Zero(t, n)
}

// Without the engine's rules (a process that did not wire them) every call
// is refused, never applied unchecked.
func TestSetCacheFolder_NoRulesRefusesEveryCall(t *testing.T) {
	fx := newCacheFolderFixture(t)
	reg := New(fx.d)
	require.NoError(t, reg.Register(NewSetCacheFolder(CacheFolderRules{})))
	_, err := proposeIn(t, reg, fx.a, SetCacheFolderTool, cacheFolderArgs("add", ".derived"))
	assert.Contains(t, refusal(t, err), "cannot check cache folders")
	assert.Empty(t, fx.rows(t))
}
