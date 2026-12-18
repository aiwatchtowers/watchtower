package agentbrowser

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/browserwire"
	"watchtower/internal/chatdir"
	"watchtower/internal/db"
	"watchtower/internal/gitbin"
)

// openCLITestDB is a database file in a temp folder, closed at cleanup.
func openCLITestDB(t *testing.T) (*db.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wt.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d, path
}

// newSession is a terminal session of a new workbench at folder.
func newSession(t *testing.T, d *db.DB, folder string) (wb, session int64) {
	t.Helper()
	wb, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id) VALUES (?, 'claude', 't', '/tmp/acme', 'uuid')`, wb)
	require.NoError(t, err)
	session, err = res.LastInsertId()
	require.NoError(t, err)
	return wb, session
}

// newChat is a conversation with the given stored context (nil = none).
func newChat(t *testing.T, d *db.DB, contextType, contextID any) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (context_type, context_id, created_at, updated_at) VALUES (?, ?, 1, 1)`, contextType, contextID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func envOf(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }

func identityFixture(t *testing.T) (database *db.DB, wb, session int64, getenv func(string) string, folder string) {
	t.Helper()
	database, _ = openCLITestDB(t)
	folder = t.TempDir()
	wb, session = newSession(t, database, folder)
	return database, wb, session, envOf(map[string]string{SessionEnv: strconv.FormatInt(session, 10)}), folder
}

// gitIn runs git in dir with no user or system config.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	bin, ok := gitbin.Locate()
	if !ok {
		t.Skip("git is not available")
	}
	c := exec.Command(bin, args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := c.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
}

func gitBranchRepo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	return dir
}

func gitWorktree(t *testing.T, repo, branch string) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	dir := filepath.Join(parent, branch)
	gitIn(t, repo, "worktree", "add", "-q", "-b", branch, dir, "main")
	return dir
}

