package simtest_test

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/db"
	"watchtower/internal/gittest"
)

func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit() // the memory vault is a repository
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// run is one hand-over: host-b holds, writes two phases, maybe dies after
// writing and before shipping (a new process over the same database and
// hub dir), ships, and hands back to host-a. It returns host-a's rows and
// host-b's journal record seqs.
func run(t *testing.T, kill bool) ([]string, []uint64) {
	w := simtest.New(t, "host-a", "host-b")
	a := w.Node(simtest.NodeConfig{ID: "host-a", Peer: "host-b", Primary: "host-a", Role: journal.RolePrimary})
	b := w.Node(simtest.NodeConfig{ID: "host-b", Peer: "host-a", Primary: "host-a", Role: journal.RoleAOH})
	b.Tick()
	require.True(t, b.Phase(simtest.Emoji(t, "e1")))
	require.True(t, b.Phase(simtest.Emoji(t, "e2")))
	if kill {
		b.Restart()
		_, ok := b.Host.HeldNow()
		require.False(t, ok, "a new process is not held before its first tick")
	}
	b.Tick()
	_, ok := b.Host.HeldNow()
	require.True(t, ok, "the lease resumed after the restart")
	require.True(t, b.Phase(simtest.Emoji(t, "e3")))
	b.Tick()
	a.Tick()
	b.Tick()
	a.Tick()
	_, ok = a.Host.HeldNow()
	require.True(t, ok, "host-a holds after the hand-back")

	var seqs []uint64
	for name := range w.Records(t, "host-a") {
		if _, h, s, _, err := peer.ParseJournalName(name); err == nil && h == "host-b" {
			seqs = append(seqs, s)
		}
	}
	slices.Sort(seqs)
	return simtest.Emojis(t, a.DB), seqs
}

// TestAOHKillBetweenWriteAndShipEqualsUninterrupted: a process killed
// after its rows are written and before they ship leaves the same end
// state as one that was never killed: the rows ship from the database on
// the next start, nothing twice, nothing lost.
func TestAOHKillBetweenWriteAndShipEqualsUninterrupted(t *testing.T) {
	wantRows, wantSeqs := run(t, false)
	gotRows, gotSeqs := run(t, true)
	assert.Equal(t, []string{"e1", "e2", "e3"}, wantRows)
	assert.Equal(t, wantRows, gotRows)
	assert.Equal(t, wantSeqs, gotSeqs)
}
