package db

import (
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type leaseStep struct {
	Op      string `json:"op"`
	Owner   string `json:"owner"`
	OwnerID string `json:"owner_id"`
	TurnID  string `json:"turn_id"`
	NowMS   int64  `json:"now_ms"`
}

type leaseCase struct {
	Name   string      `json:"name"`
	Steps  []leaseStep `json:"steps"`
	Expect []struct {
		OK    bool `json:"ok"`
		Lease *struct {
			Owner               string `json:"owner"`
			OwnerID             string `json:"owner_id"`
			TurnID              string `json:"turn_id"`
			StartedAtMS         int64  `json:"started_at_ms"`
			HeartbeatAtMS       int64  `json:"heartbeat_at_ms"`
			CancelRequestedAtMS *int64 `json:"cancel_requested_at_ms"`
		} `json:"lease"`
	} `json:"expect"`
}

func seedLeaseConversation(t *testing.T, d *DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (created_at, updated_at) VALUES (1, 1)`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func claimChatLease(t *testing.T, d *DB, l ChatLease, nowMS int64) bool {
	t.Helper()
	tx, err := d.Begin()
	require.NoError(t, err)
	ok, err := ClaimChatLeaseTx(tx, l, nowMS)
	require.NoError(t, err)
	if ok {
		require.NoError(t, tx.Commit())
	} else {
		require.NoError(t, tx.Rollback())
	}
	return ok
}

func TestChatLeaseCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/chat_lease_cases.json")
	require.NoError(t, err)
	var cases []leaseCase
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			d := openTestDB(t)
			conv := seedLeaseConversation(t, d)
			require.Len(t, c.Expect, len(c.Steps))
			for i, s := range c.Steps {
				var ok bool
				switch s.Op {
				case "claim":
					ok = claimChatLease(t, d, ChatLease{
						ConversationID: conv, Owner: ChatLeaseOwner(s.Owner), OwnerID: s.OwnerID,
						TurnID: s.TurnID, StartedAtMS: s.NowMS, HeartbeatAtMS: s.NowMS,
					}, s.NowMS)
				case "heartbeat":
					ok, err = d.HeartbeatChatLease(conv, s.TurnID, s.NowMS)
					require.NoError(t, err)
				case "cancel":
					ok, err = d.RequestChatCancel(conv, s.TurnID, s.NowMS)
					require.NoError(t, err)
				case "release":
					tx, err := d.Begin()
					require.NoError(t, err)
					require.NoError(t, ReleaseChatLeaseTx(tx, conv, s.TurnID))
					require.NoError(t, tx.Commit())
					ok = true
				case "live": // shown as answering: the display predicate (FreshChatLeases)
					fresh, err := d.FreshChatLeases(s.NowMS)
					require.NoError(t, err)
					ok = slices.Contains(fresh, conv)
				default:
					t.Fatalf("unknown op %q", s.Op)
				}
				want := c.Expect[i]
				require.Equal(t, want.OK, ok, "step %d (%s) ok", i, s.Op)
				got, err := d.GetChatLease(conv)
				require.NoError(t, err)
				if want.Lease == nil {
					require.Nil(t, got, "step %d lease", i)
					continue
				}
				require.NotNil(t, got, "step %d lease", i)
				require.Equal(t, conv, got.ConversationID)
				require.Equal(t, want.Lease.Owner, string(got.Owner))
				require.Equal(t, want.Lease.OwnerID, got.OwnerID)
				require.Equal(t, want.Lease.TurnID, got.TurnID)
				require.Equal(t, want.Lease.StartedAtMS, got.StartedAtMS)
				require.Equal(t, want.Lease.HeartbeatAtMS, got.HeartbeatAtMS)
				require.Equal(t, want.Lease.CancelRequestedAtMS, got.CancelRequestedAtMS)
			}
		})
	}
}

func TestLease_ConcurrentClaimOneWins(t *testing.T) {
	d1, path := openTemp(t)
	d2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d2.Close() })
	conv := seedLeaseConversation(t, d1)

	handles := []*DB{d1, d2}
	owners := []ChatLeaseOwner{ChatLeaseDesktop, ChatLeaseHub}
	start := make(chan struct{})
	won := make([]bool, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range handles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var tx *sql.Tx
			tx, errs[i] = handles[i].Begin() // BEGIN IMMEDIATE (_txlock=immediate)
			if errs[i] != nil {
				return
			}
			won[i], errs[i] = ClaimChatLeaseTx(tx, ChatLease{
				ConversationID: conv, Owner: owners[i], OwnerID: "id", TurnID: string(owners[i]),
				StartedAtMS: 5000, HeartbeatAtMS: 5000,
			}, 5000)
			if errs[i] != nil || !won[i] {
				_ = tx.Rollback()
				return
			}
			errs[i] = tx.Commit()
		}()
	}
	close(start)
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.NotEqual(t, won[0], won[1], "exactly one claim wins: %v", won)

	got, err := d1.GetChatLease(conv)
	require.NoError(t, err)
	require.NotNil(t, got)
	winner := owners[0]
	if won[1] {
		winner = owners[1]
	}
	require.Equal(t, winner, got.Owner)
}

func TestLease_CascadeOnConversationDelete(t *testing.T) {
	d := openTestDB(t)
	conv := seedLeaseConversation(t, d)
	require.True(t, claimChatLease(t, d, ChatLease{
		ConversationID: conv, Owner: ChatLeaseDesktop, OwnerID: "app", TurnID: "t", StartedAtMS: 1, HeartbeatAtMS: 1,
	}, 1))
	_, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	got, err := d.GetChatLease(conv)
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestLease_ReleaseOwned(t *testing.T) {
	d := openTestDB(t)
	a, b, c := seedLeaseConversation(t, d), seedLeaseConversation(t, d), seedLeaseConversation(t, d)
	for _, x := range []struct {
		conv  int64
		owner ChatLeaseOwner
		id    string
	}{{a, ChatLeaseHub, "hub-1"}, {b, ChatLeaseHub, "hub-1"}, {c, ChatLeaseHub, "hub-2"}} {
		require.True(t, claimChatLease(t, d, ChatLease{
			ConversationID: x.conv, Owner: x.owner, OwnerID: x.id, TurnID: "t", StartedAtMS: 1, HeartbeatAtMS: 1,
		}, 1))
	}
	n, err := d.ReleaseOwnedChatLeases(ChatLeaseHub, "hub-1")
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	got, err := d.GetChatLease(c)
	require.NoError(t, err)
	require.NotNil(t, got)
}

func TestLease_OwnedListAndSessionLostMark(t *testing.T) {
	d := openTestDB(t)
	a, b := seedLeaseConversation(t, d), seedLeaseConversation(t, d)
	require.True(t, claimChatLease(t, d, ChatLease{ConversationID: a, Owner: ChatLeaseHub, OwnerID: "hub-1", TurnID: "ta",
		StartedAtMS: 1, HeartbeatAtMS: 1}, 1))
	require.True(t, claimChatLease(t, d, ChatLease{ConversationID: b, Owner: ChatLeaseDesktop, OwnerID: "hub-1", TurnID: "tb",
		StartedAtMS: 1, HeartbeatAtMS: 1}, 1))
	owned, err := d.OwnedChatLeases(ChatLeaseHub, "hub-1")
	require.NoError(t, err)
	require.Len(t, owned, 1)
	require.Equal(t, a, owned[0].ConversationID)
	require.Equal(t, "ta", owned[0].TurnID)

	insert := func(role, status, turn string) int64 {
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, status, turn_id, created_at)
VALUES (?, ?, 'x', ?, ?, 1)`, a, role, status, turn)
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		return id
	}
	partial, owner, done, other := insert("assistant", "partial", "ta"), insert("user", "complete", "ta"),
		insert("assistant", "complete", "ta"), insert("assistant", "partial", "tz")
	n, err := d.MarkChatTurnSessionLost(a, "ta", time.Unix(5, 0))
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	for id, want := range map[int64]string{partial: "session_lost", owner: "", done: "", other: ""} {
		var code sql.NullString
		require.NoError(t, d.QueryRow(`SELECT error_code FROM chat_messages WHERE id = ?`, id).Scan(&code))
		require.Equal(t, want, code.String, "message %d", id)
	}
}

