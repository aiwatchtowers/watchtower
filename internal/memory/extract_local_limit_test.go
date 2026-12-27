package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

// promptLimitGen finds nothing in a prompt of up to limit bytes, and is not
// given a longer one. A prompt that contains bad fails with err.
type promptLimitGen struct {
	limit int
	bad   string
	err   error
	calls int
	read  []string // the prompts answered
}

func (g *promptLimitGen) Generate(_ context.Context, system, user, _ string) (string, *digest.Usage, string, error) {
	g.calls++
	if g.limit > 0 && len(system)+len(user) > g.limit {
		return "", nil, "", &localonly.ItemError{Kind: localonly.TooLong}
	}
	if g.bad != "" && strings.Contains(user, g.bad) {
		return "", nil, "", g.err
	}
	g.read = append(g.read, user)
	return "[]", &digest.Usage{}, "", nil
}

// timesRead is in how many answered prompts the text was.
func (g *promptLimitGen) timesRead(text string) int { return callsContaining(g.read, text) }

func slackLimitPipeline(t *testing.T, gen digest.Generator, channels ...string) (*Pipeline, *db.DB) {
	t.Helper()
	d := newTestDB(t)
	seedWorkspaceRow(t, d)
	seedUserRow(t, d, "U1ALICE", "alice")
	for _, c := range channels {
		seedChannelRow(t, d, c, strings.ToLower(c))
	}
	cfg := pipelineTestConfig()
	cfg.BatchMaxChannels = 20
	cfg.MaxWindowMessages = 200
	return NewPipeline(d, newTestVault(t), gen, cfg, t.Logf), d
}

func runMemory(t *testing.T, p *Pipeline) RunStats {
	t.Helper()
	stats, err := p.Run(context.Background())
	require.NoError(t, err)
	return stats
}

func slackWatermark(t *testing.T, d *db.DB) int64 {
	t.Helper()
	wm, err := d.MemoryWatermark()
	require.NoError(t, err)
	return int64(wm)
}

func extractFailures(t *testing.T, d *db.DB) []db.MemoryExtractFailure {
	t.Helper()
	rows, err := d.ListMemoryExtractFailures()
	require.NoError(t, err)
	return rows
}

// An ordinary busy channel in Cyrillic, two bytes a letter, does not fit the
// smallest context a local model may have. All of it is read, each message
// once, in one run.
func TestExtractLocal_CyrillicWindowIsReadInPieces(t *testing.T) {
	gen := &promptLimitGen{limit: 72_000}
	p, d := slackLimitPipeline(t, gen, "C1GEN")
	base := time.Now().Add(-3 * time.Hour).Unix()
	text := strings.Repeat("Привет, проверь сборку. ", 10) // 240 letters
	for i := range 200 {
		seedMessageRow(t, d, "C1GEN", fmt.Sprintf("%d.000100", base+int64(i)), "U1ALICE", fmt.Sprintf("%s№%03d.", text, i))
	}
	stats := runMemory(t, p)

	assert.Greater(t, gen.calls, len(gen.read), "the whole window did not fit")
	for i := range 200 {
		assert.Equal(t, 1, gen.timesRead(fmt.Sprintf("№%03d.", i)), "message %d", i)
	}
	assert.Zero(t, stats.WindowsFailed)
	assert.Zero(t, stats.WindowsQuarantined)
	assert.Empty(t, extractFailures(t, d))
	assert.Equal(t, base+199, slackWatermark(t, d))
}

func TestExtractLocal_LongBatchIsHalvedAtOnce(t *testing.T) {
	gen := &promptLimitGen{limit: 8_000}
	p, d := slackLimitPipeline(t, gen, "C1", "C2", "C3", "C4")
	base := time.Now().Add(-time.Hour).Unix()
	for i := range 4 {
		seedMessageRow(t, d, fmt.Sprintf("C%d", i+1), fmt.Sprintf("%d.000100", base+int64(i)), "U1ALICE",
			fmt.Sprintf("part-%d %s", i, strings.Repeat("x", 2_000)))
	}
	stats := runMemory(t, p)
	assert.Equal(t, 3, gen.calls, "the four, then two and two")
	assert.Len(t, gen.read, 2)
	assert.Zero(t, stats.WindowsFailed)
	assert.Empty(t, extractFailures(t, d))
	assert.Equal(t, base+3, slackWatermark(t, d))
}