// The server takes its workbench from the terminal session the environment
// names; a session with no workbench, a gone session or garbage is none
// (fix round 2, item 1).
func TestBrowserSessionDerivesTheWorkbench(t *testing.T) {
	database, wb, session, getenv, cwd := identityFixture(t)
	ctx := context.Background()
	gotSession, gotWB, err := TerminalSession(ctx, database, getenv, cwd)
	require.NoError(t, err)
	assert.Equal(t, session, gotSession)
	assert.Equal(t, wb, gotWB)

	res, err := database.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, claude_session_id) VALUES ('claude', 't', '/tmp/acme', 'uuid2')`)
	require.NoError(t, err)
	loose, err := res.LastInsertId()
	require.NoError(t, err)
	for _, v := range []string{"", "x", "-1", "999999", strconv.FormatInt(loose, 10)} {
		gotSession, gotWB, err := TerminalSession(ctx, database, func(string) string { return v }, cwd)
		require.NoError(t, err, v)
		assert.Zero(t, gotSession, v)
		assert.Zero(t, gotWB, v)
	}
}

// The session id is trusted only where the server runs inside one of its
// workbench's live folders or at their place (a linked worktree's main
// checkout): a nested claude in another workbench's checkout, a workspace
// switched after registration (the id names a row of a workbench elsewhere)
// or an unreadable cwd is no session (fix round 3, item 1).
func TestBrowserSessionBoundToTheServersFolder(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	database, wb, session, getenv, folder := identityFixture(t)
	ctx := context.Background()
	repo := gitBranchRepo(t)
	linked := gitWorktree(t, repo, "feature-a") // outside repo: only the place matches
	_, err := database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'repo')`, wb, repo)
	require.NoError(t, err)
	removed := t.TempDir()
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name, removed_at)
		VALUES (?, ?, 2, 'owner', 'gone', '2026-12-01T00:00:00Z')`, wb, removed)
	require.NoError(t, err)
	other := t.TempDir()
	_, err = database.CreateWorkbench("other", other)
	require.NoError(t, err)
	sub := filepath.Join(folder, "pkg")
	require.NoError(t, os.Mkdir(sub, 0o755))

	for _, tc := range []struct {
		name, cwd string
		trusted   bool
	}{
		{"the folder", folder, true},
		{"under the folder", sub, true},
		{"a second live folder", repo, true},
		{"a linked worktree of that folder", linked, true},
		{"a removed folder", removed, false},
		{"another workbench's checkout", other, false},
		{"anywhere else", t.TempDir(), false},
		{"unreadable cwd", "", false},
	} {
		gotSession, gotWB, err := TerminalSession(ctx, database, getenv, tc.cwd)
		require.NoError(t, err, tc.name)
		if tc.trusted {
			assert.Equal(t, session, gotSession, tc.name)
			assert.Equal(t, wb, gotWB, tc.name)
		} else {
			assert.Zero(t, gotSession, tc.name)
			assert.Zero(t, gotWB, tc.name)
		}
	}
}

// The home folder stands in only for a workbench with no folder rows at
// all; folder rows that are all removed leave no session (fix round 4,
// item 4). Paths compare exactly once symlinks are resolved: another case
// than the folder row is no session, even where the volume would find the
// folder (fix round 4, item 5).
func TestBrowserSessionFolderRowsAndCase(t *testing.T) {
	database, wb, session, getenv, folder := identityFixture(t)
	ctx := context.Background()
	trusted := func(cwd string) bool {
		t.Helper()
		got, _, err := TerminalSession(ctx, database, getenv, cwd)
		require.NoError(t, err)
		return got == session
	}

	_, err := database.Exec(`UPDATE workbench_folders SET removed_at = '2026-12-01T00:00:00Z' WHERE workbench_id = ?`, wb)
	require.NoError(t, err)
	assert.False(t, trusted(folder), "every folder row removed: the home folder is no fallback")

	_, err = database.Exec(`DELETE FROM workbench_folders WHERE workbench_id = ?`, wb)
	require.NoError(t, err)
	assert.True(t, trusted(folder), "no folder rows at all: the home folder stands in")

	repo := filepath.Join(t.TempDir(), "AcmeRepo")
	require.NoError(t, os.Mkdir(repo, 0o755))
	_, err = database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 0, 'owner', 'repo')`, wb, repo)
	require.NoError(t, err)
	assert.True(t, trusted(repo))
	assert.False(t, trusted(filepath.Join(filepath.Dir(repo), "acmerepo")), "another case is no match")
	assert.False(t, trusted(filepath.Join(filepath.Dir(repo), "ACMEREPO", "pkg")), "another case is no match")
}

// The cwd is compared as a path, never as text a shell would split: spaces,
// non-ASCII names and a subfolder are the folder's; a sibling whose name only
// starts with the folder's is not.
func TestBrowserSession_CwdSpacesSubdirAndPrefix(t *testing.T) {
	d, _ := openCLITestDB(t)
	ctx := context.Background()
	root := t.TempDir()
	folder := filepath.Join(root, "мой проект é", "app")
	sub := filepath.Join(folder, "a b", "c")
	sibling := folder + "2"
	for _, p := range []string{sub, sibling} {
		require.NoError(t, os.MkdirAll(p, 0o755))
	}
	wb, session := newSession(t, d, folder)
	env := envOf(map[string]string{SessionEnv: strconv.FormatInt(session, 10)})
	for _, cwd := range []string{folder, sub, folder + "/"} {
		key, gotWB, err := ResolveKey(ctx, d, env, cwd)
		require.NoError(t, err, cwd)
		assert.Equal(t, "session:"+strconv.FormatInt(session, 10), key, cwd)
		assert.Equal(t, wb, gotWB, cwd)
	}
	for _, cwd := range []string{sibling, root, ""} {
		key, gotWB, err := ResolveKey(ctx, d, env, cwd)
		requireWireCode(t, err, browserwire.CodeUnknownKey, cwd)
		assert.Equal(t, MsgNoIdentity, err.(*browserwire.Error).Message) //nolint:errorlint // requireWireCode checked the type
		assert.Empty(t, key)
		assert.Zero(t, gotWB)
	}
}

