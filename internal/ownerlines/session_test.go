package ownerlines

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/rollout"
	"watchtower/internal/sessionfeed"
)

const wait = "do not merge yet"

// The read-result table of Part 4, a test a row.

func TestSession_ReadInFullWithNoLine(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "[Message from #12 “Inbox”] hello")
		read, err := f.read()
		require.NoError(t, err)
		assert.Empty(t, read.Lines)
		assert.Equal(t, sessionID, read.SessionID)
		assert.Equal(t, "Inbox cleanup", read.Title)
		assert.Zero(t, read.GoneAt)
	})
}

func TestSession_NeverRan(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		assert.Empty(t, f.lines(), "no conversation at all")
		// Claude Code's first conversation has its id from the app.
		f.exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, convA, sessionID)
		read, err := f.read()
		require.NoError(t, err)
		assert.Empty(t, read.Lines)
		assert.Equal(t, f.clock, read.ReadTo, "no entry at all: the read's start")
	})
}

func TestSession_MissingButSavedToTheEnd(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		require.Equal(t, []string{wait}, f.lines())
		f.remove(convA)
		for range 2 {
			assert.Equal(t, []string{wait}, f.lines())
		}
	})
}

func TestSession_MissingAndNotSaved(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		f.remove(convA)
		read, err := f.read()
		require.ErrorIs(t, err, ErrGone)
		require.NotErrorIs(t, err, ErrUnread)
		assert.Equal(t, f.clock, read.GoneAt)
		first := read.GoneAt
		read, err = f.read()
		require.ErrorIs(t, err, ErrGone)
		assert.Equal(t, first, read.GoneAt, "set once")
	})
}

func TestSession_MissingWhileItsTurnRuns(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.state("working")
		_, err := f.read()
		require.ErrorIs(t, err, ErrUnread)
		require.NotErrorIs(t, err, ErrGone)
		saved, _ := f.saved()
		assert.Nil(t, saved, "a failed read saves nothing")
	})
}

func TestSession_ReadInPartOrFailed(t *testing.T) {
	for _, cause := range []error{sessionfeed.ErrPartial, errors.New("disk")} {
		f := newFixture(t, "claude")
		f.open(convA)
		f.turn(convA, wait)
		f.open(convB)
		f.turn(convB, "go on")
		f.src.fail = func(_ context.Context, conv string) error {
			if conv == convA {
				return cause
			}
			return nil
		}
		read, err := f.read()
		require.ErrorIs(t, err, ErrUnread)
		require.ErrorIs(t, err, cause)
		assert.Empty(t, read.Lines)
		f.src.fail = nil
		assert.Equal(t, []string{wait, "go on"}, f.lines())
	}
}

// A disk that does not answer does not see ctx either.
func TestSession_BlockedReadEndsAtFiveSeconds(t *testing.T) {
	for name, tc := range map[string]struct {
		read  func(r *Reader) error
		limit time.Duration
	}{
		"Session": {func(r *Reader) error { _, err := r.Session(context.Background(), sessionID); return err }, 5 * time.Second},
		"Save":    {func(r *Reader) error { return r.Save(context.Background(), sessionID) }, time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, "claude")
				f.open(convA)
				f.turn(convA, wait)
				release := make(chan struct{})
				f.src.fail = func(context.Context, string) error { <-release; return nil }
				start := time.Now()
				err := tc.read(f.r)
				require.ErrorIs(t, err, ErrUnread)
				require.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, tc.limit, time.Since(start))
				close(release)
				synctest.Wait()
				saved, _ := f.saved()
				assert.Nil(t, saved, "what came too late is not saved")
			})
		})
	}
}

func TestSession_ReadsOnlyTheNewBytes(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.open(convB)
		f.turn(convB, "two")
		require.Equal(t, []string{"one", "two"}, f.lines())
		saved, _ := f.saved()
		f.turn(convB, "three")
		require.Equal(t, []string{"one", "two", "three"}, f.lines())
		for _, conv := range []string{convA, convB} {
			cursor := saved.Conversations[conv].Cursor
			require.NotEmpty(t, cursor)
			assert.Equal(t, []string{"", cursor}, f.src.reads[conv])
		}
	})
}

