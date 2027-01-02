package ownerlines

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// threeAtWork is setFixture with sessions 8 and 9 beside 7, all in a turn, 9 not
// handed over.
func threeAtWork(t *testing.T) *fixture {
	f := setFixture(t, "claude")
	for id, conv := range map[int64]string{7: convA, 8: convB, 9: convC} {
		f.place(id, 2, 0)
		f.openIn(id, conv)
		f.stateOf(id, "working")
		f.append(conv, f.record("u1", wait, f.clock))
	}
	f.uncover(9)
	return f
}

// One read of a set asks the session host and, for each folder, git once.
func TestUnread_AsksOnceForTheSet(t *testing.T) {
	git, err := exec.LookPath("git")
	require.NoError(t, err)
	f := threeAtWork(t)
	require.NoError(t, exec.Command(git, "init", "-q", f.folder).Run())
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$*\" >> '"+calls+"'\nexec '"+git+"' \"$@\"\n"), 0o755)) // #nosec G306 -- run by the test
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	hosts := 0
	f.r.live = func(context.Context) (map[int64]bool, error) {
		hosts++
		return map[int64]bool{7: true, 8: true, 9: true}, nil
	}
	lists := func() int {
		raw, err := os.ReadFile(calls)
		require.NoError(t, err)
		return strings.Count(string(raw), "worktree list")
	}
	read := f.unread(umbrellaPlace)
	assert.Len(t, read.Lines, 2)
	assert.Len(t, read.NotHanded, 1)
	assert.Equal(t, 1, hosts)
	assert.Equal(t, 1, lists())

	f.unread(umbrellaPlace)
	assert.Equal(t, 2, hosts, "the next read asks anew")
	assert.Equal(t, 2, lists())
}

// An agent that began to work after the host was asked is not taken for dead.
func TestUnread_ATurnSinceTheHostWasAsked(t *testing.T) {
	f := threeAtWork(t)
	f.r.live = func(context.Context) (map[int64]bool, error) { return map[int64]bool{7: true, 8: true}, nil }
	f.tick()
	f.tick()
	f.approves(1, umbrellaPlace, false, nil)
	f.tick()
	assert.Empty(t, f.unread(umbrellaPlace).NotHanded, "killed in a turn before his approval")
	f.src.fail = func(_ context.Context, conv string) error {
		if conv == convA {
			f.stateOf(9, "working")
		}
		return nil
	}
	assert.Equal(t, []string{"Inbox cleanup"}, f.unread(umbrellaPlace).NotHanded)
}

// A host that does not answer leaves most of a short limit to the read.
func TestUnread_AHostThatHangsLeavesTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := threeAtWork(t)
		f.r.live = func(ctx context.Context) (map[int64]bool, error) {
			<-ctx.Done()
			return nil, errors.New("no answer")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		read, err := f.r.Unread(ctx, umbrellaPlace)
		require.NoError(t, err)
		assert.Len(t, read.Lines, 2)
		assert.Equal(t, 250*time.Millisecond, time.Since(start))
	})
}