// A chat's env id is honoured only from the folder that chat works in: its
// own folder. Another chat's folder, a subfolder, an unknown chat or garbage
// is no identity.
func TestBrowserSession_ChatCwdOnly(t *testing.T) {
	d, path := openCLITestDB(t)
	ctx := context.Background()
	folder := t.TempDir()
	wb, session := newSession(t, d, folder)
	_ = session
	chat, other := newChat(t, d, nil, nil), newChat(t, d, nil, nil)
	blank := newChat(t, d, "", "") // an empty context type is none, like NULL
	bound := newChat(t, d, "automation_draft", "draft-1-wb"+strconv.FormatInt(wb, 10))
	for _, id := range []int64{chat, other, blank, bound} {
		require.NoError(t, os.MkdirAll(filepath.Join(chatdir.Own(path, id), "sub"), 0o700))
	}
	resolve := func(id, cwd string) (string, int64, error) {
		return ResolveKey(ctx, d, envOf(map[string]string{ChatEnv: id}), cwd)
	}
	str := func(id int64) string { return strconv.FormatInt(id, 10) }

	for _, id := range []int64{chat, blank} {
		key, gotWB, err := resolve(str(id), chatdir.Own(path, id))
		require.NoError(t, err)
		assert.Equal(t, "chat:"+str(id), key)
		assert.Zero(t, gotWB)
	}
	// Ask #2763: a chat with a context type has no browser, bound or not.
	idea := newChat(t, d, "idea", "7")
	require.NoError(t, os.MkdirAll(chatdir.Own(path, idea), 0o700))
	for id, cwd := range map[int64]string{bound: folder, idea: chatdir.Own(path, idea)} {
		key, gotWB, err := resolve(str(id), cwd)
		requireWireCode(t, err, browserwire.CodeUnknownKey, cwd)
		assert.Equal(t, MsgBigChatOnly, err.(*browserwire.Error).Message) //nolint:errorlint // requireWireCode checked the type
		assert.Empty(t, key)
		assert.Zero(t, gotWB)
	}

	for name, tc := range map[string][2]string{
		"another chat's folder":     {str(chat), chatdir.Own(path, other)},
		"a subfolder of its folder": {str(chat), filepath.Join(chatdir.Own(path, chat), "sub")},
		"a workbench it is not on":  {str(chat), folder},
		"its own folder when bound": {str(bound), chatdir.Own(path, bound)},
		"anywhere else":             {str(chat), t.TempDir()},
		"no cwd":                    {str(chat), ""},
		"a chat that is gone":       {str(bound + 100), chatdir.Own(path, bound+100)},
		"garbage":                   {"x", chatdir.Own(path, chat)},
		"a negative id":             {"-1", chatdir.Own(path, chat)},
	} {
		_, _, err := resolve(tc[0], tc[1])
		requireWireCode(t, err, browserwire.CodeUnknownKey, name)
	}
	_, err := os.Stat(chatdir.Own(path, bound+100))
	assert.ErrorIs(t, err, os.ErrNotExist, "a check never creates a chat's folder")
}

// A session id the cwd does not back never hides a chat's own identity, and
// with both good the session is the caller.
func TestBrowserSession_SessionBeforeChat(t *testing.T) {
	d, path := openCLITestDB(t)
	ctx := context.Background()
	folder := t.TempDir()
	wb, session := newSession(t, d, folder)
	chat := newChat(t, d, nil, nil)
	own := chatdir.Own(path, chat)
	require.NoError(t, os.MkdirAll(own, 0o700))
	env := map[string]string{SessionEnv: strconv.FormatInt(session, 10), ChatEnv: strconv.FormatInt(chat, 10)}
	key, _, err := ResolveKey(ctx, d, envOf(env), own)
	require.NoError(t, err)
	assert.Equal(t, "chat:"+strconv.FormatInt(chat, 10), key)

	env[ChatEnv] = strconv.FormatInt(newChat(t, d, "automation_draft", "x-wb"+strconv.FormatInt(wb, 10)), 10)
	key, _, err = ResolveKey(ctx, d, envOf(env), folder)
	require.NoError(t, err)
	assert.Equal(t, "session:"+strconv.FormatInt(session, 10), key)
}

func requireWireCode(t *testing.T, err error, code string, msg ...any) {
	t.Helper()
	var we *browserwire.Error
	require.ErrorAs(t, err, &we, msg...)
	require.Equal(t, code, we.Code, msg...)
}
