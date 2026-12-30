package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/inboxsetup"
	"watchtower/internal/tower/api"
)

const setupWords = `{"words": "anything from Boris, only when something breaks", "important": [{"kind": "person", "id": "1:UA"}]}`

const setupReply = `{"rules": [{"words": "anything from Boris", "action": "top", "people": [{"name": "Boris", "spellings": [], "numbers": [], "all": false}], "channels": [], "projects": [], "kinds": []}], "wishes": ["only when something breaks"]}`

// setupDraftEnv is a workspace with two people, whose cloud provider is a stub
// that keeps its arguments and its standard input.
type setupDraftEnv struct {
	*waitCLI
	argv, stdin string
}

func newSetupDraftEnv(t *testing.T) *setupDraftEnv {
	t.Helper()
	e := &setupDraftEnv{waitCLI: newWaitCLI(t)}
	e.exec(t, `UPDATE slack_accounts SET current_user_id = '1:UME', roster_synced_at = '2026-01-01T00:00:00Z'`)
	for id, name := range map[string]string{"1:UA": "Colleague A", "1:UB": "Boris K"} {
		require.NoError(t, e.d.UpsertUser(db.User{ID: id, Name: strings.ToLower(id[2:]), RealName: name}))
	}
	dir := t.TempDir()
	e.argv, e.stdin = filepath.Join(dir, "argv"), filepath.Join(dir, "stdin")
	stub := filepath.Join(dir, "claude")
	e.cloudSays(t, setupReply)
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\necho called >> '"+e.cloudMark+"'\nprintf '%s\\n' \"$@\" > '"+e.argv+"'\ncat > '"+e.stdin+"'\ncat '"+e.cloudReply+"'\n"), 0o700))
	e.ticked(t, stub, "")
	return e
}

// ticked writes the config with these sources kept on this Mac.
func (e *setupDraftEnv) ticked(t *testing.T, stub, sources string) {
	t.Helper()
	body := fmt.Sprintf("active_workspace: test\nclaude_path: %q\ndb: {schema_format: %d}\nai:\n  provider: claude\n  workers: 1\n"+
		"  local_only: {enabled: %t, on_battery: true, model: qwen, sources: [%s]}\n", stub, db.CurrentSchemaFormat, sources != "", sources)
	require.NoError(t, os.WriteFile(flagConfig, []byte(body), 0o600))
}

func (e *setupDraftEnv) draft(t *testing.T, stdin string) (code int, stdout, stderr string) {
	t.Helper()
	cmd, _, err := rootCmd.Find([]string{"inbox", "setup", "draft"})
	require.NoError(t, err)
	return execKeyCLI(t, []*cobra.Command{cmd}, stdin, "inbox", "setup", "draft", "--json")
}

func TestInboxSetupDraft_WordsNotInArguments(t *testing.T) {
	e := newSetupDraftEnv(t)
	code, stdout, stderr := e.draft(t, setupWords)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, []string{"rules", "wishes"}, jsonKeys(t, stdout))
	var got inboxsetup.Draft
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.Len(t, got.Rules, 2)
	assert.Equal(t, api.InboxRule{Action: "top", Label: "Messages to you from Boris K", Origin: "words",
		Senders: []string{"1:UB"}, Channels: []string{}, Projects: []string{}, Kinds: []string{}}, got.Rules[0])
	assert.Equal(t, "guess", got.Rules[1].Origin)
	assert.Equal(t, []string{"“only when something breaks” can't be a rule yet. You can ask for it later in Tune."}, got.Wishes)

	assert.NotContains(t, stderr, "not recorded", "the call goes to the usage spool")

	argv, err := os.ReadFile(e.argv)
	require.NoError(t, err)
	stdin, err := os.ReadFile(e.stdin)
	require.NoError(t, err)
	assert.NotContains(t, string(argv), "something breaks")
	assert.NotContains(t, string(argv), "Colleague A")
	assert.Contains(t, string(stdin), "something breaks")
}

// tableRows is every row of every table.
func tableRows(t *testing.T, d *db.DB) map[string]string {
	t.Helper()
	out := map[string]string{}
	for table := range allTableCounts(t, d) {
		out[table] = rowsOf(t, d, table)
	}
	return out
}

func rowsOf(t *testing.T, d *db.DB, table string) string {
	t.Helper()
	rows, err := d.Query(`SELECT * FROM "` + table + `"`)
	require.NoError(t, err)
	defer rows.Close()
	cols, err := rows.Columns()
	require.NoError(t, err)
	var b strings.Builder
	for rows.Next() {
		vals := make([]any, len(cols))
		for i := range vals {
			vals[i] = new(any)
		}
		require.NoError(t, rows.Scan(vals...))
		for _, v := range vals {
			fmt.Fprintf(&b, "%v|", *v.(*any))
		}
		b.WriteByte('\n')
	}
	require.NoError(t, rows.Err())
	return b.String()
}

