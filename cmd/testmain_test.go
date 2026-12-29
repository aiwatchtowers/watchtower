package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/auditlog"
	"watchtower/internal/browserwire"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/calendar"
	"watchtower/internal/chat/listenstub"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/devpack"
	"watchtower/internal/externalmcp"
	"watchtower/internal/extract"
	"watchtower/internal/gittest"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit/acpkittest"
	_ "watchtower/internal/harness/all"
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/codex/codexrun"
	"watchtower/internal/localsetup"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/policy"
	"watchtower/internal/secretstore"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionhost"
)

// TestMain installs the db schema template cache before running tests and
// points HOME at an empty directory for the whole package.
//
// The cmd package makes heavy use of db.Open(":memory:") — without the
// template cache every call runs goose migrations (~1 s each under -race),
// which exceeds Go's 10-minute test timeout on slow CI runners.
//
// HOME isolation: config.Load resolves an empty active_workspace from
// ~/.local/share/watchtower when exactly one workspace holds a database.
// Two dozen tests point flagConfig at a nonexistent file and expect a
// "config required" error; against the developer's real HOME they would
// instead resolve the real workspace and run the command for real (an AI
// query, a Slack sync). Tests that need their own HOME still t.Setenv it.
//
// GO_WANT_HELPER_PROCESS(_DELAYED) short-circuit: several tests
// (cmd/shutdown_test.go, cmd/sync_stop_test.go, cmd/ideas_test.go) re-exec
// the test binary into a specific helper test via the standard
// os/exec.Command(os.Args[0], ...) re-exec pattern — GO_WANT_HELPER_PROCESS
// for the swallows-SIGTERM-forever helper, GO_WANT_HELPER_PROCESS_DELAYED
// for the exits-shortly-after-SIGTERM one. That helper still runs through
// THIS package's TestMain first — it inherits it, there is no way to opt
// out per-test — so without this short-circuit every helper process pays
// the full db.InitTestTemplate cost (goose migrations against an in-memory
// db, ~8s under -race) before it ever reaches its own test body and prints
// "ready", which blows through the 5s readiness deadlines those tests use,
// and leaks a watchtower-cmd-tests-home-* temp dir per spawn (the helper
// exits via os.Exit/SIGKILL, so TestMain's own RemoveAll never runs for
// it). None of the fixture setup below (db template, isolated HOME) is
// relevant to a helper process — it doesn't touch the database or read
// config — so it must run before any of it, not just before the DB call
// specifically.
//
// extract-pdf-text short-circuit: the attachment extractor parses PDFs by
// re-executing os.Executable() with the hidden `extract-pdf-text <path>`
// command (pdfHelperArgv). Under `go test` that executable is this test
// binary, which would ignore the unknown arguments and run the whole suite
// again — so a cmd test that syncs a PDF must be served the parse here.
func TestMain(m *testing.M) {
	// The stand-in tool server of a scripted ACP agent (openCodeStub).
	acpkittest.Main(os.Getenv(acpkittest.EnvScenario))
	// Read tests' audit lines stay out of the machine's unified log.
	auditlog.SetSinkForTest(func(string) {})
	// Background AI reads allowed unless a test injects a consent reader.
	aiconsenttest.AllowByDefault()
	// No cmd test (nor the test binary run as the CLI) reaches the real
	// Keychain: no key source unless a test installs a fake store
	// (withTestKeyStore), so every file a test creates stays plaintext.
	keyStore = func() *dbkey.Store { return nil }
	// Sign-ins are sealed under a fixed test key instead (testSignIns), on those plaintext
	// databases.
	secretBackend = func() secretstore.Backend { return newTestSignIns() }
	secretstore.SetBackend(secretBackend())
	// No cmd test runs the real claude or codex through the workbench
	// install/removal runner: a test that needs them sets its own fake;
	// one that forgets gets this error instead of the machine's CLI.
	workbenchCommandRunner = refuseAgentCLIRunner
	// The `ai session --listen` stand-in (sync stop's chat tests).
	if os.Getenv(listenstub.Env) == "1" {
		listenstub.Main()
	}
	if len(os.Args) == 3 && os.Args[1] == extractPDFTextCmd.Name() {
		if err := extract.ServePDFHelper(os.Stdout, os.Stderr, os.Args[2]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	// The test binary as the real CLI (os.Args[1:] are its arguments), for
	// tests that need a process: signals, stdin EOF, exit codes.
	if os.Getenv(runCLIEnv) == "1" {
		// The codex-run test's socket folder (test binary only).
		if dir := os.Getenv(testCodexSocketDirEnv); dir != "" {
			relaySocketDir = func() (string, error) { return dir, nil }
		}
		// The joined run-started test's busy bound (test binary only).
		if busy, err := time.ParseDuration(os.Getenv(testRunStartedBusyEnv)); err == nil {
			runStartedBusy = busy
		}
		// The consent end-to-end test's CLI reads ai.background_runs from
		// its config.yaml, as the shipped binary does (test binary only).
		if os.Getenv(realConsentEnv) == "1" {
			aiconsent.SetCurrentOverrideForTest(nil)
		}
		// The owner-confirm argv test's listener is this test binary, not
		// the signed app: its subprocess trusts the peer (test binary only).
		if os.Getenv(trustTestPeerEnv) == "1" {
			ownerconfirm.VerifyPeer = func(context.Context, int) error { return nil }
		}
		// The browser call tests' Desktop is their fake, which no signature
		// check would pass (test binary only).
		if sock := os.Getenv(testBrowserSockEnv); sock != "" {
			browserDial = func(ctx context.Context, _ string, h browserwire.Hello) (*browserwire.Client, error) {
				return wiretest.DialSock(ctx, sock, h)
			}
		}
		// The download test must not depend on this computer's memory and
		// disk (test binary only).
		if os.Getenv(testBigMachineEnv) == "1" {
			aiLocalMachine = func(string) (localsetup.Machine, error) {
				return localsetup.Machine{MemoryGB: 64, FreeBytes: 500 * diskGB}, nil
			}
		}
		// The source-guard Execute test's policy (test binary only; the
		// shipped CLI reads managed preferences alone).
		if raw := os.Getenv(testPolicyEnv); raw != "" {
			var forced map[string]any
			if err := json.Unmarshal([]byte(raw), &forced); err != nil {
				fmt.Fprintf(os.Stderr, "testmain: %s: %v\n", testPolicyEnv, err)
				os.Exit(1)
			}
			policy.SetReaderForTesting(func() map[string]any { return forced })
		}
		// The clock a console turn's compose reads (orchestratorTurnNow),
		// fixed to stand for a slow compose (test binary only).
		if raw := os.Getenv(orchestratorTurnNowEnv); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				fmt.Fprintf(os.Stderr, "testmain: %s: %v\n", orchestratorTurnNowEnv, err)
				os.Exit(1)
			}
			orchestratorTurnNow = func() time.Time { return at }
		}
		// A composed Tune turn's wait for its turn lock (2 s shipped): the
		// busy tests answer at once (test binary only).
		if raw := os.Getenv(composeLockWaitEnv); raw != "" {
			wait, err := time.ParseDuration(raw)
			if err != nil {
				fmt.Fprintf(os.Stderr, "testmain: %s: %v\n", composeLockWaitEnv, err)
				os.Exit(1)
			}
			composeLockWait = wait
		}
		// The chat deleted after compose, before the start commit.
		if os.Getenv(composeDeleteBeforeStartEnv) == "1" {
			composeBeforeStartHook = func() {
				d, err := db.Open(aiFlagDBPath)
				if err != nil {
					fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
					os.Exit(1)
				}
				defer d.Close()
				if _, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, aiFlagConversation); err != nil {
					fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
					os.Exit(1)
				}
			}
		}
		// The waiting-daemon test's CLI: a Keychain that stays locked
		// (test binary only).
		if os.Getenv(lockedKeychainEnv) == "1" {
			kc := newFakeKeychain()
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			s := dbkey.NewStore(kc)
			keyStore = func() *dbkey.Store { return s }
			secretBackend = func() secretstore.Backend { return db.NewSecretBackend(nil) }
		}
		// The chat's leaf moved after compose, before the start commit.
		if leaf := os.Getenv(composeLeafBeforeStartEnv); leaf != "" {
			composeBeforeStartHook = func() {
				d, err := db.Open(aiFlagDBPath)
				if err != nil {
					fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
					os.Exit(1)
				}
				defer d.Close()
				if _, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`,
					leaf, aiFlagConversation); err != nil {
					fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
					os.Exit(1)
				}
			}
		}
		// A Watchman note written after compose, before the start commit.
		if os.Getenv(composeNoteBeforeStartEnv) == "1" {
			composeBeforeStartHook = func() {
				if err := writeTestNote(aiFlagDBPath, aiFlagConversation); err != nil {
					fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
					os.Exit(1)
				}
			}
		}
		os.Exit(Execute())
	}
	// The test binary as a stdio MCP server, a Quick Connection's command
	// in the automation MCP caller tests.
	if os.Getenv(fakeMCPServerEnv) == "1" {
		serveFakeMCP()
	}
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" || os.Getenv("GO_WANT_HELPER_PROCESS_DELAYED") == "1" {
		os.Exit(m.Run())
	}
	// No cmd test may start a real Quick Connection server or dial its URL
	// to list tools (QC-02); tests that need a listing stub it themselves.
	listServerTools = func(context.Context, externalmcp.ServerSpec) ([]db.ExternalTool, error) {
		return nil, errors.New("tools/list is stubbed out in cmd tests")
	}
	// No cmd test may touch the developer's own Copilot home, nor ask a
	// login shell for it: the variable is set, and names no folder.
	if err := os.Setenv("COPILOT_HOME", "/nonexistent/copilot-home"); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	// No cmd test may run a real codex (its app-server writes
	// ~/.codex/config.toml): codex is not found unless a test says otherwise.
	codexFindBinary = func() (string, error) { return "", devpack.ErrCodexNotFound }
	folderAgentFound = func(harness.Harness, *config.Config) bool { return false }
	codexAppServerStart = func(context.Context, string, []string, []string) (codex.AppServer, error) {
		return nil, errors.New("the codex app-server is stubbed out in cmd tests")
	}
	// No cmd test may ask a running Desktop for the owner's confirmation
	// (AGENT-07): by default the owner confirms, as their click in the
	// Desktop would. The AGENT-07 tests answer otherwise (withOwnerDesktop);
	// the agent-marker refusal comes first and never asks.
	askOwnerDesktop = func(context.Context, string, ownerconfirm.Request) (ownerconfirm.Reply, error) {
		return ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil
	}
	// No cmd test may ask GitHub for a branch protection through a real gh;
	// the arm tests that want one put a fake gh on PATH (withFakeGh).
	watchmanProtectionRun = func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, errors.New("gh is stubbed out in cmd tests")
	}
	// No cmd test may ask Google which login a row's token is (#2522); the
	// tests that need an answer stub googleAccountLogin themselves.
	googleAccountLogin = func(context.Context, calendar.GoogleOAuthConfig, string) (string, error) {
		return "", errors.New("Google is stubbed out in cmd tests")
	}
	// No cmd test may call Slack: `slack remove` revokes at a refused local
	// port unless a test points slackRevokeAPIURL at its own server.
	slackRevokeAPIURL = "http://127.0.0.1:1/"
	// No cmd test may spawn a real spare worktree prep (the test binary is
	// the executable); the spare tests run the command in process.
	workbenchSpareSpawn = func(int64, string) error { return nil }
	// No cmd test asks the machine's earlier darwin session hosts (#3134);
	// the tests of that union stub it themselves.
	cleanupLegacyLive = func(context.Context) ([]int64, error) { return nil, nil }
	// No cmd test asks a session host whose a process is, or reads a real
	// process's environment; the tests of holders set their own reads.
	cleanupSessionReads = func(string) *sessioncleanup.SessionReads {
		return &sessioncleanup.SessionReads{
			Scope: "test-scope",
			Runs:  func(context.Context) ([]sessionhost.HostRun, error) { return nil, nil },
			Env:   func(int) (sessioncleanup.EnvSession, error) { return sessioncleanup.EnvSession{}, nil },
		}
	}
	spareStartDelay = 0
	spareBackground = func(bool) {}
	// No git a cmd test starts may leave maintenance writing into a
	// t.TempDir repository after it returns.
	gittest.DisableBackgroundGit()
	// Most cmd tests open a fresh database file through the config; seeding
	// it from the migrated template instead of running goose from scratch
	// (~0.5 s per Open) took this package from past the 10-minute default
	// timeout to under three minutes.
	if err := db.InitTestFileTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	testRealHome = os.Getenv("HOME")
	sweepStaleTestHomes(os.TempDir(), time.Now().Add(-testHomeStaleAge))
	home, err := os.MkdirTemp("", testHomePrefix)
	if err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	// --config's default was computed at package init from the real home:
	// without this, a test that sets no config of its own reads the owner's
	// config.yaml, and a DB open through it (openDBFromConfig) creates that
	// workspace's database under the temp home, which later tests expecting
	// "no workspace" then auto-pick (order-dependent failures).
	flagConfig = filepath.Join(home, ".config", "watchtower", "config.yaml")
	// The flag's default moves with it: a reset to the default (a helper
	// putting back a --config it parsed) lands on the test home, never on
	// the owner's real config and database. --workspace's default is "".
	rootCmd.PersistentFlags().Lookup("config").DefValue = flagConfig
	// The codex chat disables the servers of every codex config layer; the
	// machine's own /etc/codex must not leak into a test's argv, and no
	// test reads the developer's CODEX_HOME.
	codex.SetSystemConfigDir(filepath.Join(home, "no-system-codex"))
	if err := os.Unsetenv("CODEX_HOME"); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	// A suite run inside a workbench session holds that run's channel: no
	// hook under test may register at the owner's session host.
	for _, name := range []string{sessionhost.RunTokenEnv, sessionhost.RunHostSocketEnv, sessionhost.RunWatchedEnv, messagingSocketEnv, messagingTokenEnv, codexrun.SocketEnv} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
			os.Exit(1)
		}
	}
	// No cmd test reaches the owner's session host: on darwin the default
	// socket does not follow HOME. A short path nothing can create reads as
	// "no host", and with SocketEnv set the legacy sockets are not asked
	// either. A test that runs its own host sets SocketEnv itself.
	if err := os.Setenv(sessionhost.SocketEnv, "/nonexistent/wt-test.sock"); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	// make exports the build profile's app credentials (.env): no test may
	// read the real ones, or a local `make test` differs from CI. A test that
	// needs one sets its own fake.
	for _, name := range []string{
		"WATCHTOWER_OAUTH_CLIENT_ID", "WATCHTOWER_OAUTH_CLIENT_SECRET", "RETIRED_SLACK_CLIENT_ID",
		"WATCHTOWER_GOOGLE_CLIENT_ID", "WATCHTOWER_GOOGLE_CLIENT_SECRET",
		"WATCHTOWER_JIRA_CLIENT_ID", "WATCHTOWER_JIRA_CLIENT_SECRET",
	} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
			os.Exit(1)
		}
	}
	// No cmd test writes a real Time Machine exclusion (BACKUP-01); the
	// backup_exclude tests record the calls through this seam.
	backupExcludeApply = func([]string) []error { return nil }
	// No test runs the owner's login shell (connections import).
	loginShellEnv = func() map[string]string { return nil }
	// Tests calling a command's RunE directly see it guarded, as every
	// Execute does through cobra's initializers (#608).
	applySourceGuards()
	os.Exit(finishTestMain(m.Run(), home, os.Stderr))
}

// testHomePrefix names TestMain's temp HOME under os.TempDir().
const testHomePrefix = "watchtower-cmd-tests-home-"

// testHomeStaleAge is how old a leftover temp HOME must be before a later
// run sweeps it: far past any live run, so a concurrent one is never hit.
const testHomeStaleAge = 24 * time.Hour

// testRealHome is the developer's HOME before TestMain replaced it, for a
// test that runs the go tool (its module cache lives under the real HOME).
var testRealHome string

// finishTestMain removes the package's temp HOME after m.Run (os.Exit skips
// deferred calls) and returns the exit code unchanged: a HOME it cannot
// remove (a straggling child still writing) is a warning, not a red run
// (#2130).
func finishTestMain(code int, home string, stderr io.Writer) int {
	if err := removeTestHome(home); err != nil {
		fmt.Fprintf(stderr, "testmain: warning: test HOME left behind: %v\n", err)
	}
	return code
}

// sweepStaleTestHomes removes the temp HOMEs under parent that runs which
// never reached finishTestMain (a panic, -timeout, a kill) left behind and
// that were last modified before cutoff. Best effort: errors are ignored.
func sweepStaleTestHomes(parent string, cutoff time.Time) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), testHomePrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = removeTestHome(filepath.Join(parent, e.Name()))
	}
}

// removeTestHome removes a temp HOME and reports what is left. A read-only
// subtree (a Go module cache a `go` run downloaded under it) is made
// writable first: os.RemoveAll alone stops at its files. One retry covers a
// child that wrote a last file between the walk and the removal.
func removeTestHome(home string) error {
	if root, err := os.OpenRoot(home); err == nil {
		_ = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = root.Chmod(path, 0o700)
			}
			return nil
		})
		_ = root.Close()
	}
	var err error
	for range 2 {
		err = os.RemoveAll(home)
		if _, statErr := os.Lstat(home); errors.Is(statErr, fs.ErrNotExist) {
			return nil
		}
	}
	left, _ := os.ReadDir(home)
	names := make([]string, 0, 10)
	for _, e := range left {
		if len(names) == 10 {
			names = append(names, "...")
			break
		}
		names = append(names, e.Name())
	}
	return fmt.Errorf("%s still holds %v (%v)", home, names, err)
}

// refuseAgentCLIRunner is the package's default workbenchCommandRunner under
// test: claude and codex are refused, anything else (git) runs. The
// refusal wraps exec.ErrNotFound, so a test sees what a CI runner without
// the CLI gives it.
func refuseAgentCLIRunner(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if base := filepath.Base(name); base == "claude" || base == "codex" {
		return nil, fmt.Errorf("a cmd test ran the real %s %v (set a fake workbenchCommandRunner): %w", base, args, exec.ErrNotFound)
	}
	return execCommandRunner(ctx, dir, name, args...)
}

// The guard refuses as a machine without the CLI would (fix round 4,
// item 7): callers that treat a missing claude as "not installed" see the
// same error here as on CI.
func TestRefuseAgentCLIRunnerIsNotFound(t *testing.T) {
	for _, name := range []string{"claude", "/usr/local/bin/codex"} {
		_, err := refuseAgentCLIRunner(context.Background(), t.TempDir(), name, "mcp", "get", "x")
		if !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("%s: %v does not wrap exec.ErrNotFound", name, err)
		}
	}
}

// writeTestNote writes a system note into conv and links it under the leaf in
// the same transaction, as the Watchman note writers do.
func writeTestNote(path string, conv int64) error {
	d, err := db.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id)
		VALUES (?, 'system', 'watchman note', 'complete', 9, 'note')`, conv)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := db.LinkChatRowTx(tx, conv, id, nil); err != nil {
		return err
	}
	return tx.Commit()
}
