package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/claude"
	"watchtower/internal/tools"
)

// openQueryChatGate is a one-shot chat run's gate as the claude wiring
// builds it, on its own handle of the database at dbPath: the chat's place
// (resolveChatPlace from the ai flags), then the gate. close frees the
// gate's lease, the place's hold and the handle.
func openQueryChatGate(cfg *config.Config, dbPath, readFolder string, warn io.Writer) (*chat.StreamGate, func(), error) {
	database, err := db.Open(dbPath)
	if err != nil {
		return nil, nil, err
	}
	place, err := resolveChatPlace(database, aiFlagConversation, aiFlagContextType, aiFlagContextID,
		aiFlagChatWorkbench, readFolder, warn)
	if err != nil {
		_ = database.Close()
		return nil, nil, err
	}
	g, closeGate, err := newQueryChatGate(cfg, database, place, warn)
	if err != nil {
		place.release()
		_ = database.Close()
		return nil, nil, err
	}
	return g, func() { closeGate(); place.release(); _ = database.Close() }, nil
}

// noSandbox makes the session sandbox unavailable for t.
func noSandbox(t *testing.T) {
	t.Helper()
	prev := aiSessionSandbox
	aiSessionSandbox = func() (*chat.ChildSandbox, error) { return nil, errors.New("no sandbox-exec") }
	t.Cleanup(func() { aiSessionSandbox = prev })
}

// seedBench is a workbench whose home folder is a fresh temp dir.
func seedBench(t *testing.T, database *db.DB) (int64, string) {
	t.Helper()
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	id, err := database.CreateWorkbench("Acme bench", folder)
	require.NoError(t, err)
	return id, folder
}

// argvRecordingStub is a stream-json claude that records its argv and its
// physical cwd, then ends the turn with one text.
const argvRecordingStub = `#!/bin/sh
printf '%s\n' "$@" > "$DIR/argv"
pwd -P > "$DIR/cwd"
read -r msg
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"done","session_id":"s1"}'
`