func TestInboxSetupDraft_WritesNothing(t *testing.T) {
	e := newSetupDraftEnv(t)
	for name, c := range map[string]struct {
		stdin, reply string
		code         int
	}{
		"a draft":        {setupWords, setupReply, 0},
		"no words":       {`{"words": "", "important": [{"kind": "person", "id": "1:UA"}]}`, "", 0},
		"unreadable":     {setupWords, "Sure, done!", 1},
		"nothing given":  {`{}`, setupReply, 1},
		"not JSON":       {`anything from Boris`, setupReply, 1},
		"words too long": {`{"words": "` + strings.Repeat("a", 4001) + `"}`, setupReply, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e.cloudSays(t, c.reply)
			before := tableRows(t, e.d)
			code, stdout, stderr := e.draft(t, c.stdin)
			assert.Equal(t, c.code, code, stderr)
			if c.code != 0 {
				assert.Empty(t, stdout)
				assert.NotEmpty(t, stderr)
			}
			assert.Equal(t, before, tableRows(t, e.d))
		})
	}
}

func TestInboxSetupDraft_RefusedUnderAnAgent(t *testing.T) {
	e := newSetupDraftEnv(t)
	t.Setenv("CLAUDECODE", "1")
	code, stdout, stderr := e.draft(t, setupWords)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "under an AI agent")
	assert.NoFileExists(t, e.cloudMark)
}

func TestInboxSetupDraft_NoBackgroundConsentNeeded(t *testing.T) {
	e := newSetupDraftEnv(t)
	aiconsenttest.Use(t, "cli", nil, false)
	code, _, stderr := e.draft(t, setupWords)
	assert.Equal(t, 0, code, stderr)
	assert.FileExists(t, e.cloudMark)
}

// With a source ticked nothing goes to the cloud. That a local model answers
// it is TestLocalOnlyProof's; here there is none.
func TestInboxSetupDraft_LocalOnlySource(t *testing.T) {
	for _, source := range []string{"slack", "email"} {
		t.Run(source, func(t *testing.T) {
			e := newSetupDraftEnv(t)
			e.ticked(t, filepath.Join(filepath.Dir(e.argv), "claude"), source)
			code, stdout, stderr := e.draft(t, setupWords)
			assert.Equal(t, 1, code)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, localDown)
			assert.NoFileExists(t, e.cloudMark)
		})
	}
	e := newSetupDraftEnv(t)
	e.ticked(t, filepath.Join(filepath.Dir(e.argv), "claude"), "meetings")
	code, _, stderr := e.draft(t, setupWords)
	assert.Equal(t, 0, code, stderr)
}

type setupDraftGen func(ctx context.Context) error

func (g setupDraftGen) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	return "", nil, "", g(ctx)
}

func useSetupDraftGen(t *testing.T, g setupDraftGen) {
	t.Helper()
	prev := inboxSetupGeneratorFactory
	inboxSetupGeneratorFactory = func(*config.Config) digest.Generator { return g }
	t.Cleanup(func() { inboxSetupGeneratorFactory = prev })
}

// The app ends the command on Cancel, on its own limit and on quit: the model
// call must hear it, since a provider may run its CLI in another process group.
func TestInboxSetupDraft_TerminationCancelsTheCall(t *testing.T) {
	e := newSetupDraftEnv(t)
	useSetupDraftGen(t, func(ctx context.Context) error {
		require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM)) // caught: the command registered for it
		<-ctx.Done()
		return ctx.Err()
	})
	code, stdout, stderr := e.draft(t, setupWords)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.NotContains(t, stderr, "No answer from the AI in 90 seconds")
}

// The command as the app starts and ends it: its own process group, SIGTERM to
// the group. Neither the provider's CLI nor what that CLI started may stay.
func TestInboxSetupDraft_TerminationLeavesNoProviderProcess(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			newSetupDraftEnv(t)
			dir := t.TempDir()
			stub, pidFile := filepath.Join(dir, provider), filepath.Join(dir, "pids")
			require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\nsleep 600 >/dev/null 2>&1 &\n"+
				"echo $$ $! > '"+pidFile+".tmp'\nmv '"+pidFile+".tmp' '"+pidFile+"'\nwait\n"), 0o700))
			require.NoError(t, os.WriteFile(flagConfig, []byte(fmt.Sprintf(
				"active_workspace: test\n%s_path: %q\ndb: {schema_format: %d}\nai: {provider: %s, workers: 1}\n",
				provider, stub, db.CurrentSchemaFormat, provider)), 0o600))

			startSetupDraft(t, pidFile).endLikeTheApp(t, 8*time.Second)
		})
	}
}