func TestSession_BackToAnEarlierConversation(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.lines()
		f.open(convB)
		f.turn(convB, "two")
		f.lines()
		f.open(convA)
		f.turn(convA, wait)
		assert.Equal(t, []string{"one", "two", wait}, f.lines())
		f.open(convB)
		f.turn(convB, "three")
		assert.Equal(t, []string{"one", "two", wait, "three"}, f.lines())
	})
}

func TestSession_OneOfSeveralConversationsMissing(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		for _, order := range [][2]string{{convA, convB}, {convB, convA}} {
			name := kind + "/A first"
			if order[1] == convA {
				name = kind + "/A last"
			}
			say := map[string]string{convA: wait, convB: "go on"}
			// other is what stays readable once A is gone.
			start := func(t *testing.T) *fixture {
				f := newFixture(t, kind)
				for _, conv := range order {
					f.open(conv)
					f.turn(conv, say[conv])
				}
				return f
			}
			t.Run(name+"/never saved", func(t *testing.T) {
				f := start(t)
				f.remove(convA)
				read, err := f.read()
				require.ErrorIs(t, err, ErrGone)
				assert.Equal(t, []string{"go on"}, texts(read.Lines))
				_, saved := f.saved()
				assert.Equal(t, []string{"go on"}, saved, "the other one is saved as usual")
			})
			t.Run(name+"/saved to the end", func(t *testing.T) {
				f := start(t)
				f.lines()
				f.remove(convA)
				assert.ElementsMatch(t, []string{wait, "go on"}, f.lines())
			})
			t.Run(name+"/a turn after the save", func(t *testing.T) {
				f := start(t)
				f.open(convA)
				f.lines()
				f.turn(convA, "and not tomorrow")
				f.remove(convA)
				read, err := f.read()
				require.ErrorIs(t, err, ErrGone)
				assert.ElementsMatch(t, []string{wait, "go on"}, texts(read.Lines), "what was saved of it stays")
			})
		}
	}
}

// Another conversation is current by the time the lost turn is looked for.
func TestSession_LostTurnBeforeAClear(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.lines()
		f.turn(convA, wait)
		f.remove(convA)
		f.open(convB)
		f.turn(convB, "two")
		_, err := f.read()
		require.ErrorIs(t, err, ErrGone)
	})
}

func TestSession_ConversationThatNeverStarted(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.lines()
		f.open(convB) // cleared, nothing typed yet
		assert.Equal(t, []string{"one"}, f.lines())
	})
	t.Run("no report since the save", func(t *testing.T) {
		both(t, func(t *testing.T, f *fixture) {
			f.open(convA)
			f.turn(convA, "one")
			f.lines()
			f.clock = f.clock.Add(time.Minute)
			f.exec(`INSERT INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at) VALUES (?, ?, ?)`,
				sessionID, convB, f.clock.Format(time.RFC3339))
			assert.Equal(t, []string{"one"}, f.lines())
		})
	})
	// A start of another conversation wipes what the row said of a turn in the
	// one before, so nothing proves that it had none.
	t.Run("another started since", func(t *testing.T) {
		both(t, func(t *testing.T, f *fixture) {
			f.open(convA)
			f.turn(convA, "one")
			f.lines()
			f.open(convB)
			f.lines()
			f.open(convC)
			_, err := f.read()
			require.ErrorIs(t, err, ErrGone)
			f.turn(convC, "two")
			assert.Equal(t, []string{"one", "two"}, f.lines(), "settled")
		})
	})
	t.Run("before the first save", func(t *testing.T) {
		both(t, func(t *testing.T, f *fixture) {
			f.open(convA)
			f.turn(convA, "one")
			f.open(convB)
			f.open(convC)
			f.turn(convC, "two")
			read, err := f.read()
			require.ErrorIs(t, err, ErrGone)
			assert.Equal(t, []string{"one", "two"}, texts(read.Lines))
			f.turn(convC, "three")
			assert.Equal(t, []string{"one", "two", "three"}, f.lines(), "once, until settled")
		})
	})
}

// A conversation left empty, read while another one was open and quiet.
func TestSession_NeverStartedAndSavedSince(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.lines()
		f.open(convB)
		f.lines()
		saved, _ := f.saved()
		assert.NotContains(t, saved.Conversations, convB, "nothing is known of it, nothing is claimed")
		f.turn(convB, wait)
		assert.Equal(t, []string{"one", wait}, f.lines(), "its first turn is read from the start")
	})
}