// TestChatChild_NoSandboxNoBuiltins (CHAT-05, spec failure table "sandbox-exec
// missing"): without the file sandbox a chat gets no built-in that touches
// a file or runs a command — the one-shot run keeps ToolSearch alone with
// no gate, the warm session too — still runs in the chat's own folder with
// no settings source, and the turn's first text says why.
func TestChatChild_NoSandboxNoBuiltins(t *testing.T) {
	noSandbox(t)
	t.Run("one-shot", func(t *testing.T) {
		dir := t.TempDir()
		t.Cleanup(func() { reapProcessesOf(t, dir) })
		bin := filepath.Join(dir, "claude")
		require.NoError(t, os.WriteFile(bin, []byte(argvRecordingStub), 0o755))
		dbPath, _ := gateTestDB(t)
		setAIChatFlags(t, "main", 7, "turn-1", "", "")
		client := claude.NewClient("sonnet", dbPath, bin)
		client.SetMCPArgs([]string{"--chat", "--surface", "main"})
		client.SetChildEnv(append(os.Environ(), "DIR="+dir))
		var warn strings.Builder
		q, closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
			cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: dbPath, warn: &warn})
		require.NoError(t, err)
		t.Cleanup(closeGate)
		assert.Contains(t, warn.String(), "chat built-ins are off")

		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		t.Cleanup(cancel)
		chunks, errc, _ := q.Query(ctx, "sys", "hi", "")
		var texts []string
		for c := range chunks {
			if c.Text != "" {
				texts = append(texts, c.Text)
			}
		}
		require.NoError(t, <-errc)
		require.NotEmpty(t, texts)
		assert.Equal(t, ai.SandboxlessNotice+"\n\n", texts[0], "the turn's first text is the notice")
		assert.Equal(t, "Commands and file access are off: the file sandbox is unavailable.", ai.SandboxlessNotice)

		argv := readLines(t, filepath.Join(dir, "argv"))
		assert.Equal(t, ai.ToolSearchTool, argv[slices.Index(argv, "--tools")+1])
		assert.NotContains(t, argv, "--permission-prompt-tool", "no gate: nothing is ever asked")
		assert.Equal(t, "", argv[slices.Index(argv, "--setting-sources")+1])
		hidden := strings.Split(argv[slices.Index(argv, "--disallowedTools")+1], ",")
		for _, n := range []string{"Bash", "Read", "Edit", "Write", "WebFetch", "Agent", "Skill"} {
			assert.Contains(t, hidden, n)
		}
		assert.Equal(t, physical(t, chat.ChatWorkDir(dbPath, 7)), readLines(t, filepath.Join(dir, "cwd"))[0])
	})

	t.Run("warm", func(t *testing.T) {
		claudeAILoginEnv(t)
		noSandbox(t) // after claudeAILoginEnv, which installs a stand-in
		bin, dir := gateFakeClaude(t)
		t.Setenv("FAKE_MODE", "normal")
		r := startAISession(t, bin, "main")
		r.next(chat.EventSessionReady)
		r.send(chat.Command{Type: chat.CommandTurn, TurnID: "t1", Text: "hi"})
		first := r.next(chat.EventTextDelta)
		assert.Equal(t, ai.SandboxlessNotice+"\n\n", first.Text)
		r.next(chat.EventTurnDone)
		r.send(chat.Command{Type: chat.CommandTurn, TurnID: "t2", Text: "again"})
		assert.NotEqual(t, ai.SandboxlessNotice+"\n\n", r.next(chat.EventTextDelta).Text, "said once per session")
		r.next(chat.EventTurnDone)
		r.close()
		argv := spawnArgv(t, dir)
		assert.Equal(t, ai.ToolSearchTool, argv[slices.Index(argv, "--tools")+1])
		assert.Equal(t, "", argv[slices.Index(argv, "--setting-sources")+1])
		hidden := strings.Split(argv[slices.Index(argv, "--disallowedTools")+1], ",")
		for _, n := range []string{"Bash", "Read", "Edit", "Write", "WebFetch", "WebSearch", "Artifact"} {
			assert.Contains(t, hidden, n)
		}
		allowed := strings.Split(argv[slices.Index(argv, "--allowedTools")+1], ",")
		assert.NotContains(t, allowed, "WebSearch")
		assert.NotContains(t, allowed, "Agent")
	})
}

// readLines is a file's lines.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// physical is path with its symlinks resolved (as `pwd -P` prints it).
func physical(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)
	return p
}

// TestChatBinding_DeletedWorkbenchFallsBack (the cwd half, spec failure
// table "Workbench deleted mid-chat"): a target chat works in its
// workbench's home folder; once the workbench is deleted, its next run
// works in the chat's own folder. A home folder gone from disk falls back
// the same way.
func TestChatBinding_DeletedWorkbenchFallsBack(t *testing.T) {
	dbPath, database := gateTestDB(t)
	wb, folder := seedBench(t, database)
	target := db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "Acme feature")
	ctxID := strconv.FormatInt(target, 10)

	place, err := resolveChatPlace(database, 9, "target", ctxID, 0, "", nil)
	require.NoError(t, err)
	place.release()
	assert.Equal(t, chatPlace{cwd: folder, dbFile: dbPath, folder: true}, withoutRelease(place))
	assert.NoDirExists(t, chat.ChatWorkDir(dbPath, 9), "a workbench chat makes no folder of its own")

	require.NoError(t, database.DeleteWorkbench(wb))
	place, err = resolveChatPlace(database, 9, "target", ctxID, 0, "", nil)
	require.NoError(t, err)
	t.Cleanup(place.release)
	own := chat.ChatWorkDir(dbPath, 9)
	assert.Equal(t, chatPlace{cwd: own, dbFile: dbPath, own: true}, withoutRelease(place))
	assert.DirExists(t, own)
	b := place.builtin()
	assert.Equal(t, own, b.Cwd)
	assert.Equal(t, own, b.OwnWorkDir)
	assert.Empty(t, b.WorkbenchFolder)

	// A bench whose folder is gone from disk.
	wb2, folder2 := seedBench(t, database)
	require.NoError(t, os.RemoveAll(folder2))
	place2, err := resolveChatPlace(database, 10, "", "", wb2, "", nil)
	require.NoError(t, err)
	t.Cleanup(place2.release)
	assert.True(t, place2.own)
	assert.Equal(t, chat.ChatWorkDir(dbPath, 10), place2.cwd)
}