// deafOpenCode makes a provider deaf to everything but SIGKILL the workspace's
// own, and returns the file it writes its pid and its child's to.
func deafOpenCode(t *testing.T) string {
	t.Helper()
	stub, cfg := newOpenCodeFolderStub(t, "", `
case "$line" in *'"method":"session/prompt"'*)
	trap '' INT TERM HUP
	/bin/sleep 600 </dev/null >/dev/null 2>&1 &
	echo "$$ $!" > pids.tmp; /bin/mv pids.tmp pids
	while :; do wait; done ;;
esac`)
	newSetupDraftEnv(t)
	require.NoError(t, os.WriteFile(flagConfig, []byte(fmt.Sprintf(
		"active_workspace: test\nagents: {opencode: {path: %q}}\ndb: {schema_format: %d}\nai: {provider: opencode, workers: 1}\n",
		cfg.Agents["opencode"].Path, db.CurrentSchemaFormat)), 0o600))
	return filepath.Join(stub.dir, "pids")
}

// An ACP provider runs in a process group of its own, so the app's signals
// never reach it: only the command ends it. This one is deaf to a cancel, to
// signals and to the end of its input. The app kills the command only after
// InboxSetupDraftCLI.terminationGrace (10 s), which must stay above this bound.
func TestInboxSetupDraft_TerminationEndsADeafProvider(t *testing.T) {
	r := startSetupDraft(t, deafOpenCode(t))
	require.NotEqual(t, r.cmd.Process.Pid, r.pids[0])
	group, err := syscall.Getpgid(r.pids[0])
	require.NoError(t, err)
	require.NotEqual(t, r.cmd.Process.Pid, group, "the provider is in the command's group: the test proves nothing")
	r.endLikeTheApp(t, 8*time.Second)
}

// A test that fails before it knows the provider's pids still leaves none of
// it: the provider's group is not the command's, so only the command ends it.
func TestInboxSetupDraft_TestsLeaveNoProcess(t *testing.T) {
	r := startSetupDraft(t, deafOpenCode(t))
	pids, pidFile := r.pids, r.pidFile
	r.pids, r.groups, r.pidFile = [2]int{}, [2]int{}, filepath.Join(t.TempDir(), "never")
	r.end(t)
	r.pidFile = pidFile // for the cleanup, if this fails
	for _, pid := range pids {
		assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) },
			2*time.Second, 10*time.Millisecond, "process %d is left", pid)
	}
}

// setupDraftRun is the command as the app starts it, in its own process group,
// once the provider's stub has written its pid and its child's.
type setupDraftRun struct {
	cmd          *exec.Cmd
	pidFile      string
	pids, groups [2]int // as read from pidFile; 0 before
	exited       chan struct{}
	out          *strings.Builder
}

func startSetupDraft(t *testing.T, pidFile string) *setupDraftRun {
	t.Helper()
	r := &setupDraftRun{pidFile: pidFile, exited: make(chan struct{}), out: &strings.Builder{}}
	r.cmd = exec.Command(os.Args[0], "--config", flagConfig, "inbox", "setup", "draft", "--json")
	r.cmd.Env = append(os.Environ(), runCLIEnv+"=1")
	r.cmd.Stdin, r.cmd.Stdout, r.cmd.Stderr = strings.NewReader(setupWords), r.out, r.out
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	r.cmd.WaitDelay = time.Second
	require.NoError(t, r.cmd.Start())
	go func() { _ = r.cmd.Wait(); close(r.exited) }()
	t.Cleanup(func() { r.end(t) })
	late := time.After(30 * time.Second)
	for !r.readPids() {
		select {
		case <-r.exited:
			t.Fatalf("the command ended before the call: %s", r.out)
		case <-late:
			t.Fatal("the provider's CLI never started")
		case <-time.After(10 * time.Millisecond):
		}
	}
	return r
}

// readPids is false until the stub has written both, each a pid a test may
// signal.
func (r *setupDraftRun) readPids() bool {
	b, err := os.ReadFile(r.pidFile)
	if err != nil {
		return false
	}
	var pids [2]int
	if n, _ := fmt.Sscan(string(b), &pids[0], &pids[1]); n != 2 || pids[0] <= 1 || pids[1] <= 1 {
		return false
	}
	r.pids = pids
	for i, pid := range pids {
		if group, err := syscall.Getpgid(pid); err == nil {
			r.groups[i] = group
		}
	}
	return true
}

func (r *setupDraftRun) exitsWithin(bound time.Duration) bool {
	select {
	case <-r.exited:
		return true
	case <-time.After(bound):
		return false
	}
}

