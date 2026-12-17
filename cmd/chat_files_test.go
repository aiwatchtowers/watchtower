package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// chatFilesFixture is a test config's chat files root.
func chatFilesFixture(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	return chatFilesRoot(cfg)
}

// goalChatWithFile opens target's Watchman chat and saves one pending file
// into it; it answers the chat and the chat's file folder.
func goalChatWithFile(t *testing.T, database *db.DB, root string, target int64) (conv int64, dir string) {
	t.Helper()
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		var err error
		conv, err = watchmangoal.ConversationFor(tx, target)
		return err
	}))
	_, err := chatstore.SaveAttachment(context.Background(), database, root, conv, "shot.png",
		chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, []byte("png"), 1)
	require.NoError(t, err)
	dir = filepath.Join(root, "conversations", strconv.FormatInt(conv, 10))
	_, err = os.Stat(dir)
	require.NoError(t, err)
	return conv, dir
}

// runTargetsDeleteCmd runs `targets delete <id>` and answers its stderr.
func runTargetsDeleteCmd(t *testing.T, id int64) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	// targets_test.go points targetsDeleteCmd's own writer at its buffer,
	// which would shadow rootCmd's.
	targetsDeleteCmd.SetOut(&out)
	targetsDeleteCmd.SetErr(&errOut)
	t.Cleanup(func() { targetsDeleteCmd.SetOut(nil); targetsDeleteCmd.SetErr(nil) })
	rootCmd.SetArgs([]string{"targets", "delete", strconv.FormatInt(id, 10)})
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	return errOut.String(), err
}

// TestTargetsDelete_RemovesGoalChatFiles: `targets delete` removes the file
// folder of the target's Watchman chat at once (#3014 F2) and no other
// target's. A removal that fails after the commit never undoes the delete:
// it is named by class and left to the next turn's orphan sweep.
func TestTargetsDelete_RemovesGoalChatFiles(t *testing.T) {
	database := writeActionsConfig(t)
	root := chatFilesFixture(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	doomed := db.SeedTestWorkbenchTarget(t, database, pid, sql.NullInt64{}, "doomed")
	kept := db.SeedTestWorkbenchTarget(t, database, pid, sql.NullInt64{}, "kept")
	_, doomedDir := goalChatWithFile(t, database, root, doomed)
	_, keptDir := goalChatWithFile(t, database, root, kept)

	_, err = runTargetsDeleteCmd(t, doomed)
	require.NoError(t, err)
	_, err = os.Stat(doomedDir)
	assert.ErrorIs(t, err, os.ErrNotExist, "the deleted target's chat folder survived")
	_, err = os.Stat(keptDir)
	assert.NoError(t, err, "another target's chat folder is untouched")

	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only directory the failure case relies on")
	}
	// A read-only conversations directory makes the removal fail.
	parent := filepath.Dir(keptDir)
	require.NoError(t, os.Chmod(parent, 0o500))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	stderr, err := runTargetsDeleteCmd(t, kept)
	require.NoError(t, err, "a failed folder removal never fails the delete")
	assert.Contains(t, stderr, "a deleted chat's file folder stayed on disk (*fs.PathError)")
	assert.NotContains(t, stderr, root, "the warning names no path")
	_, err = database.GetTargetByID(int(kept))
	require.ErrorIs(t, err, sql.ErrNoRows, "the delete stands")
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE context_type = ?`,
		db.WatchmanGoalContextType).Scan(&n))
	assert.Zero(t, n, "the chat rows went with the target")
}

// TestTargetsDelete_MidTurnLeavesNoFolder: a turn running on a goal chat
// whose target the owner deletes loses the race at its next write: its
// reply is refused, a file it saves afterwards is refused and removed, and
// no folder comes back (#3014 Review Focus 5). The delete wins.
func TestTargetsDelete_MidTurnLeavesNoFolder(t *testing.T) {
	database := writeActionsConfig(t)
	root := chatFilesFixture(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	target := db.SeedTestWorkbenchTarget(t, database, pid, sql.NullInt64{}, "doomed")
	conv, dir := goalChatWithFile(t, database, root, target)
	ctx := context.Background()
	text := "look"
	et, err := chatstore.New(database, db.ChatLeaseHub, "hub-1").BeginEmbedded(ctx, conv, &text, "t1", "claude")
	require.NoError(t, err)

	_, err = runTargetsDeleteCmd(t, target)
	require.NoError(t, err)

	require.ErrorIs(t, et.Finalize("complete", nil), chatstore.ErrConversationGone)
	_, err = chatstore.SaveAttachment(ctx, database, root, conv, "late.png",
		chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, []byte("late"), 1)
	require.ErrorIs(t, err, chatstore.ErrConversationGone)
	_, err = os.Stat(dir)
	assert.ErrorIs(t, err, os.ErrNotExist, "no folder of the deleted chat comes back")
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE conversation_id = ?`, conv).Scan(&n))
	assert.Zero(t, n)
}