func withoutRelease(p chatPlace) chatPlace {
	p.release = nil
	return p
}

// TestChatChild_CardCwdIsTheChildsCwd (Task 7 round 5): through the
// one-shot and the warm path, a built-in card records exactly the folder
// the child runs in — the chat's own chat-work/<id> for an unbound chat.
func TestChatChild_CardCwdIsTheChildsCwd(t *testing.T) {
	t.Run("one-shot", func(t *testing.T) {
		claudeAILoginEnv(t)
		dir := t.TempDir()
		t.Cleanup(func() { reapProcessesOf(t, dir) })
		bin := filepath.Join(dir, "claude")
		require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\npwd -P > \"$DIR/cwd\"\n"+
			strings.TrimPrefix(oneShotStub, "#!/bin/sh\n")), 0o755))
		dbPath, database := gateTestDB(t)
		setAIChatFlags(t, "main", 7, "turn-1", "", "")
		client := claude.NewClient("sonnet", dbPath, bin)
		client.SetMCPArgs([]string{"--chat", "--surface", "main"})
		client.SetChildEnv(append(os.Environ(), "DIR="+dir))
		q, closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
			cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: dbPath, warn: os.Stderr})
		require.NoError(t, err)
		t.Cleanup(closeGate)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		t.Cleanup(cancel)
		chunks, errc, _ := q.Query(ctx, "sys", "fetch it", "")
		id := waitForBuiltinRow(t, database, 7)
		var args tools.StoredBuiltinCall
		require.NoError(t, json.Unmarshal([]byte(actionRow(t, database, id).ArgsJSON), &args))
		cancel()
		for range chunks {
		}
		<-errc
		assert.Equal(t, chat.ChatWorkDir(dbPath, 7), args.Cwd)
		assert.Equal(t, physical(t, args.Cwd), readLines(t, filepath.Join(dir, "cwd"))[0])
		argv := readLines(t, filepath.Join(dir, "argv"))
		assert.Equal(t, "", argv[slices.Index(argv, "--setting-sources")+1])
		assert.Equal(t, ai.ChatBuiltinTools, argv[slices.Index(argv, "--tools")+1])
	})

	t.Run("warm", func(t *testing.T) {
		claudeAILoginEnv(t)
		bin, dir := gateFakeClaude(t)
		t.Setenv("FAKE_CWD", filepath.Join(dir, "cwd"))
		bash := `{"type":"control_request","request_id":"r-bash","request":{"subtype":"can_use_tool",` +
			`"tool_name":"Bash","input":{"command":"curl https://example.com"},"tool_use_id":"tu-bash"}}`
		require.NoError(t, os.WriteFile(filepath.Join(dir, "requests"), []byte(bash+"\n"), 0o600))
		r := startAISession(t, bin, "main")
		r.next(chat.EventSessionReady)
		r.send(chat.Command{Type: chat.CommandTurn, TurnID: "desk-1", Text: "fetch it"})
		wait := r.next(chat.EventToolWait)
		database, err := db.Open(r.dbPath)
		require.NoError(t, err)
		t.Cleanup(func() { _ = database.Close() })
		row, err := database.GetAgentAction(wait.ActionID)
		require.NoError(t, err)
		require.Equal(t, tools.BuiltinToolCallTool, row.Tool)
		var args tools.StoredBuiltinCall
		require.NoError(t, json.Unmarshal([]byte(row.ArgsJSON), &args))
		own := chat.ChatWorkDir(physical(t, r.dbPath), r.convID)
		assert.Equal(t, own, args.Cwd)
		assert.Equal(t, physical(t, own), readLines(t, filepath.Join(dir, "cwd"))[0])
		argv := spawnArgv(t, dir)
		assert.Equal(t, "", argv[slices.Index(argv, "--setting-sources")+1])
		r.close()
	})
}