// The watermark follows each piece, so a run that stops half-way does not read
// the finished ones again.
func TestExtractLocal_WatermarkMovesWithEachPiece(t *testing.T) {
	gen := &promptLimitGen{limit: 8_000, bad: "part-3", err: &localonly.Waiting{Reason: localonly.ServerDown}}
	p, d := slackLimitPipeline(t, gen, "C1")
	base := time.Now().Add(-time.Hour).Unix()
	for i := range 4 {
		seedMessageRow(t, d, "C1", fmt.Sprintf("%d.000100", base+int64(i)), "U1ALICE",
			fmt.Sprintf("part-%d %s", i, strings.Repeat("x", 2_000)))
	}
	stats := runMemory(t, p)
	require.Error(t, stats.Waits)
	assert.Equal(t, base+1, slackWatermark(t, d))
	assert.Empty(t, extractFailures(t, d), "a wait counts nothing")

	gen.bad = ""
	runMemory(t, p)
	assert.Equal(t, 1, gen.timesRead("part-0"))
	assert.Equal(t, base+3, slackWatermark(t, d))
}

// Only what cannot be cut, one second of a channel, spends the budget and is
// quarantined, by the rules there were. Its neighbours are read.
func TestExtractLocal_OnlyAnUncuttablePieceIsQuarantined(t *testing.T) {
	gen := &promptLimitGen{limit: 8_000}
	p, d := slackLimitPipeline(t, gen, "C1")
	base := time.Now().Add(-time.Hour).Unix()
	for i, text := range []string{"before", "giant " + strings.Repeat("x", 9_000), "same-second", "after"} {
		at := base + int64(i)
		if text == "same-second" {
			at--
		}
		seedMessageRow(t, d, "C1", fmt.Sprintf("%d.000%d00", at, i+1), "U1ALICE", text)
	}
	for run := 1; run < extractSoloAttempts; run++ {
		assert.Zero(t, runMemory(t, p).WindowsQuarantined)
		rows := extractFailures(t, d)
		require.Len(t, rows, 1)
		assert.Equal(t, run, rows[0].Failures, "at most once a run")
		assert.Equal(t, base, slackWatermark(t, d))
	}
	assert.Equal(t, 1, runMemory(t, p).WindowsQuarantined)
	rows := extractFailures(t, d)
	require.Len(t, rows, 1)
	assert.Equal(t, fmt.Sprintf("%d.000200", base+1), rows[0].FirstTS)
	assert.Equal(t, fmt.Sprintf("%d.000300", base+1), rows[0].LastTS, "a second is not cut")
	assert.Equal(t, base+3, slackWatermark(t, d))
	assert.Equal(t, 1, gen.timesRead("before"))
	assert.Positive(t, gen.timesRead("after"))
}

// Every other failure, the local model's too, leaves windows and batches whole.
func TestExtractLocal_OtherFailuresCutNothing(t *testing.T) {
	for name, err := range map[string]error{
		"cloud":     errors.New("prompt is too long"),
		"bad reply": &localonly.ItemError{Kind: localonly.BadReply, Sent: true},
	} {
		t.Run(name, func(t *testing.T) {
			gen := &promptLimitGen{bad: "alice", err: err}
			p, d := slackLimitPipeline(t, gen, "C1", "C2")
			base := time.Now().Add(-time.Hour).Unix()
			for i := range 4 {
				seedMessageRow(t, d, fmt.Sprintf("C%d", i%2+1), fmt.Sprintf("%d.000100", base+int64(i)), "U1ALICE", "hi")
			}
			assert.Equal(t, 2, runMemory(t, p).WindowsFailed)
			assert.Equal(t, 1, gen.calls)
			assert.Len(t, extractFailures(t, d), 2)
			assert.Zero(t, slackWatermark(t, d))
		})
	}
}