// end leaves nothing of the run, whatever the test got to. The command goes
// first and by SIGTERM: it alone can end a provider whose pids are not known.
func (r *setupDraftRun) end(t *testing.T) {
	t.Helper()
	_ = r.cmd.Process.Signal(syscall.SIGTERM)
	r.exitsWithin(5 * time.Second)
	_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
	if r.pids[0] == 0 {
		r.readPids()
	}
	for i, pid := range r.pids {
		// Still the process that was read: a pid that is gone, or in another
		// group by now, is not the stub's.
		group, err := syscall.Getpgid(pid)
		if pid <= 1 || err != nil || group != r.groups[i] || group <= 1 || group == syscall.Getpgrp() {
			continue
		}
		_ = syscall.Kill(-group, syscall.SIGKILL)
	}
	if !r.exitsWithin(5 * time.Second) {
		t.Errorf("the command %d did not end", r.cmd.Process.Pid)
	}
}

// endLikeTheApp sends SIGTERM to the command's group; within the bound neither
// the provider's CLI nor its child is left.
func (r *setupDraftRun) endLikeTheApp(t *testing.T, bound time.Duration) {
	t.Helper()
	require.NoError(t, syscall.Kill(-r.cmd.Process.Pid, syscall.SIGTERM))
	for _, pid := range r.pids {
		require.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) },
			bound, 10*time.Millisecond, "process %d outlived the command", pid)
	}
	require.True(t, r.exitsWithin(bound), "the command outlived its provider")
	assert.NotEqual(t, 0, r.cmd.ProcessState.ExitCode(), r.out.String())
}

func TestInboxSetupDraft_Timeout(t *testing.T) {
	e := newSetupDraftEnv(t)
	prev := inboxSetupDraftTimeout
	require.Equal(t, 90*time.Second, prev)
	inboxSetupDraftTimeout = 300 * time.Millisecond
	t.Cleanup(func() { inboxSetupDraftTimeout = prev })
	useSetupDraftGen(t, func(ctx context.Context) error {
		<-ctx.Done()
		return fmt.Errorf("signal: killed")
	})
	code, stdout, stderr := e.draft(t, setupWords)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "No answer from the AI in 90 seconds")
}

// The app shows the last line of standard error: a plain sentence. What is
// behind it stands above, without the owner's words or the AI's answer.
func TestInboxSetupDraft_ReasonsArePlainSentences(t *testing.T) {
	const unreadable = "the AI's answer could not be read"
	for name, c := range map[string]struct {
		stdin, reply, config, line, detail string
	}{
		"not JSON":       {`quieter Boris`, "", "", "your words could not be read", "syntax error at byte 1"},
		"cut off":        {`{"words": "quieter Boris`, "", "", "your words could not be read", "unexpected EOF"},
		"another shape":  {`{"words": 4711}`, "", "", "your words could not be read", "wrong type at byte"},
		"no object":      {setupWords, "Sure, quieter Boris!", "", unreadable, "no JSON object found"},
		"broken answer":  {setupWords, `{"rules": quieter Boris}`, "", unreadable, "syntax error at byte"},
		"answer's shape": {setupWords, `{"rules": 4711}`, "", unreadable, "wrong type at byte"},
		"empty answer":   {setupWords, `{}`, "", unreadable, "no rule and no wish"},
		"no database":    {setupWords, "", "active_workspace: other\n", "Watchtower's data could not be read", "database"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSetupDraftEnv(t)
			e.cloudSays(t, c.reply)
			if c.config != "" {
				require.NoError(t, os.WriteFile(flagConfig, []byte(c.config), 0o600))
			}
			var stdout, stderr strings.Builder
			cmd := exec.Command(os.Args[0], "--config", flagConfig, "inbox", "setup", "draft", "--json")
			cmd.Env = append(os.Environ(), runCLIEnv+"=1")
			cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(c.stdin), &stdout, &stderr
			var exit *exec.ExitError
			require.ErrorAs(t, cmd.Run(), &exit)
			assert.Equal(t, 1, exit.ExitCode())
			assert.Empty(t, stdout.String())

			lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
			assert.Equal(t, c.line, lines[len(lines)-1])
			assert.Contains(t, strings.Join(lines[:len(lines)-1], "\n"), c.detail)
			for _, secret := range []string{"Boris", "quieter", "invalid character", "4711"} {
				assert.NotContains(t, stderr.String(), secret)
			}
		})
	}
}

func TestInboxSetupDraft_ProviderLimit(t *testing.T) {
	e := newSetupDraftEnv(t)
	useSetupDraftGen(t, func(context.Context) error { return errors.New("usage limit reached, resets at 5pm") })
	code, stdout, stderr := e.draft(t, setupWords)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Equal(t, "usage limit reached, resets at 5pm\n", stderr, "the screen shows the line as it is")
}
