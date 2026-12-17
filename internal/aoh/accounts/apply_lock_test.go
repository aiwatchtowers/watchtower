package accounts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/db"
	"watchtower/internal/db/lockmetrics"
)

// A batch of about 900 KB applies inside the lock-metrics threshold, with
// the real account map: Apply resolves every account the batch names
// (accounts.Mapper, reading handback_account_map inside its write
// transaction), so that cost is measured with the rest. It lives here, not
// in the journal package, because accounts imports journal.
//
// The bound is on the process CPU time Apply spends (user + sys, getrusage),
// not wall clock: on a loaded machine (other test suites, other sessions)
// the scheduler can keep the transaction off-CPU for hundreds of
// milliseconds, which says nothing about Apply's own cost and made the
// wall-clock bound flake. Wall clock, and any slow transaction lockmetrics
// recorded (also wall clock), are logged only. The package has no parallel
// tests, so the process's CPU time in that window is Apply's (plus the Go
// runtime's own, which only makes the bound stricter).
func TestAOHApplyHoldsWriteLockUnder200ms(t *testing.T) {
	if v := os.Getenv("WATCHTOWER_DBLOCK_THRESHOLD_MS"); v != "" {
		t.Skipf("WATCHTOWER_DBLOCK_THRESHOLD_MS=%q overrides the default threshold", v)
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "watchtower.db")
	wdb, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = wdb.Close() })
	a := wdb.DB

	// A realistic mix: targets (host-origin keys), Inbox items under them
	// (JournalOwner merge checks, a remapped reference), Slack messages
	// (account tags, kb_dirty marks), across two Slack accounts, signed
	// into the two hosts in opposite orders, so every reference is mapped.
	// Half the Inbox items are held here already (written before the
	// triggers, so never logged), so those rows take the update path.
	text := strings.Repeat("x", 900)
	for i := 2; i <= 250; i += 2 {
		ts := fmt.Sprintf("1700000000.%06d", i)
		exec(t, a, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status) VALUES (?, '1:C1', ?, '1:U1', 'mention', 'pending')`, i, ts)
	}
	_, err = journal.InstallTriggers(ctx, a, journal.RoleAOH)
	require.NoError(t, err)
	signIn(t, a, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})

	p := openDB(t, journal.RolePrimary)
	signIn(t, p, nil, [][2]string{{"T2", "UB"}, {"T1", "UA"}})
	for i := 1; i <= 250; i++ {
		ts := fmt.Sprintf("1700000000.%06d", i)
		exec(t, p, `INSERT INTO targets (id, text, period_start, period_end) VALUES (?, ?, '2026-12-01', '2026-12-31')`, i, fmt.Sprintf("t%d %s", i, text[:200]))
		// Even ids: T1's C1 (account 2 here, 1 there, onto the held
		// rows); odd ids: T2's C2 (account 1 here, 2 there).
		ch, user := "2:C1", "2:U1"
		if i%2 == 1 {
			ch, user = "1:C2", "1:U2"
		}
		exec(t, p, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status, snippet, target_id) VALUES (?, ?, ?, ?, 'mention', 'pending', ?, ?)`, i, ch, ts, user, text, i)
		exec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text, thread_ts) VALUES (?, ?, ?, ?, '')`, ch, ts, user, text)
	}

	// The writer cuts the mix into seqs at the record limit; each seq is
	// one Apply, and the biggest must be near that limit.
	l := newLink(t, p)
	l.ship(t)
	got, err := journal.Pull(ctx, l.f, l.saver.Zone, ring{wsKey}, aoh, 0, nil)
	require.NoError(t, err)
	require.NotEmpty(t, got.Batches)
	biggest := 0
	for _, b := range got.Batches {
		size := 0
		for _, r := range b.Rows {
			raw, err := json.Marshal(r)
			require.NoError(t, err)
			size += len(raw)
		}
		biggest = max(biggest, size)
		start, cpu0 := time.Now(), processCPU(t)
		res, err := journal.Apply(ctx, a, atAOH, b, accounts.Mapper{})
		cpu, took := processCPU(t)-cpu0, time.Since(start)
		require.NoError(t, err)
		require.True(t, res.Applied, "%+v", res)
		require.Zero(t, res.Skipped, "every row of the mix applies")
		t.Logf("seq %d: applied %d rows, %d bytes in %s CPU, %s wall clock", b.SeqFrom, len(b.Rows), size, cpu, took)
		assert.Less(t, cpu, cpuBound(), "seq %d: %d rows, %d bytes", b.SeqFrom, len(b.Rows), size)
	}
	require.Greater(t, biggest, 850_000, "the test needs a batch near the record limit")
	assert.Equal(t, 250, count(t, a, `SELECT COUNT(*) FROM inbox_items WHERE target_id IS NOT NULL`))
	assert.Equal(t, 125, count(t, a, `SELECT COUNT(*) FROM inbox_items WHERE channel_id = '1:C1' AND snippet != ''`), "T1's items mapped to this host's account 1, onto the held rows")
	assert.Positive(t, count(t, a, `SELECT COUNT(*) FROM kb_dirty`))

	raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), lockmetrics.FileName))
	if os.IsNotExist(err) {
		return
	}
	require.NoError(t, err)
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var e lockmetrics.Event
		require.NoError(t, json.Unmarshal([]byte(line), &e), line)
		if e.Kind == lockmetrics.KindTx && strings.Contains(e.Site, "journal.Apply") {
			t.Logf("lockmetrics recorded a slow apply (wall clock): %s", line)
		}
	}
}

// cpuBound is the lock-metrics bound, widened under the race detector and,
// twice, under coverage instrumentation (CI's coverage shard measured 214 ms
// CPU for the 900 KB seq); a plain run keeps 200 ms.
func cpuBound() time.Duration {
	bound := lockmetrics.DefaultThreshold * raceSlowdown
	if testing.CoverMode() != "" {
		bound *= 2
	}
	return bound
}

// processCPU is the user + system CPU time this process has used.
func processCPU(t *testing.T) time.Duration {
	t.Helper()
	var ru syscall.Rusage
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &ru))
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