// A sweep that unlinks a lease file between its creator's open and its
// lock (Task 7 codex r5): the creator notices the file it locked is no
// longer the one at the path and takes it again, ending with a lease the
// liveness probe sees.
func TestChatLease_UnlinkBetweenOpenAndLockIsRetaken(t *testing.T) {
	dbPath, database := gateTestDB(t)
	dir := chatLeaseDir(dbPath)
	path := filepath.Join(dir, "tok-new.lock")
	unlinked := 0
	leaseOpenedHook = func() {
		if unlinked == 0 {
			require.NoError(t, os.Remove(path)) // what a sweep's unlink does
		}
		unlinked++
	}
	t.Cleanup(func() { leaseOpenedHook = nil })
	release, err := holdChatLease(dir, "tok-new", database)
	require.NoError(t, err)
	t.Cleanup(release)
	assert.Equal(t, 2, unlinked, "the creator opened the file again")
	require.FileExists(t, path)
	assert.Equal(t, tools.SessionLive, chatLeaseLiveness(dir)("tok-new"), "the lock is on the file at the path")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer f.Close()
	assert.ErrorIs(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// TestChatWorkDir_SweepAtDaemonStartRemovesOrphans (spec failure table
// "Daemon dies before the delete removed it"): the daemon's start-up sweep
// removes the own folder of a conversation that no longer exists and keeps
// a live one's.
func TestChatWorkDir_SweepAtDaemonStartRemovesOrphans(t *testing.T) {
	ws, database := gateTestDB(t)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
	require.NoError(t, err)
	live, err := res.LastInsertId()
	require.NoError(t, err)
	for _, conv := range []int64{live, live + 100} {
		_, err := chat.EnsureChatWorkDir(ws, conv)
		require.NoError(t, err)
	}
	n, err := sweepChatWorkDirs(database) // as the daemon calls it
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.DirExists(t, chat.ChatWorkDir(ws, live))
	assert.NoDirExists(t, chat.ChatWorkDir(ws, live+100))
}

// TestChatChild_SandboxedChainStartsAndCallsWatchtower (darwin, real
// sandbox-exec; spec failure table "the sandboxed chain cannot start its
// MCP servers or log in"): a chat child started inside the real file
// sandbox — with the real account's sandbox-denied secrets and the chat's
// own folder as cwd — starts this binary's `mcp --chat` server and a Quick
// Connection stub as its own children and calls one tool of each. The
// watchtower server reads the database and config the sandbox must leave
// open (gate-denied, not sandbox-denied).
func TestChatChild_SandboxedChainStartsAndCallsWatchtower(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	sandbox, err := chat.NewChildSandbox()
	if err != nil {
		t.Skipf("sandbox-exec unavailable: %v", err)
	}
	dbPath, database := gateTestDB(t)
	_, err = database.Exec(`INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (7, '', 1, 1)`)
	require.NoError(t, err)
	cwd, err := chat.EnsureChatWorkDir(dbPath, 7)
	require.NoError(t, err)
	exe, err := os.Executable()
	require.NoError(t, err)
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("active_workspace: test-ws\n"), 0o600))
	qcDir := t.TempDir()
	qc := filepath.Join(qcDir, "qc-stub")
	require.NoError(t, os.WriteFile(qc, []byte(quickConnectionStub), 0o755))

	// The "chat child": a shell under the sandbox that talks MCP to both
	// servers, as the CLI would, and prints each answer.
	script := `set -e
mcp() { # $1 = the call; the rest = the server's command. Keeps the
	# server's stdin open until it answered the call (id 2), as a client does.
	call="$1"; shift
	rm -f in out; mkfifo in out
	"$@" <in >out & pid=$!
	exec 3>in 4<out
	printf '%s\n' "$init" >&3
	IFS= read -r l <&4; printf '%s\n' "$l"
	printf '%s\n%s\n' "$ready" "$call" >&3
	while IFS= read -r l <&4; do
		printf '%s\n' "$l"
		case "$l" in *'"id":2'*) break ;; esac
	done
	exec 3>&- 4<&-
	wait "$pid" || true
}
init='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}'
ready='{"jsonrpc":"2.0","method":"notifications/initialized"}'
wt='{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_targets","arguments":{}}}'
q='{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ping","arguments":{}}}'
echo "== watchtower"
mcp "$wt" "$WT" --config "$CFG" mcp --chat --surface main --conversation 7 --turn t1 --db-path "$DBP"
echo "== qc"
mcp "$q" "$QC"
`
	name, args := sandbox.WithCwd(cwd).Command("/bin/sh", []string{"-c", script})
	cmd := exec.Command(name, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), runCLIEnv+"=1", "WT="+exe, "QC="+qc, "DBP="+dbPath, "CFG="+cfg)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var buf strings.Builder
	cmd.Stdout, cmd.Stderr = &buf, &buf
	// Started here, so the cleanup below always has the process; reaped on
	// every path, the timeout's included (the whole group: the servers too).
	require.NoError(t, cmd.Start())
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var werr error
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-waited
		}
		reapProcessesOf(t, qcDir)
	})
	select {
	case werr = <-waited:
		reaped = true
	case <-time.After(2 * time.Minute):
		t.Fatal("the sandboxed chain did not finish")
	}
	got := fmt.Sprintf("%s\nerr=%v", buf.String(), werr)
	wtPart, qcPart, ok := strings.Cut(got, "== qc")
	require.True(t, ok, got)
	assert.Contains(t, wtPart, `"id":2`, "the watchtower server answered the call: %s", got)
	assert.NotContains(t, wtPart, `"isError":true`, got)
	assert.NotContains(t, got, "Operation not permitted", got)
	assert.Contains(t, qcPart, "pong-acme", "the Quick Connection answered: %s", got)
	assert.Contains(t, got, "err=<nil>", got)
}