func TestLease_FreshList(t *testing.T) {
	d := openTestDB(t)
	a, b := seedLeaseConversation(t, d), seedLeaseConversation(t, d)
	require.True(t, claimChatLease(t, d, ChatLease{ConversationID: a, Owner: ChatLeaseHub, OwnerID: "h", TurnID: "t1", StartedAtMS: 100_000, HeartbeatAtMS: 100_000}, 100_000))
	require.True(t, claimChatLease(t, d, ChatLease{ConversationID: b, Owner: ChatLeaseDesktop, OwnerID: "d", TurnID: "t2", StartedAtMS: 130_000, HeartbeatAtMS: 130_000}, 130_000))
	fresh, err := d.FreshChatLeases(150_000)
	require.NoError(t, err)
	require.Equal(t, []int64{a, b}, fresh)
	fresh, err = d.FreshChatLeases(160_000)
	require.NoError(t, err)
	require.Equal(t, []int64{a, b}, fresh, "a heartbeat exactly 60 s old is still held (the claim needs older)")
	fresh, err = d.FreshChatLeases(160_001)
	require.NoError(t, err)
	require.Equal(t, []int64{b}, fresh, "a heartbeat over 60 s old is stale")
}

// TestMarkChatTurnSessionLost_ClosesHelpers: the app or the hub closed with
// helpers running. One transaction gives the answer its code and fails its
// running helpers with their open steps; a helper that ended and another
// answer's helper stay, and a failed close leaves the code unset too.
func TestMarkChatTurnSessionLost_ClosesHelpers(t *testing.T) {
	d := openTestDB(t)
	conv := seedLeaseConversation(t, d)
	insert := func(q string, args ...any) int64 {
		t.Helper()
		res, err := d.Exec(q, args...)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	answer := func(turn string) int64 {
		return insert(`INSERT INTO chat_messages (conversation_id, role, text, status, turn_id, created_at)
VALUES (?, 'assistant', 'x', 'partial', ?, 1)`, conv, turn)
	}
	helper := func(message int64, tool, status string, ended any) int64 {
		return insert(`INSERT INTO chat_turn_helpers (message_id, seq, tool_id, status, started_at, ended_at)
VALUES (?, 0, ?, ?, 1, ?)`, message, tool, status, ended)
	}
	step := func(helper int64, key string, waiting int, ended any) int64 {
		return insert(`INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, waiting, started_at, ended_at)
VALUES (?, 0, ?, 'tool', ?, 1, ?)`, helper, key, waiting, ended)
	}
	lost, other := answer("ta"), answer("tb")
	running, done, foreign := helper(lost, "h1", "running", nil), helper(lost, "h2", "done", 2), helper(other, "h1", "running", nil)
	open, closed, foreignOpen := step(running, "s1", 1, nil), step(running, "s2", 0, 3), step(foreign, "s1", 0, nil)

	code := func() string {
		var c sql.NullString
		require.NoError(t, d.QueryRow(`SELECT error_code FROM chat_messages WHERE id = ?`, lost).Scan(&c))
		return c.String
	}
	_, err := d.Exec(`CREATE TRIGGER refuse BEFORE UPDATE ON chat_turn_helpers BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	_, err = d.MarkChatTurnSessionLost(conv, "ta", time.Unix(9, 0))
	require.ErrorContains(t, err, "refused")
	require.Empty(t, code(), "both updates or none")
	_, err = d.Exec(`DROP TRIGGER refuse`)
	require.NoError(t, err)

	for range 2 { // a second mark changes nothing
		n, err := d.MarkChatTurnSessionLost(conv, "ta", time.Unix(9, 0))
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
		require.Equal(t, "session_lost", code())
		type row struct {
			status, reason string
			ended          sql.NullFloat64
		}
		for id, want := range map[int64]row{
			running: {"failed", "the chat stopped before it finished", sql.NullFloat64{Float64: 9, Valid: true}},
			done:    {"done", "", sql.NullFloat64{Float64: 2, Valid: true}},
			foreign: {status: "running"},
		} {
			var got row
			require.NoError(t, d.QueryRow(`SELECT status, error, ended_at FROM chat_turn_helpers WHERE id = ?`, id).
				Scan(&got.status, &got.reason, &got.ended))
			require.Equal(t, want, got, "helper %d", id)
		}
		for id, want := range map[int64]sql.NullFloat64{
			open: {Float64: 9, Valid: true}, closed: {Float64: 3, Valid: true}, foreignOpen: {},
		} {
			var got sql.NullFloat64
			var waiting int
			require.NoError(t, d.QueryRow(`SELECT ended_at, waiting FROM chat_turn_helper_events WHERE id = ?`, id).Scan(&got, &waiting))
			require.Equal(t, want, got, "step %d", id)
			require.Zero(t, waiting, "step %d", id)
		}
	}
}

// TestMigration00247_UpDownRoundTrip: both helper tables come with Up, go
// with Down (also with rows in them) and come back.
func TestMigration00247_UpDownRoundTrip(t *testing.T) {
	d := openTestDB(t)
	tables := func() (n int) {
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'chat_turn_helper%'`).Scan(&n))
		return n
	}
	require.Equal(t, 2, tables())
	conv := seedLeaseConversation(t, d)
	_, err := d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, created_at) VALUES (7, ?, 'assistant', 'x', 1);
INSERT INTO chat_turn_helpers (id, message_id, seq, tool_id, started_at) VALUES (3, 7, 0, 'h1', 1);
INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, started_at) VALUES (3, 0, 'k', 'text', 1);`, conv)
	require.NoError(t, err)
	require.NoError(t, gooseDownTo(d.DB, "migrations", 246))
	require.Zero(t, tables())
	require.NoError(t, gooseUp(d.DB, "migrations"))
	require.Equal(t, 2, tables())
}