// TestWorkbenchDelete_RemovesConsoleFiles: `project delete` removes the file
// folders of the project's console chat (one left from before #3058) and of
// its targets' Watchman chats (#3014 F3), and no other project's.
func TestWorkbenchDelete_RemovesConsoleFiles(t *testing.T) {
	database := writeActionsConfig(t)
	stubWorkbenchRemoveInstall(t)
	root := chatFilesFixture(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	target := db.SeedTestWorkbenchTarget(t, database, pid, sql.NullInt64{}, "with a goal")
	otherTarget := db.SeedTestWorkbenchTarget(t, database, other, sql.NullInt64{}, "other board")
	_, goalDir := goalChatWithFile(t, database, root, target)
	_, keptDir := goalChatWithFile(t, database, root, otherTarget)
	var console int64
	require.NoError(t, database.QueryRow(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('console', ?, ?, 0, 0) RETURNING id`, db.OrchestratorContextType, strconv.FormatInt(pid, 10)).Scan(&console))
	// A console chat takes no new files since #3058, but one saved before
	// that still has its folder: lay it down directly.
	consoleDir := filepath.Join(root, "conversations", strconv.FormatInt(console, 10))
	require.NoError(t, os.MkdirAll(consoleDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(consoleDir, "notes.txt"), []byte("notes"), 0o600))

	_, _, err = runWorkbench(t, "delete", strconv.FormatInt(pid, 10))
	require.NoError(t, err)

	for _, dir := range []string{consoleDir, goalDir} {
		_, err = os.Stat(dir)
		assert.ErrorIs(t, err, os.ErrNotExist, "a deleted project's chat folder survived")
	}
	_, err = os.Stat(keptDir)
	assert.NoError(t, err, "another project's chat folder is untouched")
}

func stubWorkbenchRemoveInstall(t *testing.T) {
	t.Helper()
	orig := workbenchRemoveInstall
	workbenchRemoveInstall = func(context.Context, *config.Config, *db.Workbench) error { return nil }
	t.Cleanup(func() { workbenchRemoveInstall = orig })
}

// TestOrchestratorToolDeps_ChatsGoneRemovesFolders: the goal undo's
// ChatsGone hook (#3014 F1) removes the named chats' folders and only theirs.
func TestOrchestratorToolDeps_ChatsGoneRemovesFolders(t *testing.T) {
	database := writeActionsConfig(t)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	root := chatFilesRoot(cfg)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	gone, goneDir := goalChatWithFile(t, database, root, db.SeedTestWorkbenchTarget(t, database, pid, sql.NullInt64{}, "a"))
	_, keptDir := goalChatWithFile(t, database, root, db.SeedTestWorkbenchTarget(t, database, pid, sql.NullInt64{}, "b"))

	deps := orchestratorToolDeps(cfg, database)
	require.NotNil(t, deps.ChatsGone)
	deps.ChatsGone([]int64{gone})
	_, err = os.Stat(goneDir)
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(keptDir)
	assert.NoError(t, err)
}