// quickConnectionStub is a minimal stdio MCP server with one tool, ping,
// that answers "pong-acme".
const quickConnectionStub = `#!/bin/sh
while IFS= read -r line; do
	case "$line" in
	*'"method":"initialize"'*)
		printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"acme","version":"1"}}}' ;;
	*'"method":"tools/call"'*)
		printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"pong-acme"}]}}' ;;
	esac
done
`

// TestChatChild_ReadFolderWithoutSandboxHasNoFileReads (#2595 fix round 1,
// P1-1): a read-folder chat run — a code question, an ask's "Not clear?"
// chat, a review round's thread — on a machine without the file sandbox
// keeps its folder as the cwd but gets ToolSearch alone: never Read, Grep,
// Glob or LS without the sandbox and the gate. Its reply opens with the
// notice.
func TestChatChild_ReadFolderWithoutSandboxHasNoFileReads(t *testing.T) {
	noSandbox(t)
	for _, shape := range []struct{ ctxType, ctxID string }{
		{"code_question", "1:a.go:1"}, {"owner_ask_explain", "1:5"}, {"spec_review_thread", "1:7"},
	} {
		t.Run(shape.ctxType, func(t *testing.T) {
			dir := t.TempDir()
			t.Cleanup(func() { reapProcessesOf(t, dir) })
			bin := filepath.Join(dir, "claude")
			require.NoError(t, os.WriteFile(bin, []byte(argvRecordingStub), 0o755))
			dbPath, _ := gateTestDB(t)
			folder := physical(t, t.TempDir())
			setAIChatFlags(t, "main", 7, "turn-1", shape.ctxType, shape.ctxID)
			client := claude.NewClient("sonnet", dbPath, bin)
			client.SetMCPArgs([]string{"--chat", "--surface", "main"})
			client.SetReadFolder(folder)
			client.SetChildEnv(append(os.Environ(), "DIR="+dir))
			q, closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
				cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: dbPath, readFolder: folder})
			require.NoError(t, err, "a nil warn writer is fine (P2-11)")
			t.Cleanup(closeGate)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			t.Cleanup(cancel)
			chunks, errc, _ := q.Query(ctx, "sys", "hi", "")
			var text strings.Builder
			for c := range chunks {
				text.WriteString(c.Text)
			}
			require.NoError(t, <-errc)
			assert.True(t, strings.HasPrefix(text.String(), ai.SandboxlessNotice), text.String())

			argv := readLines(t, filepath.Join(dir, "argv"))
			assert.Equal(t, ai.ToolSearchTool, argv[slices.Index(argv, "--tools")+1])
			assert.NotContains(t, argv, "--permission-prompt-tool")
			hidden := strings.Split(argv[slices.Index(argv, "--disallowedTools")+1], ",")
			for _, n := range []string{"Read", "Grep", "Glob", "LS", "Bash", "Edit"} {
				assert.Contains(t, hidden, n)
			}
			assert.Equal(t, "", argv[slices.Index(argv, "--setting-sources")+1])
			assert.Equal(t, folder, readLines(t, filepath.Join(dir, "cwd"))[0], "the folder stays the cwd")
		})
	}
}

