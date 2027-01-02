package ownerlines

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
)

const pulledConv = "ses_0000"

// opencodeCLI is a fake OpenCode that answers an export of pulledConv with step,
// and the environment that finds it.
func opencodeCLI(t *testing.T, step opencodetest.Step) (bin string, env *harness.Env) {
	t.Helper()
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("HOME", t.TempDir())
	bin = opencodetest.FakeBinary(t, opencodetest.Script{"session export " + pulledConv + " --standalone": step})
	return bin, &harness.Env{Overrides: map[harness.ID]harness.Override{"opencode": {Binary: func() (string, error) { return bin, nil }}}}
}

func pulledLine(seq, id, text string) string {
	return `{"id":"evt_` + id + `","created":` + strconv.FormatInt(handedOver.Add(time.Minute).UnixMilli(), 10) + `,"type":"session.inbox.enqueued","durable":{"aggregateID":"` + pulledConv + `","seq":` + seq +
		`,"version":1},"data":{"inboxID":"` + id + `","item":{"type":"user","payload":{"text":"` + text + `","files":[],"agents":[]}}}}` + "\n"
}

// An OpenCode log that looks whole is read without the CLI; one with a hole is a
// failed read until an export fills it, and the hook's source never asks for one.
func TestSession_OpenCodeLog(t *testing.T) {
	setup := func(t *testing.T, step opencodetest.Step, opts ...SourceOption) (f *fixture, cli, log string) {
		f = newFixture(t, "claude")
		f.open(pulledConv)
		f.state("waiting")
		cli, env := opencodeCLI(t, step)
		log = filepath.Join(t.TempDir(), "events.jsonl")
		f.src.Source = oneFile{NewSource(f.d, harness.Env{}, opts...), sessionfeed.Conversation{AgentSessionID: pulledConv, Path: log, Harness: "opencode", Env: env}}
		require.NoError(t, os.WriteFile(log, []byte(pulledLine("0", "msg_1", "go")), 0o600))
		require.Equal(t, []string{"go"}, f.lines())
		return f, cli, log
	}
	write := func(t *testing.T, log string, lines string) {
		t.Helper()
		require.NoError(t, os.WriteFile(log, []byte(pulledLine("0", "msg_1", "go")+lines), 0o600))
	}
	for name, step := range map[string]opencodetest.Step{"exits 1": {Exit: 1}, "hangs": {Hang: true}} {
		t.Run("whole, a CLI that "+name, func(t *testing.T) {
			f, cli, log := setup(t, step)
			write(t, log, pulledLine("1", "msg_2", "wait"))
			assert.Equal(t, []string{"go", "wait"}, f.lines())
			assert.Empty(t, opencodetest.Calls(t, cli))
		})
	}
	t.Run("a hole", func(t *testing.T) {
		f, cli, log := setup(t, opencodetest.Step{Exit: 1})
		write(t, log, pulledLine("3", "msg_2", "wait"))
		_, err := f.read()
		require.ErrorIs(t, err, ErrUnread)
		assert.Len(t, opencodetest.Calls(t, cli), 1)
	})
	t.Run("a hole at the hook", func(t *testing.T) {
		f, cli, log := setup(t, opencodetest.Step{Exit: 1}, NoPrograms())
		write(t, log, pulledLine("3", "msg_2", "wait"))
		_, err := f.read()
		require.ErrorIs(t, err, ErrUnread)
		assert.Empty(t, opencodetest.Calls(t, cli))
	})
}
