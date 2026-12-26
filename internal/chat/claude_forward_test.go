package chat

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/aiconsent"
)

const forwardFlag = "--forward-subagent-text"

func TestClaudeArgs_ForwardHelpers(t *testing.T) {
	for _, on := range []bool{true, false} {
		assert.Equal(t, on, contains(claudeArgs(ClaudeOptions{ForwardHelpers: on}, "p", ""), forwardFlag))
	}
	// Nothing else moves: an embedded chat's argv is the main one's without
	// the flag.
	with := claudeArgs(ClaudeOptions{ForwardHelpers: true, Model: "m", Tools: "Read"}, "p", "c")
	i := indexOf(with, forwardFlag)
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, claudeArgs(ClaudeOptions{Model: "m", Tools: "Read"}, "p", "c"), append(with[:i:i], with[i+1:]...))
}

// With helpers forwarded every one of them runs inside its turn: the owner's
// own setting of the variable loses.
func TestClaudeEnv_HelpersStayInTheTurn(t *testing.T) {
	const key = "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"
	count := func(env []string) (n int, last string) {
		for _, kv := range env {
			if len(kv) > len(key) && kv[:len(key)+1] == key+"=" {
				n, last = n+1, kv[len(key)+1:]
			}
		}
		return
	}
	t.Setenv(key, "0")
	n, v := count(claudeEnv(ClaudeOptions{ForwardHelpers: true, Env: []string{key + "=0"}}))
	assert.Equal(t, 1, n)
	assert.Equal(t, "1", v)
	n, v = count(claudeEnv(ClaudeOptions{}))
	assert.Equal(t, 1, n)
	assert.Equal(t, "0", v, "an embedded chat's environment is untouched")
}

// A main chat's child has both: its helpers stay in the turn and the browser's
// verbs they run act as this chat, whatever was inherited or added.
func TestClaudeEnv_HelpersActAsTheirChat(t *testing.T) {
	for _, key := range []string{noBackgroundTasksEnv, agentbrowser.ChatEnv, aiconsent.TerminalSessionEnv} {
		t.Setenv(key, "7")
	}
	env := claudeEnv(ClaudeOptions{ForwardHelpers: true, ConversationID: 42, Env: []string{
		noBackgroundTasksEnv + "=0", agentbrowser.ChatEnv + "=8", aiconsent.TerminalSessionEnv + "=9"}})
	var got []string
	for _, kv := range env {
		switch key, _, _ := strings.Cut(kv, "="); key {
		case noBackgroundTasksEnv, agentbrowser.ChatEnv, aiconsent.TerminalSessionEnv:
			got = append(got, kv)
		}
	}
	assert.Equal(t, []string{noBackgroundTasksEnv + "=1", agentbrowser.ChatEnv + "=42"}, got)
	assert.Equal(t, agentbrowser.ChatEnv+"=42", env[len(env)-1], "the chat's own comes last")
}

// forwardRuns is which of the fake's runs got the flag.
func forwardRuns(t *testing.T, f fakeFiles) []bool {
	t.Helper()
	var out []bool
	for _, run := range argvRuns(t, f.argv) {
		out = append(out, contains(run, forwardFlag))
	}
	return out
}

// askOnce runs one session of one turn and returns the turn's events.
func askOnce(t *testing.T, opts ClaudeOptions, settle bool) []Event {
	t.Helper()
	h := startSession(t, NewClaudeBackend(opts), nil)
	h.next(EventSessionReady)
	if settle {
		synctest.Wait() // a CLI that refuses the flag is gone by now
	}
	h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "x"})
	evs := h.turnEvents()
	require.NoError(t, h.finish())
	return evs
}