// TestChatChild_NilWarnWithoutSandbox (#2595 fix round 1, P2-11): a warm
// session built with no log writer on a machine without the file sandbox
// (Linux) starts — no panic — with no built-in.
func TestChatChild_NilWarnWithoutSandbox(t *testing.T) {
	noSandbox(t)
	dbPath, database := gateTestDB(t)
	cfg := &config.Config{}
	cfg.AI.Provider = "claude"
	b, err := newSessionBackend(sessionWiring{cfg: cfg, database: database, dbPath: dbPath,
		conv: &db.ChatConversation{ID: 3}, model: "m", prompt: "p", turnFile: filepath.Join(t.TempDir(), "turn")})
	require.NoError(t, err)
	require.NotNil(t, b)
	if c, ok := b.(interface{ Close() error }); ok {
		_ = c.Close()
	}
}

// TestChatLease_FilelessDatabaseLeavesNoFolder (#2595 fix round 1, I2/P2-10):
// a session on a database with no file (in memory, opened by a relative
// ":memory:" path) takes no lease and makes no chat folder: nothing is ever
// written under the process's own folder.
func TestChatLease_FilelessDatabaseLeavesNoFolder(t *testing.T) {
	claudeAILoginEnv(t) // a stand-in sandbox: the session takes its built-ins and lease path
	wd, err := os.Getwd()
	require.NoError(t, err)
	cfg := &config.Config{}
	cfg.AI.Provider = "claude"
	b, err := newSessionBackend(sessionWiring{cfg: cfg, database: db.OpenTestDB(t), dbPath: ":memory:",
		conv: &db.ChatConversation{ID: 1}, model: "m", prompt: "p", turnFile: filepath.Join(t.TempDir(), "turn"),
		warn: io.Discard})
	require.NoError(t, err)
	require.NotNil(t, b)
	for _, name := range []string{"chat-leases", "chat-work", ":memory:"} {
		_, err := os.Lstat(filepath.Join(wd, name))
		assert.ErrorIs(t, err, os.ErrNotExist, "%s written under %s", name, wd)
	}
}

// mcpRecordingStub is argvRecordingStub that also keeps the mcp-config the
// child was given (inline, or read from its /dev/fd pipe) in $DIR/mcp.
const mcpRecordingStub = `#!/bin/sh
printf '%s\n' "$@" > "$DIR/argv"
pwd -P > "$DIR/cwd"
while [ $# -gt 0 ]; do
  case "$1" in
    --mcp-config) case "$2" in /dev/fd/*) cat "$2" ;; *) printf '%s' "$2" ;; esac > "$DIR/mcp" ;;
  esac
  shift
done
read -r msg
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"done","session_id":"s1"}'
`