func TestSession_GoneIsSettled(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.remove(convA)
		f.open(convB)
		f.turn(convB, "two")
		first, err := f.read()
		require.ErrorIs(t, err, ErrGone, "a line before the loss was found settles nothing")
		f.turn(convB, "three")
		read, err := f.read()
		require.NoError(t, err)
		assert.Equal(t, []string{"two", "three"}, texts(read.Lines))
		assert.Equal(t, first.GoneAt, read.GoneAt, "still told")

		f.turn(convB, "four")
		f.remove(convB)
		read, err = f.read()
		require.ErrorIs(t, err, ErrGone, "another one")
		assert.True(t, read.GoneAt.After(first.GoneAt))
	})
}

// The owner's answer to an item left for the loss settles it; a line that may
// not be his does not.
func TestSession_GoneIsSettledByAnItem(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, wait)
	f.remove(convA)
	f.open(convB)
	first := f.gone()
	f.turn(convB, "<bash-stdout>\nok\n</bash-stdout>\ngo on")
	read, err := f.read()
	require.ErrorIs(t, err, ErrGone)
	require.Len(t, read.Lines, 1)
	require.Contains(t, read.Lines[0].Text, sessionfeed.DoubtMark)

	f.exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, error, created_at, decided_at)
		VALUES (1, ?1, 'ask', 'ask', 1, 'done', 'parked', ?2, ?3, ?3)`, sessionID, db.OwnerLinesGone, f.tick().Format(time.RFC3339))
	f.gone()
	f.exec(`UPDATE watchman_items SET owner_done_at = ?`, f.tick().Format(time.RFC3339))
	read, err = f.read()
	require.NoError(t, err)
	assert.Equal(t, first, read.GoneAt, "still told")
}

func TestSession_GoneAndBack(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		aside := filepath.Join(t.TempDir(), "aside")
		require.NoError(t, os.Rename(f.path(convA), aside))
		_, err := f.read()
		require.ErrorIs(t, err, ErrGone)
		require.NoError(t, os.Rename(aside, f.path(convA)))
		read, err := f.read()
		require.NoError(t, err)
		assert.Equal(t, []string{wait}, texts(read.Lines))
		assert.Zero(t, read.GoneAt)
	})
}

func compressed(t *testing.T, size int64) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := zstd.NewWriter(&b)
	require.NoError(t, err)
	chunk := append(bytes.Repeat([]byte(" "), 1<<20), '\n')
	for n := int64(0); n < size; n += int64(len(chunk)) {
		_, err = w.Write(chunk)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return b.Bytes()
}

func TestSession_UnreadableCompressedRollout(t *testing.T) {
	for name, raw := range map[string][]byte{
		"corrupt":   append([]byte{0x28, 0xb5, 0x2f, 0xfd}, "not a frame"...),
		"too large": compressed(t, rollout.MaxDecompressed+1),
	} {
		t.Run(name+"/the only one", func(t *testing.T) {
			f := newFixture(t, "codex")
			f.open(convA)
			f.turn(convA, wait)
			require.NoError(t, os.WriteFile(f.path(convA), raw, 0o600))
			err := f.r.Save(context.Background(), sessionID) // the longer limit: a slow machine unpacks for seconds
			require.ErrorIs(t, err, ErrUnread)
			require.NotErrorIs(t, err, context.DeadlineExceeded)
		})
		t.Run(name+"/the earlier one", func(t *testing.T) {
			f := newFixture(t, "codex")
			f.open(convA)
			f.turn(convA, wait)
			f.open(convB)
			f.turn(convB, "go on")
			require.NoError(t, os.WriteFile(f.path(convA), raw, 0o600))
			err := f.r.Save(context.Background(), sessionID) // the longer limit: a slow machine unpacks for seconds
			require.ErrorIs(t, err, ErrUnread)
			require.NotErrorIs(t, err, context.DeadlineExceeded)
		})
	}
}

// wholeAndInParts compares, for raw cut after every record, the lines of a
// read up to the cut and one on from it with the lines of one whole read.
func wholeAndInParts(t *testing.T, kind harness.ID, raw []byte) {
	cli, env := opencodeCLI(t, opencodetest.Step{Exit: 1}) // as the daemon reads: a CLI may be started
	defer func() { assert.Empty(t, opencodetest.Calls(t, cli), "a whole log needs none") }()
	lines := func(cuts ...int) []db.OwnerLine {
		path := filepath.Join(t.TempDir(), "transcript.jsonl")
		f := newFixture(t, "claude")
		f.open("conformance")
		f.state("waiting")
		f.src.Source = oneFile{NewSource(f.d, harness.Env{}), sessionfeed.Conversation{AgentSessionID: "conformance", Path: path, Harness: kind, Env: env}}
		f.exec(`UPDATE watchman_arming SET armed_at = '2020-01-01T00:00:00.000000000Z'`)
		var read Read
		for _, cut := range cuts {
			require.NoError(t, os.WriteFile(path, raw[:cut], 0o600))
			var err error
			read, err = f.read()
			require.NoError(t, err)
		}
		return read.Lines
	}
	whole := lines(len(raw))
	require.NotEmpty(t, whole)
	for i, b := range raw {
		if b == '\n' && i+1 < len(raw) {
			require.Equal(t, whole, lines(i+1, len(raw)), "cut at byte %d", i+1)
		}
	}
}

// oneFile is a Source with one conversation, wherever its file is.
type oneFile struct {
	Source
	conv sessionfeed.Conversation
}

func (s oneFile) Conversations(context.Context, int64) ([]sessionfeed.Conversation, error) {
	return []sessionfeed.Conversation{s.conv}, nil
}

func TestSession_CursorEqualsWholeRead(t *testing.T) {
	for _, kind := range []harness.ID{"claude", "codex", "opencode", "agy", "copilot"} {
		t.Run(string(kind), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "harness", string(kind), "testdata", "conformance", "feed", "transcript.jsonl"))
			require.NoError(t, err)
			wholeAndInParts(t, kind, raw)
		})
	}
	// Two sessions with the same transcripts, one read after every step.
	both(t, func(t *testing.T, each *fixture) {
		once := newFixture(t, each.kind)
		for _, step := range []struct{ conv, text string }{
			{convA, "one"}, {convB, "two"}, {convA, "three"}, {convC, "four"}, {convB, "five"}, {convA, wait},
		} {
			for _, f := range []*fixture{each, once} {
				f.open(step.conv)
				f.turn(step.conv, step.text)
				f.tick()
			}
			each.clock = each.clock.Add(-time.Second)
			each.lines()
		}
		want, got := once.lines(), each.lines()
		assert.Equal(t, []string{"one", "two", "three", "four", "five", wait}, want)
		assert.Equal(t, want, got)
	})
}

// A transcript written anew, as a compaction or a harness that reads its chat
// again does, is read whole; what was saved of the old one stays, once.
func TestSession_TranscriptWrittenAnew(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.turn(convA, "two")
		f.lines()
		raw, err := os.ReadFile(f.path(convA))
		require.NoError(t, err)
		second := raw[bytes.IndexByte(raw, '\n')+1:]
		require.NoError(t, os.WriteFile(f.path(convA), second, 0o600))
		assert.Equal(t, []string{"one", "two"}, f.lines(), "shorter than the cursor")
		f.turn(convA, wait)
		assert.Equal(t, []string{"one", "two", wait}, f.lines())
		_, saved := f.saved()
		assert.Equal(t, []string{"one", "two", wait}, saved)
	})
	t.Run("Replaced", func(t *testing.T) {
		f := newFixture(t, "claude")
		f.open(convA)
		f.turn(convA, "one")
		f.lines()
		f.turn(convA, wait)
		f.src.Source = replacing{f.src.Source}
		assert.Equal(t, []string{"one", wait}, f.lines())
	})
}

// replacing answers a read from a cursor with the whole conversation.
type replacing struct{ Source }

func (s replacing) Read(ctx context.Context, c sessionfeed.Conversation, _ *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	res, err := s.Source.Read(ctx, c, nil)
	if res != nil {
		res.Replaced = true
	}
	return res, err
}

func TestSession_LineCopiedIntoAResumedConversation(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		raw, err := os.ReadFile(f.path(convA))
		require.NoError(t, err)
		f.open(convB)
		f.append(convB, string(raw))
		f.turn(convB, "go on")
		for range 2 {
			assert.Equal(t, []string{wait, "go on"}, f.lines())
		}
	})
}

func TestSession_LineWithNoTimeGetsTheFirstRead(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.append(convA, strings.Replace(f.record("u1", wait, f.clock), `"timestamp"`, `"no_timestamp"`, 1))
	f.state("waiting")
	first, err := f.read()
	require.NoError(t, err)
	at := f.clock
	require.Len(t, first.Lines, 1)
	assert.Equal(t, at, first.Lines[0].At)
	assert.Equal(t, at, first.ReadTo, "no entry has a time")
	// Read whole again, it is the same line at the same time.
	f.src.Source = replacing{f.src.Source}
	again, err := f.read()
	require.NoError(t, err)
	assert.Equal(t, first.Lines, again.Lines)
}

func TestSession_ReadTo(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, "[Message from #12 “Inbox”] hello")
	newest := f.clock.Add(-2 * time.Second)
	for range 2 {
		read, err := f.read()
		require.NoError(t, err)
		assert.Equal(t, newest, read.ReadTo, "an entry of any kind; nothing new keeps it")
	}
}

func TestSession_ClosedOrNotCovered(t *testing.T) {
	f := newFixture(t, "claude")
	_, err := f.r.Session(context.Background(), 99)
	require.ErrorIs(t, err, ErrUnread, "nothing is known of it")
	require.NoError(t, f.r.Save(context.Background(), 99), "and there is nothing to save")

	f.open(convA)
	f.turn(convA, wait)
	f.exec(`DELETE FROM watchman_arming`)
	assert.Empty(t, f.lines())
	assert.Empty(t, f.src.reads, "a session Watchman does not cover is not read")

	require.NoError(t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: sessionID, ArmedAt: handedOver, ArmedBy: "desktop"}))
	f.lines()
	f.exec(`DELETE FROM terminal_sessions`)
	read, err := f.read()
	require.NoError(t, err)
	assert.Equal(t, []string{wait}, texts(read.Lines))
	assert.Equal(t, "Inbox cleanup", read.Title)
}

func TestSession_ClosedWithALostConversation(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, wait)
	f.remove(convA)
	require.NoError(t, f.r.Save(context.Background(), sessionID), "a lost transcript does not hold a close")
	f.exec(`DELETE FROM terminal_sessions`)
	_, err := f.read()
	require.ErrorIs(t, err, ErrGone)
}

// Another process saves between this read and its save.
func TestSession_AnotherSavedFirst(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, "one")
	other := New(f.d, f.src.Source, nil, func() time.Time { return f.clock })
	raced := 0
	f.src.fail = func(ctx context.Context, _ string) error {
		if raced++; raced == 1 {
			_, err := other.Session(ctx, sessionID)
			return err
		}
		return nil
	}
	assert.Equal(t, []string{"one"}, f.lines())
	assert.Equal(t, 2, raced, "read again")
}

func TestNewest(t *testing.T) {
	line := func(text string) db.OwnerLine { return db.OwnerLine{Text: text} }
	var many []db.OwnerLine
	for _, s := range strings.Split("abcdefghijkl", "") {
		many = append(many, line(s))
	}
	assert.Equal(t, many[2:], Newest(many), "the newest ten, oldest first")
	assert.Empty(t, Newest(nil))

	long := strings.Repeat("я", 5000) + wait
	got := Newest([]db.OwnerLine{line("old"), line(long)})
	require.Len(t, got, 1, "no room is left for an older one")
	assert.True(t, strings.HasSuffix(got[0].Text, wait))
	assert.Equal(t, strings.Repeat("я", 2000)+cutMark+strings.Repeat("я", 2000-len(wait))+wait, got[0].Text)

	got = Newest([]db.OwnerLine{line(strings.Repeat("x", 3000)), line(strings.Repeat("y", 1500)), line("z")})
	require.Len(t, got, 2)
	assert.Equal(t, "z", got[1].Text)
}

// An agent whose module reads its chats itself says "nothing yet" or "in part"
// of a transcript that is gone; the source says that it is not there.
func TestSource_PulledTranscriptGone(t *testing.T) {
	src := NewSource(nil, harness.Env{})
	for _, kind := range []harness.ID{"agy", "opencode"} {
		c := sessionfeed.Conversation{AgentSessionID: convA, Path: filepath.Join(t.TempDir(), "gone.jsonl"), Harness: kind}
		for _, after := range []*sessionfeed.Cursor{nil, {Conv: convA, Offset: 10}} {
			res, err := src.Read(context.Background(), c, after)
			require.NoError(t, err, "%s", kind)
			assert.Nil(t, res, "%s", kind)
		}
	}
}