// A CLI older than the flag refuses to start: the turn runs on a child
// without it and the owner sees no error. The binary is remembered until its
// file changes.
func TestClaudeBackend_NoForwardFlag(t *testing.T) {
	for name, late := range map[string]bool{"gone before the turn": false, "gone with the turn's message": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts, f := fakeClaude(t, "no_forward_flag")
				opts.ForwardHelpers = true
				if late {
					opts.Env = append(opts.Env, "FAKE_REFUSE_LATE=yes")
				}
				replays := 0
				opts.Replay = func(string, []Attachment) (string, error) { replays++; return "HISTORY ", nil }
				evs := askOnce(t, opts, !late)
				assert.NotContains(t, types(evs), EventError)
				assert.Equal(t, StatusComplete, evs[len(evs)-1].Status)
				assert.Equal(t, []bool{true, false}, forwardRuns(t, f), "once more, without the flag")
				assert.Equal(t, 1, replays)
				stdin, err := os.ReadFile(f.stdin)
				require.NoError(t, err)
				assert.Contains(t, string(stdin), "HISTORY ")

				evs = askOnce(t, opts, !late)
				assert.Equal(t, StatusComplete, evs[len(evs)-1].Status)
				assert.Equal(t, []bool{true, false, false}, forwardRuns(t, f), "the binary is remembered")

				info, err := os.Stat(opts.Binary)
				require.NoError(t, err)
				later := info.ModTime().Add(time.Hour)
				require.NoError(t, os.Chtimes(opts.Binary, later, later))
				evs = askOnce(t, opts, !late)
				assert.Equal(t, StatusComplete, evs[len(evs)-1].Status)
				assert.Equal(t, []bool{true, false, false, true, false}, forwardRuns(t, f), "an updated CLI is asked again")
			})
		})
	}
	t.Run("a Stop before the second start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			opts, f := fakeClaude(t, "no_forward_flag")
			opts.ForwardHelpers = true
			opts.Env = append(opts.Env, "FAKE_REFUSE_LATE=yes")
			opts.ProjectAttachments = []Attachment{{Name: "lids.pdf", Path: filepath.Join(t.TempDir(), "lids.pdf")}}
			opts.Warn = io.Discard
			b := NewClaudeBackend(opts).(*claudeBackend)
			_, err := b.Start(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { _ = b.Close() })
			start := b.opts.start
			b.opts.start = func(s childSpec) (*claudeChild, error) {
				t.Error("a child was started for a stopped turn")
				return start(s)
			}
			b.writeInterrupt = func(*claudeProc, []byte) error { return nil }
			// The Stop lands while the turn waits for the child that refuses.
			f.cli.last().beforeRefuse = func() { require.NoError(t, b.Cancel()) }
			var evs []Event
			require.NoError(t, b.Turn(t.Context(), Command{TurnID: "t1", Text: "x"}, func(e Event) { evs = append(evs, e) }))
			require.Len(t, evs, 1)
			assert.Equal(t, StatusInterrupted, evs[0].Status)
			assert.True(t, b.projectPending, "the project files reached no session")
		})
	})
	t.Run("any other early exit is an error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			opts, f := fakeClaude(t, "crash_always")
			opts.ForwardHelpers = true
			evs := askOnce(t, opts, true)
			assert.Equal(t, EventError, evs[len(evs)-1].Type)
			assert.Equal(t, []bool{true}, forwardRuns(t, f))
		})
	})
	t.Run("without the option the refusal is never read", func(t *testing.T) {
		for _, forwards := range []bool{false, true} {
			p := &claudeProc{forwarding: forwarding{forwards: forwards, binary: cliBinary{path: filepath.Join(t.TempDir(), "claude")},
				errDone: make(chan struct{}), stderr: &boundedBuffer{limit: 1 << 10}}}
			close(p.errDone)
			_, err := p.stderr.Write([]byte("error: unknown option '" + forwardFlag + "'"))
			require.NoError(t, err)
			assert.Equal(t, forwards, p.refused())
			assert.Equal(t, forwards, noForwardFlag.has(p.binary))
		}
	})
}

// The idle child that refuses the flag is replaced at once, so the warm
// start and the connector list do not wait for the first message.
func TestClaudeBackend_NoForwardFlagIdle(t *testing.T) {
	start := func(t *testing.T) (*claudeBackend, fakeFiles) {
		opts, f := fakeClaude(t, "no_forward_flag")
		opts.ForwardHelpers = true
		b := NewClaudeBackend(opts).(*claudeBackend)
		_, err := b.Start(t.Context())
		require.NoError(t, err)
		t.Cleanup(func() { _ = b.Close() })
		return b, f
	}
	t.Run("restarted before any message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, f := start(t)
			synctest.Wait()
			assert.Equal(t, []bool{true, false}, forwardRuns(t, f))
			assert.True(t, f.cli.last().alive())
			var last Event
			require.NoError(t, b.Turn(t.Context(), Command{TurnID: "t1", Text: "x"}, func(e Event) { last = e }))
			assert.Equal(t, StatusComplete, last.Status)
			assert.Len(t, f.cli.children(), 2, "the turn runs on the warm child")
		})
	})
	t.Run("not after Close", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b, f := start(t)
			b.mu.Lock()
			b.closed = true // Close came first
			b.mu.Unlock()
			synctest.Wait()
			assert.False(t, f.cli.last().alive())
			assert.Len(t, f.cli.children(), 1)
		})
	})
	t.Run("another early exit is left to the turn", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			opts, f := fakeClaude(t, "normal")
			opts.ForwardHelpers = true
			b := NewClaudeBackend(opts).(*claudeBackend)
			_, err := b.Start(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { _ = b.Close() })
			f.cli.last().kill()
			synctest.Wait()
			assert.Len(t, f.cli.children(), 1)
		})
	})
}

// The real process: its exit, its stderr pipe and its path are what decides.
func TestClaudeBackend_NoForwardFlagRealProcess(t *testing.T) {
	opts, f := fakeClaude(t, "no_forward_flag")
	useRealProcess(t, &opts)
	opts.ForwardHelpers = true
	link := filepath.Join(filepath.Dir(opts.Binary), "claude-link")
	require.NoError(t, os.Symlink(opts.Binary, link))
	opts.Binary = link // the CLI's own install is a link to its version
	evs := askOnce(t, opts, false)
	assert.NotContains(t, types(evs), EventError)
	assert.Equal(t, StatusComplete, evs[len(evs)-1].Status)
	assert.Equal(t, []bool{true, false}, forwardRuns(t, f))
}