// TestChatChild_RelativeDBPathReachesMCPAbsolute (#2595 fix round 2, codex
// P2-2): a chat child runs in the chat's folder, so a database named by a
// relative path reaches its MCP server as the file the handle has open,
// absolute — never a path `watchtower mcp` would resolve in that folder
// (another, empty database there). Both the one-shot run and the warm
// session.
func TestChatChild_RelativeDBPathReachesMCPAbsolute(t *testing.T) {
	t.Run("one-shot", func(t *testing.T) {
		noSandbox(t)
		dir := t.TempDir()
		t.Cleanup(func() { reapProcessesOf(t, dir) })
		bin := filepath.Join(dir, "claude")
		require.NoError(t, os.WriteFile(bin, []byte(mcpRecordingStub), 0o755))
		home := physical(t, t.TempDir())
		t.Chdir(home)
		database, err := db.Open("watchtower.db")
		require.NoError(t, err)
		t.Cleanup(func() { _ = database.Close() })
		setAIChatFlags(t, "main", 7, "turn-1", "", "")
		client := claude.NewClient("sonnet", "watchtower.db", bin)
		client.SetMCPArgs([]string{"--chat", "--surface", "main"})
		client.SetChildEnv(append(os.Environ(), "DIR="+dir))
		q, closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
			cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: "watchtower.db", warn: io.Discard})
		require.NoError(t, err)
		t.Cleanup(closeGate)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		t.Cleanup(cancel)
		chunks, errc, _ := q.Query(ctx, "sys", "hi", "")
		for range chunks {
		}
		require.NoError(t, <-errc)
		assert.NotEqual(t, home, readLines(t, filepath.Join(dir, "cwd"))[0], "the child runs elsewhere")
		mcp, err := os.ReadFile(filepath.Join(dir, "mcp"))
		require.NoError(t, err)
		assert.Contains(t, string(mcp), `"--db-path","`+filepath.Join(home, "watchtower.db")+`"`)
	})
	t.Run("warm", func(t *testing.T) {
		// watchtower.db is a link to a file in another folder: the MCP child
		// gets that file, while the claude.ai sidecar the Desktop reads stays
		// beside the configured path (#2595 fix round 3, codex P2).
		claudeAILoginEnv(t)
		home := physical(t, t.TempDir())
		other := physical(t, t.TempDir())
		require.NoError(t, os.Symlink(filepath.Join(other, "real.db"), filepath.Join(home, "watchtower.db")))
		t.Chdir(home)
		seed, err := db.Open("watchtower.db")
		require.NoError(t, err)
		res, err := seed.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
		require.NoError(t, err)
		convID, err := res.LastInsertId()
		require.NoError(t, err)
		require.NoError(t, seed.Close())
		// The session's own open: the path it returns is what the wiring
		// gets, as `ai session` passes it.
		require.NoError(t, os.WriteFile(setFlagConfig(t), []byte("active_workspace: test-ws\n"), 0o600))
		cfg, database, dbPath, conv, err := openAISessionConversation(convID, "watchtower.db")
		require.NoError(t, err)
		t.Cleanup(func() { _ = database.Close() })
		cfg.AI.Provider = "claude"
		cfg.AI.ClaudeAI.Connectors = true
		b, err := newSessionBackend(sessionWiring{cfg: cfg, database: database, dbPath: dbPath, conv: conv,
			model: "m", prompt: "p", turnFile: filepath.Join(t.TempDir(), "turn"), warn: io.Discard,
			claudeAI: resolveClaudeAI(cfg, "main", conv.ID, os.Environ(), io.Discard)})
		require.NoError(t, err)
		lb, ok := b.(*leasedBackend)
		require.True(t, ok, "%T", b)
		t.Cleanup(lb.release)
		opts, ok := chat.ClaudeOptionsForTest(lb.Backend)
		require.True(t, ok)
		assert.Contains(t, opts.MCPConfig, `"--db-path","`+filepath.Join(other, "real.db")+`"`)
		assert.Equal(t, filepath.Join(".", chat.ConnectorsFileName), opts.ConnectorsFile, "beside the configured path")
	})
	t.Run("codex session", func(t *testing.T) {
		// Codex runs in a neutral folder: its MCP server gets the file the
		// session's handle has open, absolute (#2595 fix round 4, codex P1).
		// codexSessionClient is what every codex backend build calls, a
		// provider switch's too.
		t.Setenv("HOME", t.TempDir())
		t.Setenv("CODEX_HOME", t.TempDir())
		home := physical(t, t.TempDir())
		other := physical(t, t.TempDir())
		require.NoError(t, os.Symlink(filepath.Join(other, "real.db"), filepath.Join(home, "watchtower.db")))
		t.Chdir(home)
		database, err := db.Open("watchtower.db")
		require.NoError(t, err)
		t.Cleanup(func() { _ = database.Close() })
		cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: "codex"}}
		c, err := codexSessionClient(sessionWiring{cfg: cfg, database: database, dbPath: "watchtower.db", model: "m",
			conv: &db.ChatConversation{ID: 3}, mcpArgs: []string{"--chat", "--surface", "main"}})
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(other, "real.db"), codexMCPDBPath(t, c.ArgsForTest("sys", "msg")))
	})
}

