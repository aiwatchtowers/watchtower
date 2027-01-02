package sessionfeed

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/rollout"
)

// endsAfter is a ctx that ends once its error was asked for n times.
type endsAfter struct {
	context.Context
	n int
}

func (c *endsAfter) Err() error {
	if c.n--; c.n < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// A main-thread read opens no sidecar, so one that cannot be read neither
// fails it nor puts its path in the log (FILES-01).
func TestReadMain_OpensNoSidecar(t *testing.T) {
	c := twoAgentsFx(t)
	side := filepath.Join(strings.TrimSuffix(c.Path, ".jsonl"), "subagents", "agent-ag1.jsonl")
	require.NoError(t, os.Chmod(side, 0))
	opens := countSidecarOpens(t)
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })

	entries, err := ReadMain(context.Background(), c)
	require.NoError(t, err)
	assert.NotEmpty(t, entries)
	assert.Empty(t, opens)
	assert.Empty(t, logged.String())
}

func TestReadMain_NoFileYet(t *testing.T) {
	for _, path := range []string{"", filepath.Join(t.TempDir(), "none.jsonl")} {
		entries, err := ReadMain(context.Background(), Conversation{AgentSessionID: "A", Path: path})
		require.NoError(t, err)
		assert.Empty(t, entries)
	}
}

// The read of a file ends with its ctx, also half-way and in a compressed
// rollout, whose broken read is otherwise an answer of its own ("<zstd>").
func TestReadConversation_EndsWithItsCtx(t *testing.T) {
	// Larger than the reader's buffer, so the end comes between two reads.
	long := writeConv(t, t.TempDir(), "A", join(userStr("u1", repeat("x", 300_000)), userStr("u2", "end")))
	plain := codexRolloutFile(t, readFixture(t, "mixed.jsonl"))
	packed := codexRolloutFile(t, readFixture(t, "mixed.jsonl"))
	compressInPlace(t, packed.Path)
	for name, c := range map[string]Conversation{"claude": long, "codex": plain, "compressed": packed} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := BuildContext(ctx, []Conversation{c}, nil, nil)
			require.ErrorIs(t, err, context.Canceled)
			_, err = ReadMain(&endsAfter{Context: context.Background(), n: 1}, c)
			require.ErrorIs(t, err, context.DeadlineExceeded, "half-way")
		})
	}
}

// A compressed rollout that cannot be read is an error, never a conversation
// with nothing in it; the feed still counts it.
func TestReadMain_UnreadableCompressedRollout(t *testing.T) {
	broken := codexRolloutFile(t, []byte("\x28\xb5\x2f\xfdnot a frame"))
	huge := codexRolloutFile(t, nil)
	f, err := os.Create(huge.Path)
	require.NoError(t, err)
	enc, err := zstd.NewWriter(f)
	require.NoError(t, err)
	_, err = io.CopyN(enc, zeros{}, rollout.MaxDecompressed+1)
	require.NoError(t, err)
	require.NoError(t, enc.Close())
	require.NoError(t, f.Close())

	_, err = ReadMain(context.Background(), broken)
	require.ErrorIs(t, err, errCompressed)
	assert.NotContains(t, err.Error(), filepath.Base(broken.Path))
	_, err = ReadMain(context.Background(), huge)
	require.ErrorIs(t, err, rollout.ErrTooLarge)

	whole := codexRolloutFile(t, readFixture(t, "mixed.jsonl"))
	compressInPlace(t, whole.Path)
	entries, err := ReadMain(context.Background(), whole)
	require.NoError(t, err)
	assert.NotEmpty(t, entries)
}

// zeros is an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// readFrom reads c on from the cursor of res.
func readFrom(c Conversation, res *Result) (*Result, error) {
	return ReadMainFrom(context.Background(), c, &Cursor{Conv: c.AgentSessionID, Offset: res.Offset, Mark: res.Mark})
}

func entryTexts(es []Entry) []string {
	out := []string{}
	for _, e := range es {
		out = append(out, e.Text)
	}
	return out
}

func codexUser(text string) string {
	return liveRec("event_msg", map[string]any{"type": "user_message", "message": text}) + "\n"
}

func TestReadMainFrom_OnlyWhatCameAfterTheCursor(t *testing.T) {
	claude := writeConv(t, t.TempDir(), "A", userStr("u1", "first"))
	codex := codexRolloutFile(t, []byte(codexUser("first")))
	for name, tc := range map[string]struct {
		c    Conversation
		more string
		pack bool
	}{
		"claude":     {c: claude, more: userStr("u2", "second")},
		"codex":      {c: codex, more: codexUser("second")},
		"compressed": {c: codexRolloutFile(t, []byte(codexUser("first"))), more: codexUser("second"), pack: true},
	} {
		t.Run(name, func(t *testing.T) {
			whole, err := ReadMainFrom(context.Background(), tc.c, nil)
			require.NoError(t, err)
			assert.Equal(t, []string{"first"}, entryTexts(whole.Entries))
			again, err := readFrom(tc.c, whole)
			require.NoError(t, err)
			assert.Empty(t, again.Entries)

			f, err := os.OpenFile(tc.c.Path, os.O_APPEND|os.O_WRONLY, 0)
			require.NoError(t, err)
			_, err = f.WriteString(tc.more)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			if tc.pack {
				compressInPlace(t, tc.c.Path)
			}
			more, err := readFrom(tc.c, whole)
			require.NoError(t, err)
			assert.Equal(t, []string{"second"}, entryTexts(more.Entries))
		})
	}
}

// A transcript that ends before the cursor, or whose text at the cursor is the
// middle of a line, is another one than was read: never "nothing new".
func TestReadMainFrom_AnotherTranscript(t *testing.T) {
	long := join(codexUser("first"), codexUser("second"))
	for name, text := range map[string]string{
		"shorter": codexUser("new"),
		"empty":   "",
		"longer":  codexUser(repeat("x", 500)),
	} {
		for _, pack := range []bool{false, true} {
			c := codexRolloutFile(t, []byte(long))
			whole, err := ReadMainFrom(context.Background(), c, nil)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(c.Path, []byte(text), 0o600))
			if pack {
				compressInPlace(t, c.Path)
			}
			_, err = readFrom(c, whole)
			require.ErrorIs(t, err, ErrShort, "%s, compressed: %v", name, pack)
			// The feed goes on as before.
			_, err = Build([]Conversation{c}, &Cursor{Conv: "A", Offset: whole.Offset}, nil)
			require.NoError(t, err)
		}
	}
	claude := writeConv(t, t.TempDir(), "A", join(userStr("u1", "first"), userStr("u2", "second")))
	whole, err := ReadMainFrom(context.Background(), claude, nil)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(claude.Path, []byte(userStr("u1", "first")), 0o600))
	_, err = readFrom(claude, whole)
	require.ErrorIs(t, err, ErrShort)
}

func TestReadMainFrom_NoTranscript(t *testing.T) {
	c := Conversation{AgentSessionID: "A", Path: filepath.Join(t.TempDir(), "none.jsonl")}
	for _, after := range []*Cursor{nil, {Conv: "A", Offset: 10}} {
		res, err := ReadMainFrom(context.Background(), c, after)
		require.NoError(t, err)
		assert.Nil(t, res)
	}
}

func TestReadMainFrom_UnreadableAfterACursor(t *testing.T) {
	c := codexRolloutFile(t, []byte("\x28\xb5\x2f\xfdnot a frame"))
	_, err := ReadMainFrom(context.Background(), c, &Cursor{Conv: "A", Offset: 10})
	require.ErrorIs(t, err, errCompressed)
}