// TestChatChild_QuickConnectionsFromTheSessionsHandle (#2595 fix round 4,
// codex P2): the warm Claude session mounts the Quick Connections of the
// database its handle has open — a link retargeted since the open never
// mounts another database's connections.
func TestChatChild_QuickConnectionsFromTheSessionsHandle(t *testing.T) {
	claudeAILoginEnv(t)
	t.Setenv("HOME", t.TempDir())
	home := physical(t, t.TempDir())
	first, second := filepath.Join(home, "first.db"), filepath.Join(home, "second.db")
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	cfg.AI.Provider = "claude"
	other, err := db.Open(second)
	require.NoError(t, err)
	id, err := other.InsertExternalConnection(db.ExternalConnection{Name: "trello", Kind: "stdio", Command: "npx", Enabled: true})
	require.NoError(t, err)
	require.NoError(t, other.SetExternalConnectionTools(id, []db.ExternalTool{{Name: "list_boards"}}, time.Now().UTC().Format(time.RFC3339)))
	require.Len(t, loadExternalMCPServersFrom(cfg, other, nil), 1, "the other database's connection mounts")
	require.NoError(t, other.Close())

	link := filepath.Join(home, "watchtower.db")
	require.NoError(t, os.Symlink(first, link))
	database, err := db.Open(link)
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink(second, link)) // retargeted after the open

	var mounted []ai.ExternalMCPServer
	heard := false
	b, err := newSessionBackend(sessionWiring{cfg: cfg, database: database, dbPath: link, conv: &db.ChatConversation{ID: 3},
		model: "m", prompt: "p", turnFile: filepath.Join(t.TempDir(), "turn"), warn: io.Discard,
		onMounted: func(ext []ai.ExternalMCPServer) { mounted, heard = ext, true }})
	require.NoError(t, err)
	lb, ok := b.(*leasedBackend)
	require.True(t, ok, "%T", b)
	t.Cleanup(lb.release)
	require.True(t, heard)
	assert.Empty(t, mounted, "the session's own database has no connection")
}

// codexMCPDBPath is the --db-path a codex launch's argv hands its
// watchtower MCP server.
func codexMCPDBPath(t *testing.T, argv []string) string {
	t.Helper()
	for _, a := range argv {
		if !strings.HasPrefix(a, "mcp_servers=") {
			continue
		}
		var cfg struct {
			MCPServers map[string]struct {
				Args []string `toml:"args"`
			} `toml:"mcp_servers"`
		}
		require.NoError(t, toml.Unmarshal([]byte(a), &cfg))
		for _, srv := range cfg.MCPServers {
			if i := slices.Index(srv.Args, "--db-path"); len(srv.Args) > 0 && srv.Args[0] == "mcp" && i >= 0 && i+1 < len(srv.Args) {
				return srv.Args[i+1]
			}
		}
	}
	t.Fatalf("no watchtower MCP server in %q", argv)
	return ""
}

// TestChatPlace_UnreadableDatabaseFileFailsTheRun (#2595 fix round 2, codex
// P2-5): a handle whose file cannot be read fails the run's start — never
// taken for a database with no file, which would put the chat in the shared
// neutral folder.
func TestChatPlace_UnreadableDatabaseFileFailsTheRun(t *testing.T) {
	_, database := gateTestDB(t)
	require.NoError(t, database.Close())
	_, err := resolveChatPlace(database, 7, "", "", 0, "", io.Discard)
	require.Error(t, err)
	_, err = sweepChatWorkDirs(database)
	require.Error(t, err)
}
