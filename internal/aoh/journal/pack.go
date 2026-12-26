package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
	"watchtower/internal/hub/secure"
)

// Format is the batch format version.
const Format = 1

// MaxPackBatches bounds the batches one Pack returns (and so the new seqs it
// packs): the unshipped seqs from `from` on come first, new ones fill the
// rest. What is left waits for the next Pack.
const MaxPackBatches = 16

// logPage is how many journal rows Pack reads at a time.
var logPage = 5000

// maxDeferred bounds the rows one Pack holds deferred (collect), each
// kept as its key and parent keys only (the payload is read again when it
// is placed): about 10x the rows a full Pack (MaxPackBatches records)
// holds at an ordinary row size, a few MB at most. Past it a row that
// would be deferred is left unpacked for a later Pack; a var for tests.
var maxDeferred = 20000

// unresolvedRecheck is how often Pack reads again a row counted as
// 'unresolved_account' that has not changed since: its account may resolve
// without a change of its own (the calendar it names arrives).
var unresolvedRecheck = 15 * time.Minute

// stageHook, when set (tests only), is called at the named stages, to put a
// concurrent writer between a read and the write that follows it.
var stageHook func(stage string)

const (
	stageReadRow      = "read-row"      // Pack, before it reads a source row
	stagePackWrite    = "pack-write"    // Pack, between its read and its write
	stageRecheckWrite = "recheck-write" // Ship, before it withholds rows
	stageLatestLog    = "latest-log"    // Pack, per key whose latest log row it reads
	stageShipMark     = "ship-mark"     // Ship, after its saves, before the mark
)

func stage(name string) {
	if stageHook != nil {
		stageHook(name)
	}
}

// Row is one journalled row as it ships: its current state, read at pack
// time through the table's Columns. Op "delete" carries no Cols.
type Row struct {
	Table   string          `json:"table"`
	Op      string          `json:"op"`
	NKey    json.RawMessage `json:"nkey"`
	Cols    map[string]any  `json:"cols,omitempty"`
	AcctTag string          `json:"acct_tag"`
	Order   int             `json:"order"`
	// Owner names the row's own account where no column of the row does
	// (a Google calendar event: its account is its calendar's, read by
	// the journal trigger; ownerByCalendar). The receiver maps it like any
	// reference, so an event of an account not mapped there waits and one
	// of an account gone there is dropped; Apply writes no column of it.
	Owner *BatchAccount `json:"owner,omitempty"`
}

// Batch is one seq of the writer host's journal (spec §6.3). It ships as one
// record per account tag (Ship), each carrying the header and that tag's
// rows; Tags lists every record of the seq, so the receiver applies the seq
// only once all of them are present.
type Batch struct {
	Format int `json:"format"`
	// Version is the writer's binary version (Writer.Version; spec §5):
	// shown with a format mismatch, never compared. "" from older builds.
	Version    string   `json:"version,omitempty"`
	Epoch      uint64   `json:"epoch"`
	BaselineID string   `json:"baseline_id"`
	Host       string   `json:"host"`
	SeqFrom    uint64   `json:"seq_from"`
	SeqTo      uint64   `json:"seq_to"`
	Tags       []string `json:"tags"`
	Rows       []Row    `json:"rows"`
	// OrigSeq, in a record that replaced an earlier copy (a fence void,
	// TransportSaver.ReplaceRecord), is the relay order of the first save
	// of that record name: the merge order of its rows on every host,
	// whichever copy a host applied (order.go). Zero in any other record.
	OrigSeq uint64 `json:"orig_seq,omitempty"`
	// Accounts is the account directory (BatchAccount): every account the
	// rows reference, by the writer's id, with its account key. Ship
	// fills it per record; Pull merges the records' directories.
	Accounts []BatchAccount `json:"accounts,omitempty"`
	// RecordSeq is, per account tag, the zone's change counter at the save
	// of that tag's record (a replacement's orig_seq: the first save's),
	// and SavedAt the relay time of the earliest
	// save: Pull fills both on receipt (the merge order, order.go, and the
	// resend timer, ResendDue). Pack leaves them empty.
	RecordSeq map[string]uint64 `json:"-"`
	SavedAt   time.Time         `json:"-"`
	// RelayNow is the relay's clock at the Pull that gave the batch (Pull
	// fills it), and ResendAskedAt the relay time at which the caller asked
	// the writer to ship this seq again (RequestResend; zero: not asked).
	// Together they bound how long Apply waits on an orphan, counted from
	// the ask, not the save (orphanSkipDue). The caller keeps the ask's
	// time across restarts with the rest of its wait state (Task 16).
	RelayNow      time.Time `json:"-"`
	ResendAskedAt time.Time `json:"-"`
}

// record is a Batch as one record encodes it: the rows as stored at pack
// time, byte for byte. Its fields are Batch's.
type record struct {
	Format     int               `json:"format"`
	Version    string            `json:"version,omitempty"`
	Epoch      uint64            `json:"epoch"`
	BaselineID string            `json:"baseline_id"`
	Host       string            `json:"host"`
	SeqFrom    uint64            `json:"seq_from"`
	SeqTo      uint64            `json:"seq_to"`
	Tags       []string          `json:"tags"`
	Rows       []json.RawMessage `json:"rows"`
	OrigSeq    uint64            `json:"orig_seq,omitempty"`
	Accounts   []BatchAccount    `json:"accounts,omitempty"`
}

// AccountKeys gives a local account's tag and workspace account key
// (accounts.Keys: peer.AcctTag over the key handback_account_map holds for
// it). ok false: the account has no key yet; its rows wait unpacked (Tag),
// or, for an account a row only references (Key), the record's directory
// leaves it out and the receiver waits on it (WaitUnmappedAccount). Both
// read through q, the caller's transaction or database: Pack reads them in
// its own read snapshot (the pool has one connection, so a read outside it
// would wait on it forever), Ship outside any transaction. err: the map
// could not be read; ErrAccountKeyGone (wrapped): the account has no key
// because it went here (removed, purged or deleted, its map row gone), so
// Pack drops its own rows and ships a reference to it as gone. Key's via
// is the local account the key is mapped to: accountID itself, or another
// live account that holds a removed account's identity now (Pack records
// it as BatchAccount.Via, so a purge of via finds the entry).
type AccountKeys interface {
	Tag(ctx context.Context, q RowQuerier, source string, accountID int64) (tag string, ok bool, err error)
	Key(ctx context.Context, q RowQuerier, source string, accountID int64) (key string, via int64, ok bool, err error)
}

// ErrAccountKeyGone is AccountKeys' answer for an account gone here with
// no key left (see AccountKeys).
var ErrAccountKeyGone = errors.New("aoh journal: the account went here and has no key")

// RowQuerier is a *sql.Tx or *sql.DB.
type RowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Fence is this host's lease (Task 16).
type Fence interface {
	// HeldNow says whether this host holds the lease now (lease.HeldNow).
	HeldNow() bool
	// VoidAfter is the cut-off for void rows once the lease is not held, in
	// this host's own clock (the clock handback_log.created_at is written
	// with): the local time of the last successful lease renewal. A row the
	// always-on host wrote after it may be post-loss (the lease could have
	// run out any time after that renewal), so every unpacked change of its
	// key is void (spec §6.1); the bound is conservative and needs no relay
	// clock, so a skewed relay or host clock never compares across domains.
	// Zero while held or when no renewal is known: nothing is void and the
	// fenced rows wait. Task 16 records the local time.Now() right after each
	// renewal the relay confirmed.
	VoidAfter() time.Time
}

// Writer packs and ships this host's journal (spec §6.3). The host runner
// (Task 16) owns one and calls Pack and Ship in turn, never two at once:
// two concurrent Packs would pack the same rows twice.
type Writer struct {
	DB         *sql.DB
	Host       string
	BaselineID string
	Epoch      uint64
	Role       Role
	Keys       AccountKeys
	Fence      Fence
	// Version is this build's version, written in every record's header
	// next to Format (spec §5). Optional.
	Version string
	// Format is the journal format written in every record's header; 0
	// means this build's Format. Set by the host runner from its config.
	Format int
}

// primaryUnleased are the Journal-class tables the primary writes while it
// does not hold the lease (spec §6.1: meetings, phaseMediaDescribe, Desktop
// target creation and the workbench, the hub's inbox.act). Their rows ship
// whoever holds the lease: the always-on host writes none of them in the
// same time (meetings are OneWay; media descriptions, targets and learned
// rules are the primary's work then), so nothing of the holder's is
// overwritten.
var primaryUnleased = map[string]bool{
	"meeting_recaps":        true,
	"meeting_notes":         true,
	"media_items":           true,
	"target_links":          true,
	"target_status_history": true,
	"inbox_learned_rules":   true,
}

// fenced says whether a lost lease withholds the table's rows on this host:
// the holder's own data (Journal class and the projected watermarks), but for the primary not the tables
// it writes without the lease. JournalOwner and HostScoped rows (the owner's
// edits, the host's own rows) ship whoever holds it.
func fenced(table string, role Role) bool {
	if _, ok := ProjectionFor(table); ok {
		// The holder's watermarks, held back like its rows (AOH-04): a
		// change made without the lease waits for it, and on the always-on
		// host one made after the cut-off is void. The void is sticky
		// (watermark.go, #3122): the key ships nothing more until the
		// host runner, holding the lease again, rewinds its watermarks to
		// what the peer has. The primary's ungated writers
		// (features enable's fast-forward, purge and wipe resets) wait for
		// its lease too.
		return true
	}
	s, ok := Spec(table)
	if !ok || s.Class != Journal {
		return false
	}
	return !(role == RolePrimary && primaryUnleased[table])
}

// group is one (table, key) of a new seq with the log rows behind it.
type group struct {
	table, nkey, tag string
	logID            sql.NullInt64 // account of the key's latest unpacked log row
	logSrc           string
	logOp            string        // that row's op: a "delete" withdraws a row that still exists (withdrawn)
	lastID           int64         // id of that row
	acctID           sql.NullInt64 // account of the row as packed
	acctSrc          string
	ids              []int64
	writtenAt        string
	row              *Row   // nil: the row exists but its Where keeps it back
	raw              []byte // row encoded, Order set
	// dir: every account the row references (rowAccountRefs, its Owner
	// included) with its key, read by tagGroup; a group with an account
	// that has no key yet is not packed.
	dir []BatchAccount
	// parents: "table\x00logged key" of each NOT NULL parent row that has
	// unpacked log rows here (parentsUnpacked); g ships only in or after
	// the seq they ship in (holdOrphans).
	parents []string
	// soft: the same for nullable parent references (llm_calls to
	// automation_runs); g is deferred with such a parent while collect
	// defers it (softParentDeferred), and ships without it otherwise.
	soft []string
}

// newBatch is a seq being packed.
type newBatch struct {
	seq    uint64
	groups []*group
	tags   []string
	rows   int            // encoded bytes of the rows
	dir    []BatchAccount // every group's dir merged: the largest directory a record of b can carry
}

// Pack packs the journal rows not packed yet into new seqs and returns the
// batches to ship next: every packed seq from `from` on (unshipped, or a
// resend the receiver asked for), oldest first, at most MaxPackBatches.
// from is the first seq the receiver has not confirmed: the runner's
// shipped-through + 1, or the receiver's resend_from.
//
// A packed seq is immutable: its rows and Tags are stored
// (handback_batches, handback_batch_rows) and every resend ships exactly
// them, minus rows Ship withholds; a seq never gains a row. Seqs are taken
// from handback_ship_state.reserved_seq, never reused, also when every row
// behind the top seq is gone later.
//
// A new row ships its state now, read through Columns: a row gone ships as
// a delete, a Scrub rule is applied, and a row its Where (or, for a meeting
// recap, db.RecapNotPrivate: MEETPRIV-02) keeps back ships nothing and its
// log rows are dropped.
//
// The account tag comes from the same snapshot as the row: an upsert's
// account is read from the row as packed, by the trigger's own expressions
// (accountExprs), a delete's is the latest log row's. A row moved to another
// account since it was logged ships under the account it has now. What
// waits, left unpacked:
//   - a row whose account cannot be read (UnresolvedSource): counted once in
//     handback_skipped ('unresolved_account') and cleared when it ships; its
//     unresolved log rows are packed with the key once it resolves. A delete
//     of such a row can never resolve: its log rows are dropped and it stays
//     counted;
//   - a row whose account has no key yet (Keys);
//   - with the lease not held, a fenced row (see fenced). On the always-on
//     host a key with any change written after Fence.VoidAfter that has not
//     shipped (unpacked, or packed into a seq not shipped yet) is void as a
//     whole (spec §6.1: the taker treats the last batch saved before the
//     loss as final; Pack ships a row's current state, so the earlier
//     changes of that key carry post-loss content too): its rows in unshipped
//     seqs and all its unshipped log rows are deleted and the key is counted
//     once in handback_skipped ('fenced_void'). Shipped seqs are final. The
//     rest wait for the lease;
//   - a row whose NOT NULL parent (a Remap or foreign-key column) has a
//     change that is not packed into the same or an earlier seq: the
//     parent waits for one of the reasons above, so the child waits with it
//     (holdOrphans), never shipping first.
//
// Read bound: Pack reads every unpacked log row of the tables it may ship
// (an index scan by id, logPage rows at a time) and, once, each key's latest
// unpacked log row (one grouped scan; no per-key index on handback_log, whose
// table version 1 owns). It reads the source row only for a key whose
// latest log row names an account with a key, or no account, or an account
// that cannot be read and was not read in the last unresolvedRecheck with no
// change since. A backlog that waits for its own account's key costs log
// reads only. Not so a row waiting only on an account it references (a
// team pulse naming an account not verified yet, its own account keyed):
// the prefilter sees only the log row's own account, so each Pack reads
// that row and its references' keys again before leaving it unpacked. It
// is bounded by the rows changed while an account waits for Verify, and
// left to Task 16 (remembering the waiting reference per log row). The
// prefilter trusts the latest log row's account: a row moved to
// another account logs a row under the new one; only a calendar moved
// between accounts without an event change keeps an event waiting on the
// old account's key.
//
// A row too large for one record never ships: it is counted in
// handback_skipped ('oversize') and its log rows are dropped.
//
// Failure: the reads run in one read-only transaction and all writes in one
// short write transaction after it, so a crash or a closed host before the
// commit leaves nothing packed and the next Pack starts over; after it, the
// seq is stored and the next Pack returns it again. A log row a purge
// deleted between the two leaves its row out of the seq (the seq may go
// out empty: the receiver applies seqs in order and would wait on a gap).
// Between the read and the write a purge (or another change) can also take
// or move rows: the write stores a group only if every log row it read is
// still unpacked and an upsert's row still has the account it was packed
// under; otherwise the group is left out and its rows wait for the next Pack.
//
// Writers: Pack is the only writer of handback_batches, of new
// handback_batch_rows and of reserved_seq; it sets handback_log.shipped_seq
// on rows not packed yet only. Ship deletes withheld rows of unshipped seqs
// and marks seqs shipped; both delete a void key's rows in unshipped seqs,
// never in shipped ones. Pack and Ship add handback_skipped rows, each only
// when absent ('unresolved_account' per key; 'fenced_void' per key and
// cut-off; 'unresolved_delete_dropped' per key and latest log id); Pack
// alone clears 'unresolved_account'. Prune
// deletes applied seqs and their log rows. A purge (aoh purge steps) deletes
// an account's log, batch and skipped rows; it wins over all of them, which
// only ever write rows still present. An 'unresolved_account' count has no
// account (UnresolvedSource), so no account purge removes it; it carries the
// table and key only, and goes when its key ships.
func (w *Writer) Pack(ctx context.Context, from uint64) ([]Batch, error) {
	held := w.Fence.HeldNow()
	cut := w.voidAfter(held)
	holdBack := []string{} // never JSON null: json_each('null') yields a NULL row
	if !held {
		for t := range Tables {
			if fenced(t, w.Role) {
				holdBack = append(holdBack, t)
			}
		}
		sort.Strings(holdBack)
	}

	rtx, err := w.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("aoh journal: pack: %w", err)
	}
	defer func() { _ = rtx.Rollback() }()
	var reserved int64
	if err := rtx.QueryRowContext(ctx, `SELECT COALESCE((SELECT reserved_seq FROM handback_ship_state WHERE baseline_id = ?), 0)`, w.BaselineID).Scan(&reserved); err != nil {
		return nil, fmt.Errorf("aoh journal: pack: %w", err)
	}
	var pending int
	if err := rtx.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_batches WHERE baseline_id = ? AND seq >= ?`, w.BaselineID, int64(from)).Scan(&pending); err != nil {
		return nil, fmt.Errorf("aoh journal: pack: %w", err)
	}
	p := &packer{w: w, rtx: rtx, next: max(uint64(reserved)+1, from), room: MaxPackBatches - pending}
	if p.room > 0 {
		if err := p.collect(ctx, holdBack); err != nil {
			return nil, err
		}
	}
	if err := rtx.Rollback(); err != nil {
		return nil, fmt.Errorf("aoh journal: pack: %w", err)
	}
	p.holdOrphans()
	stage(stagePackWrite)
	if err := p.write(ctx, holdBack, cut); err != nil {
		return nil, err
	}
	return w.pending(ctx, from)
}

// packer is one Pack's state between its read and its write.
type packer struct {
	w    *Writer
	rtx  *sql.Tx
	next uint64 // seq of the first new batch
	room int    // new batches allowed
	out  []*newBatch
	drop []int64  // log rows of unknown tables
	kept []*group // rows their Where keeps back: their log rows go
	// gone: rows of an own account gone here (ErrAccountKeyGone); their
	// log rows go. Kept as groups, not ids: a later page can still add
	// log rows to a group, and write drops its final list.
	gone []*group
	big  []*group // rows too large for one record
	// unresolved: rows whose account cannot be read; an upsert waits, a
	// delete's log rows go. Both are counted.
	unresolved []*group
	refs       map[string][]parentRef // per table, its parent columns
	placed     map[string]bool        // table and key of each row placed in out
	deferred   []*group               // rows whose parent was not placed when read
	held       map[string]bool        // table and key of each row in deferred
	overflow   bool                   // maxDeferred reached: rows to defer are left
	proj       []*group               // projection rows read, placed last (placeProjections)
	// unres: table and key of each row whose account cannot be read
	// (tagGroup, or counted and not read again: waits); with its children
	// deferred behind it, a key no watermark waits on (placeProjections).
	unres map[string]bool
	// spilled: key and parents of each row deferGroup could not keep
	// (past maxDeferred), for exemptKeys. Not capped: it holds no
	// payload, a few strings per row, and lives for one Pack (the rows
	// a Pack reads are bounded by its log pages).
	spilled []*group
	// exempt: unres as the JSON list of [table, nkey] pairs placeProjections
	// worked from, for the same check at the write (leaveOutProjections).
	exempt string
}

// collect reads the log rows not packed yet, page by page, into new
// batches until they are read or room runs out.
func (p *packer) collect(ctx context.Context, holdBack []string) error {
	hb, err := json.Marshal(holdBack)
	if err != nil {
		return err
	}
	idx := map[string]*group{}
	var last int64
	for {
		fresh, n, next, err := p.readPage(ctx, last, string(hb), idx)
		if err != nil {
			return err
		}
		latest, err := p.latestLogs(ctx, fresh)
		last = next
		if err != nil {
			return err
		}
		for _, g := range fresh {
			wait, err := p.waits(ctx, g, latest[g.table+"\x00"+g.nkey])
			if err != nil {
				return err
			}
			if wait {
				continue
			}
			stage(stageReadRow)
			if err := readRow(ctx, p.rtx, p.w.Host, g); err != nil {
				return err
			}
			if g.row == nil {
				p.kept = append(p.kept, g)
				continue
			}
			if err := p.parentsUnpacked(ctx, g); err != nil {
				return err
			}
			ok, err := p.tagGroup(ctx, g)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if _, proj := ProjectionFor(g.table); proj {
				p.proj = append(p.proj, g) // placed last: placeProjections
				continue
			}
			if p.mustDefer(g) {
				// Deferred until its parent is placed, before it takes
				// room: rows held with their parent never fill the new
				// seqs and stop the scan while later unrelated rows wait.
				p.deferGroup(g)
				continue
			}
			if !p.place(g) {
				// Room is used up: the rows not read or not placed wait,
				// and so does every watermark that may cover them
				// (placeProjections reads the log, not this page); one
				// whose rows are all placed still ships if it fits.
				if err := p.placeDeferred(ctx); err != nil {
					return err
				}
				return p.placeProjections(ctx)
			}
		}
		if n < logPage {
			if err := p.placeDeferred(ctx); err != nil {
				return err
			}
			return p.placeProjections(ctx)
		}
	}
}

// placeProjections places the projection rows read by collect (the
// shipped watermarks, spec §6.3 "Cursors") after every other row of the
// pass, each only when no row logged before it still waits: a watermark
// never reaches the receiver ahead of a row it covers (#3121). It runs at
// the end of the log and when room runs out (a watermark whose rows are
// all placed still ships, if it fits).
//
// Why: readProjection reads a watermark as it stands, which is its value
// at the key's latest unpacked log row (g.lastID: every change of a
// shipped column logs a row, apart from ProjectCursors' merge of the
// peer's own value). The rows that value covers (the inbox items an
// inbox pass made before it moved inbox_last_processed_ts, the messages
// a sync stored before it moved its date) were logged before that row.
// Shipped ahead of them, in an earlier seq or while they wait, the
// watermark makes the receiver take the window as done: if this host
// then stops for good between the two seqs (a host lost, a Pi
// unplugged), those rows never come and the receiver never fetches them
// again. So a projection waits while a row logged before g.lastID is
// unpacked and not placed in this pass (firstCovered): a page not read
// (the scan stopped for room), a row deferred with its parent or past
// maxDeferred, a row whose account has no key yet, a key set aside for a
// snapshot (SetAside; readPage skips it), a row left out by the write
// (storeBatch checks again: leaveOutProjections), a row Ship withheld
// after its Pack (Ship withholds the watermarks it covered with it:
// holdProjections).
//
// Not waited on: another projection (a watermark covers rows, not other
// watermarks), a key whose account cannot be read (UnresolvedSource:
// counted in handback_skipped, it may never ship; waiting on it would
// stop every watermark for good), with every row deferred behind it
// (exemptKeys). Rows dropped by this Pack (unknown tables, kept back by
// Where, of an account gone, too large) never ship and do not hold one
// either.
//
// Limit: the wait is not scoped by account. A row waiting for its
// account's key holds every watermark logged after it, the workspace's
// and every account's, until that key is verified (an account never
// verified again holds them for good). The receiver meanwhile works from
// its older watermarks and sees their windows again (the merge never
// moves a watermark back): work repeated, nothing lost.
//
// Writers of the watermarks: see ProjectionTriggerPrefix. A change
// committed after Pack's read logs a row past g.lastID and ships with a
// later Pack; the receiver's merge keeps the larger value, so the order
// of two projections of one key does not matter.
//
// No write: a crash before Pack's write loses nothing; the write is one
// transaction, so a seq is stored with its projection or without it.
func (p *packer) placeProjections(ctx context.Context) error {
	if len(p.proj) == 0 {
		return nil
	}
	done := append([]int64{}, p.drop...) // never JSON null: NOT IN (NULL) holds for no row
	for _, gs := range [][]*group{p.kept, p.gone, p.big} {
		for _, g := range gs {
			done = append(done, g.ids...)
		}
	}
	for _, b := range p.out {
		for _, g := range b.groups {
			done = append(done, g.ids...)
		}
	}
	p.exempt = p.exemptKeys()
	first, err := firstCovered(ctx, p.rtx, done, p.exempt)
	if err != nil {
		return err
	}
	for _, g := range p.proj {
		if first.Valid && first.Int64 < g.lastID {
			continue
		}
		if !p.place(g) {
			return nil
		}
	}
	return nil
}

// markUnresolved records g's key as one whose account cannot be read.
func (p *packer) markUnresolved(g *group) {
	if p.unres == nil {
		p.unres = map[string]bool{}
	}
	p.unres[g.table+"\x00"+g.nkey] = true
}

// exemptKeys is the JSON list of [table, nkey] pairs no watermark waits
// on: each key whose account cannot be read (unres; all its log rows, an
// earlier one logged under a readable account included) and each row
// deferred behind one of them, transitively (a child of a row that may
// never ship never ships either).
func (p *packer) exemptKeys() string {
	keys := map[string]bool{}
	for k := range p.unres {
		keys[k] = true
	}
	for changed := true; changed; {
		changed = false
		for _, g := range slices.Concat(p.deferred, p.spilled) {
			k := g.table + "\x00" + g.nkey
			if keys[k] {
				continue
			}
			if slices.ContainsFunc(g.parents, func(pk string) bool { return keys[pk] }) {
				keys[k] = true
				changed = true
			}
		}
	}
	pairs := [][2]string{}
	for k := range keys {
		t, n, _ := strings.Cut(k, "\x00")
		pairs = append(pairs, [2]string{t, n})
	}
	b, _ := json.Marshal(pairs) // never null: pairs is not nil
	return string(b)
}

// firstCovered is the id of the first log row still unpacked that a
// watermark waits on (see placeProjections): not a projection's, not in
// done (placed or dropped by this Pack) and not of an exempt key
// (exemptKeys). A row logged with no readable account ('?') whose account
// this Pack read after all (tagGroup) holds like any other: the exemption
// is by key, not by log row. Null: none.
// A projection whose latest log row comes before it ships. One query per
// Pack and per stored seq, not per projection.
func firstCovered(ctx context.Context, q RowQuerier, done []int64, exempt string) (sql.NullInt64, error) {
	var first sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MIN(l.id) FROM handback_log l
		WHERE l.shipped_seq IS NULL
		  AND l.tbl NOT IN (SELECT value FROM json_each(?1))
		  AND l.id NOT IN (SELECT value FROM json_each(?2))
		  AND (l.tbl, l.nkey) NOT IN (SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?3))`,
		projectionTables, mustIDs(done), exempt).Scan(&first); err != nil {
		return sql.NullInt64{}, fmt.Errorf("aoh journal: checking the watermarks: %w", err)
	}
	return first, nil
}

// projectionTables is the JSON list of the projection tables.
var projectionTables = func() string {
	names := make([]string, len(Projections))
	for i, p := range Projections {
		names[i] = p.Table
	}
	b, _ := json.Marshal(names)
	return string(b)
}()

// parentRef is a column of a table naming a parent row: a Remap to a
// journal table (through its id) or a single-column foreign key. Soft: the
// column is nullable (the child stands without the parent).
type parentRef struct {
	col, parent, to string
	soft            bool
	// idExpr, when set, is the SQL parent id over the child row (a
	// reference inside a text column, embeddedParentRefs); else the column.
	idExpr string
}

// parentRefs lists table's parent columns (cached): its Remap columns to a
// journal table (a RemapIf one only on the rows its condition holds) and
// its single-column foreign keys to one, nullable ones marked soft.
func (p *packer) parentRefs(ctx context.Context, table string) ([]parentRef, error) {
	if refs, ok := p.refs[table]; ok {
		return refs, nil
	}
	spec := Tables[table]
	rows, err := p.rtx.QueryContext(ctx, `SELECT f."from", f."table", COALESCE(f."to", 'id'), NOT (c."notnull" = 1 OR c.pk > 0) FROM pragma_foreign_key_list(?1) f
		JOIN pragma_table_info(?1) c ON c.name = f."from"
		WHERE (SELECT COUNT(*) FROM pragma_foreign_key_list(?1) g WHERE g.id = f.id) = 1`, table)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: reading %s foreign keys: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	var refs []parentRef
	seen := map[string]bool{}
	for rows.Next() {
		var r parentRef
		if err := rows.Scan(&r.col, &r.parent, &r.to, &r.soft); err != nil {
			return nil, fmt.Errorf("aoh journal: reading %s foreign keys: %w", table, err)
		}
		if _, ok := Tables[r.parent]; ok && slices.Contains(spec.Columns, r.col) {
			refs, seen[r.col] = append(refs, r), true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh journal: reading %s foreign keys: %w", table, err)
	}
	nn := notNullCols{}
	m, err := nn.of(ctx, p.rtx, table)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: %w", err)
	}
	for _, c := range spec.Columns {
		parent, ok := remapParent(spec, c)
		if !ok || seen[c] {
			continue
		}
		r := parentRef{col: c, parent: parent, to: "id", soft: !m[c]}
		if cond, ok := spec.RemapIf[c]; ok {
			// A conditional reference (RemapIf) names its parent only on
			// the rows whose condition column holds the value, as readRow
			// and the receiver's refApplies read it: a dispatched reaction
			// command's action, a task day-plan item's target.
			t := quoteIdent(table)
			r.idExpr = fmt.Sprintf("(CASE WHEN %[1]s.%[2]s = %[3]s THEN %[1]s.%[4]s END)", t, quoteIdent(cond[0]), sqlString(cond[1]), quoteIdent(c))
		}
		refs = append(refs, r)
	}
	refs = append(refs, embeddedParentRefs(spec, table)...)
	if p.refs == nil {
		p.refs = map[string][]parentRef{}
	}
	p.refs[table] = refs
	return refs, nil
}

// parentsUnpacked fills g.parents (g.soft): the logged key of each NOT
// NULL (nullable) parent of g's upsert that has unpacked log rows on this
// host (its change is not in a seq yet). A parent kept back by its Where
// (keptLocalRef) is left out: it never ships, the receiver keeps its own
// link.
func (p *packer) parentsUnpacked(ctx context.Context, g *group) error {
	if g.row.Op != "upsert" {
		return nil
	}
	refs, err := p.parentRefs(ctx, g.table)
	if err != nil {
		return err
	}
	var exprs []string
	var used []parentRef
	for _, r := range refs {
		v := g.row.Cols[r.col]
		if v == nil {
			continue
		}
		if raw, ok := v.(json.RawMessage); ok && isKeptLocal(raw) {
			continue
		}
		key := nkeyExpr(Tables[r.parent], "q__")
		id := r.idExpr
		if id == "" {
			id = quoteIdent(g.table) + "." + quoteIdent(r.col)
		}
		exprs = append(exprs, fmt.Sprintf(`(SELECT %[1]s FROM %[2]s AS q__ WHERE q__.%[3]s = %[4]s
			AND EXISTS (SELECT 1 FROM handback_log l WHERE l.tbl = %[5]s AND l.nkey = %[1]s AND l.shipped_seq IS NULL))`,
			key, quoteIdent(r.parent), quoteIdent(r.to), id, sqlString(r.parent)))
		used = append(used, r)
	}
	if len(exprs) == 0 {
		return nil
	}
	// Every name comes from Tables or the schema, never from data; the key is bound.
	q := fmt.Sprintf("SELECT %s FROM %s WHERE %s LIMIT 1", strings.Join(exprs, ", "), quoteIdent(g.table), keyMatch(Tables[g.table])) //nolint:gosec // G201: names from Tables only
	keys := make([]sql.NullString, len(exprs))
	dest := make([]any, len(exprs))
	for i := range keys {
		dest[i] = &keys[i]
	}
	switch err := p.rtx.QueryRowContext(ctx, q, g.nkey).Scan(dest...); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("aoh journal: reading a %s row's parents: %w", g.table, err)
	}
	for i, k := range keys {
		switch {
		case !k.Valid:
		case used[i].soft:
			g.soft = append(g.soft, used[i].parent+"\x00"+k.String)
		default:
			g.parents = append(g.parents, used[i].parent+"\x00"+k.String)
		}
	}
	return nil
}

// holdOrphans takes out of the new batches every row whose NOT NULL parent
// has a change not packed into the same or an earlier seq (the parent
// waits: an account with no key, the fence, or room ran out), and so on
// down to grandchildren: a child never ships before its parent, which the
// receiver would have to wait for or skip (orphanSkipDue). A row taken out
// stays unpacked and is packed with or after its parent by a later Pack.
// collect already defers such a row before it takes room (parentNotPlaced,
// placeDeferred), so this pass is the backstop, not the scan's limit.
// No write: a crash before the write transaction loses nothing.
// Limit: a parent a purge takes between the read and the write is left
// out by storeBatch after this check; its child then ships, and the
// receiver drops it with the purged parent's own rows or skips it as an
// orphan.
func (p *packer) holdOrphans() {
	placed := map[string]uint64{}
	for _, b := range p.out {
		for _, g := range b.groups {
			placed[g.table+"\x00"+g.nkey] = b.seq
		}
	}
	for changed := true; changed; {
		changed = false
		for _, b := range p.out {
			kept := b.groups[:0:0]
			for _, g := range b.groups {
				if p.waitsOnParent(g, b.seq, placed) {
					delete(placed, g.table+"\x00"+g.nkey)
					changed = true
					continue
				}
				kept = append(kept, g)
			}
			if len(kept) == len(b.groups) {
				continue
			}
			b.groups, b.tags, b.rows, b.dir = nil, nil, 0, nil
			for _, g := range kept {
				p.add(b, g)
			}
		}
	}
	// A new seq left empty at the end is not reserved; one in the middle
	// stays, empty, as the seqs after it are numbered already.
	for len(p.out) > 0 && len(p.out[len(p.out)-1].groups) == 0 {
		p.out = p.out[:len(p.out)-1]
	}
}

// parentNotPlaced reports whether a NOT NULL parent of g with an unpacked
// change is not placed in this Pack's new seqs yet (it waits on its
// account or the fence, is too big, or comes later in the log). Every row
// placed before g sits in g's seq or an earlier one, so a placed parent
// never ships after it.
func (p *packer) parentNotPlaced(g *group) bool {
	for _, k := range g.parents {
		if !p.placed[k] {
			return true
		}
	}
	return false
}

// mustDefer reports whether collect defers g: a NOT NULL parent is not
// placed (parentNotPlaced), or a nullable parent is deferred in this Pack
// (an llm_calls row of a run waiting for its automation), so g lands in
// the parent's seq or later and never reaches the receiver before it,
// where it would lose the reference. A nullable parent not deferred (not
// changed, placed, or waiting outside this Pack) does not hold g; so a
// nullable child read before a parent that is placed later in the same
// Pack (the parent's log row comes after the child's but it is not
// deferred) can still land in an earlier seq, and the receiver NULLs the
// reference. Re-linking such a reference across seqs is left to Task 17.
// Past
// maxDeferred (p.overflow) a row left unpacked is not in held, so any
// nullable parent with unpacked changes not placed here holds g.
func (p *packer) mustDefer(g *group) bool {
	if p.parentNotPlaced(g) {
		return true
	}
	for _, k := range g.soft {
		if p.held[k] || (p.overflow && !p.placed[k]) {
			return true
		}
	}
	return false
}

// reload reads again the payload of a deferred group (collect dropped it)
// under the same read transaction, so it is the row read before; its tag,
// its directory and its Owner (set again here, as tagGroup did) stay. A
// row gone from that snapshot cannot happen; it is an error.
func (p *packer) reload(ctx context.Context, g *group) error {
	if err := readRow(ctx, p.rtx, p.w.Host, g); err != nil {
		return err
	}
	if g.row == nil {
		return fmt.Errorf("aoh journal: a deferred %s row is gone from the read snapshot", g.table)
	}
	g.row.AcctTag = g.tag
	if g.tag != peer.NoAccountTag && ownerByCalendar(g.table) && g.acctID.Valid {
		g.row.Owner = &BatchAccount{Source: g.acctSrc, ID: g.acctID.Int64}
	}
	raw, err := encodeJSON(g.row)
	if err != nil {
		return fmt.Errorf("aoh journal: encoding a %s row: %w", g.table, err)
	}
	g.raw = raw
	return nil
}

// deferGroup defers g. Only its key, tag and parent keys stay in memory,
// held or not (collect's key index keeps every group alive): the payload
// is read again when it is placed (reload). Past maxDeferred the row is
// left unpacked instead and the scan goes on: stopping it would never
// reach a parent logged after its children (each Pack reads the log from
// its start); the next Pack, with that parent packed, ships the row.
func (p *packer) deferGroup(g *group) {
	g.row, g.raw = nil, nil
	if len(p.deferred) >= maxDeferred {
		p.overflow = true
		// Its key and parents only, for exemptKeys: a child of a row whose
		// account cannot be read must not hold the watermarks when it did
		// not fit among the deferred either.
		p.spilled = append(p.spilled, &group{table: g.table, nkey: g.nkey, parents: g.parents})
		return
	}
	p.deferred = append(p.deferred, g)
	p.hold(g, true)
}

// hold records whether g is in p.deferred.
func (p *packer) hold(g *group, on bool) {
	if p.held == nil {
		p.held = map[string]bool{}
	}
	if on {
		p.held[g.table+"\x00"+g.nkey] = true
	} else {
		delete(p.held, g.table+"\x00"+g.nkey)
	}
}

// placeDeferred places the deferred rows whose parents got placed since
// (a parent logged after its child), in rounds down to grandchildren,
// until none is left that can go or room runs out. The rest stay unpacked
// and a later Pack ships them with or after their parent. No write: a
// crash loses nothing.
func (p *packer) placeDeferred(ctx context.Context) error {
	for progress := true; progress && len(p.deferred) > 0; {
		progress = false
		rest := p.deferred[:0:0]
		for _, g := range p.deferred {
			if p.mustDefer(g) {
				rest = append(rest, g)
				continue
			}
			if err := p.reload(ctx, g); err != nil {
				return err
			}
			if !p.place(g) {
				return nil
			}
			p.hold(g, false)
			progress = true
		}
		p.deferred = rest
	}
	return nil
}

func (p *packer) waitsOnParent(g *group, seq uint64, placed map[string]uint64) bool {
	for _, k := range g.parents {
		if s, ok := placed[k]; !ok || s > seq {
			return true
		}
	}
	return false
}

// readPage reads one page of unpacked log rows after id last into idx,
// returning the groups it opened, the rows read and the last id.
func (p *packer) readPage(ctx context.Context, last int64, hb string, idx map[string]*group) ([]*group, int, int64, error) {
	rows, err := p.rtx.QueryContext(ctx, `
		SELECT l.id, l.tbl, l.nkey, l.created_at FROM handback_log l
		WHERE l.shipped_seq IS NULL AND l.id > ?1 AND l.tbl NOT IN (SELECT value FROM json_each(?2))
		  AND NOT `+setAsideKey+` AND NOT `+voidedWatermarkKey+`
		ORDER BY l.id LIMIT ?3`, last, hb, logPage)
	if err != nil {
		return nil, 0, last, fmt.Errorf("aoh journal: reading the log: %w", err)
	}
	defer rows.Close()
	var fresh []*group
	n := 0
	for rows.Next() {
		n++
		var (
			id                 int64
			tbl, nkey, created string
		)
		if err := rows.Scan(&id, &tbl, &nkey, &created); err != nil {
			return nil, 0, last, fmt.Errorf("aoh journal: reading the log: %w", err)
		}
		last = id
		if _, proj := ProjectionFor(tbl); !proj { // a projection row: SeedLog's or a projection trigger's
			if s, ok := Spec(tbl); !ok || (s.Class != Journal && s.Class != JournalOwner && s.Class != HostScoped) {
				p.drop = append(p.drop, id)
				continue
			}
		}
		k := tbl + "\x00" + nkey
		if g := idx[k]; g != nil {
			g.ids = append(g.ids, id)
			g.writtenAt = max(g.writtenAt, created)
			continue
		}
		g := &group{table: tbl, nkey: nkey, ids: []int64{id}, writtenAt: created}
		idx[k] = g
		fresh = append(fresh, g)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, last, fmt.Errorf("aoh journal: reading the log: %w", err)
	}
	return fresh, n, last, nil
}

// pendingSeqs lists the stored seqs from `from` on, at most MaxPackBatches.
func (w *Writer) pendingSeqs(ctx context.Context, from uint64) ([]uint64, error) {
	rows, err := w.DB.QueryContext(ctx, `SELECT seq FROM handback_batches WHERE baseline_id = ? AND seq >= ? ORDER BY seq LIMIT ?`,
		w.BaselineID, int64(from), MaxPackBatches)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: pack: %w", err)
	}
	defer rows.Close()
	var seqs []uint64
	for rows.Next() {
		var s int64
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("aoh journal: pack: %w", err)
		}
		seqs = append(seqs, uint64(s))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh journal: pack: %w", err)
	}
	return seqs, nil
}

// logRow is a key's latest unpacked log row.
type logRow struct {
	id   int64
	acct sql.NullInt64
	src  string
	op   string
}

// latestLogQuery finds, for each [table, nkey] pair of ?1, the key's latest
// unpacked log row: a correlated MAX per key over idx_handback_log_key
// (tbl, nkey, id), so its cost is the keys times a seek, never a scan of the
// log (TestAOHLatestLogQueryUsesKeyIndex).
const latestLogQuery = `SELECT l.tbl, l.nkey, l.id, l.account_id, l.account_source, l.op
	FROM json_each(?1) k JOIN handback_log l ON l.id = (SELECT MAX(h.id) FROM handback_log h
		WHERE h.tbl = json_extract(k.value, '$[0]') AND h.nkey = json_extract(k.value, '$[1]') AND h.shipped_seq IS NULL)`

// latestLogs reads, in the read snapshot, the latest unpacked log row of
// each key the page opened (a key's rows may span pages, and its account is
// its latest row's): one batched query per page read, for that page's keys
// only, so a Pack whose room fills looks up nothing further.
func (p *packer) latestLogs(ctx context.Context, fresh []*group) (map[string]logRow, error) {
	if len(fresh) == 0 {
		return nil, nil
	}
	keys := make([][2]string, len(fresh))
	for i, g := range fresh {
		keys[i] = [2]string{g.table, g.nkey}
	}
	kj, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := p.rtx.QueryContext(ctx, latestLogQuery, string(kj))
	if err != nil {
		return nil, fmt.Errorf("aoh journal: reading the log: %w", err)
	}
	defer rows.Close()
	out := make(map[string]logRow, len(fresh))
	for rows.Next() {
		var (
			tbl, nkey string
			r         logRow
		)
		if err := rows.Scan(&tbl, &nkey, &r.id, &r.acct, &r.src, &r.op); err != nil {
			return nil, fmt.Errorf("aoh journal: reading the log: %w", err)
		}
		stage(stageLatestLog)
		out[tbl+"\x00"+nkey] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh journal: reading the log: %w", err)
	}
	return out, nil
}

// waits takes g's account from its latest unpacked log row (it may be on a
// later page) and says whether g waits without its source row being read:
// that row names an account with no key, or an account that cannot be read
// and was counted with no change and within unresolvedRecheck (see Pack's
// read bound).
func (p *packer) waits(ctx context.Context, g *group, l logRow) (bool, error) {
	g.lastID, g.logID, g.logSrc, g.logOp = l.id, l.acct, l.src, l.op
	switch {
	case g.logSrc == UnresolvedSource:
		var counted bool
		if err := p.rtx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM handback_skipped
			WHERE reason = 'unresolved_account' AND tbl = ? AND nkey = ? AND log_id >= ?
			  AND checked_at > strftime('%Y-%m-%dT%H:%M:%fZ', 'now', ?))`,
			g.table, g.nkey, g.lastID, fmt.Sprintf("-%d seconds", int(unresolvedRecheck.Seconds()))).Scan(&counted); err != nil {
			return false, fmt.Errorf("aoh journal: reading the log: %w", err)
		}
		if counted {
			p.markUnresolved(g)
		}
		return counted, nil
	case g.logID.Valid && g.logSrc != "":
		_, ok, err := p.w.Keys.Tag(ctx, p.rtx, g.logSrc, g.logID.Int64)
		if errors.Is(err, ErrAccountKeyGone) {
			return false, nil // tagGroup drops it
		}
		if err != nil {
			return false, fmt.Errorf("aoh journal: reading account keys: %w", err)
		}
		return !ok, nil
	}
	return false, nil
}

// tagGroup sets g's account and tag from the row as read (a delete: the
// latest log row's), its Owner and directory, and encodes it; false: g
// waits or never resolves, and is left out of this Pack. g waits while
// its own account or any account it references has no key here (not
// verified yet): records are keep-first, so a record must never go out
// with a directory missing a key (Ship refuses one). The keys are read
// through Pack's read transaction; a Verify committed after it is seen by
// the next Pack, which packs g then. An own account gone here with no key
// (ErrAccountKeyGone) drops g's log rows with a note: the receiver would
// drop the row anyway, and no key can tag it. A referenced account gone
// so goes into the directory marked Gone, with no key; the receiver
// treats it as gone (translateAccounts).
func (p *packer) tagGroup(ctx context.Context, g *group) (bool, error) {
	if g.row.Op == "delete" {
		g.acctID, g.acctSrc = g.logID, g.logSrc
	}
	if g.acctSrc == UnresolvedSource {
		p.unresolved = append(p.unresolved, g)
		p.markUnresolved(g)
		return false, nil
	}
	g.tag = peer.NoAccountTag
	if g.acctID.Valid && g.acctSrc != "" {
		t, ok, err := p.w.Keys.Tag(ctx, p.rtx, g.acctSrc, g.acctID.Int64)
		if errors.Is(err, ErrAccountKeyGone) {
			log.Printf("aoh journal: a %s row of %s account %d, gone here, is dropped from the log", g.table, g.acctSrc, g.acctID.Int64)
			p.gone = append(p.gone, g)
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("aoh journal: reading account keys: %w", err)
		}
		if !ok {
			return false, nil
		}
		g.tag = t
		if ownerByCalendar(g.table) {
			g.row.Owner = &BatchAccount{Source: g.acctSrc, ID: g.acctID.Int64}
		}
	}
	g.row.AcctTag = g.tag
	refs, err := rowAccountRefs(*g.row)
	if err != nil {
		return false, fmt.Errorf("aoh journal: a %s row's accounts: %w", g.table, err)
	}
	for i, a := range refs {
		k, via, ok, err := p.w.Keys.Key(ctx, p.rtx, a.Source, a.ID)
		if errors.Is(err, ErrAccountKeyGone) {
			refs[i].Gone = true
			continue
		}
		if err != nil {
			return false, fmt.Errorf("aoh journal: reading account keys: %w", err)
		}
		if !ok {
			return false, nil
		}
		refs[i].Key = k
		if via != a.ID {
			refs[i].Via = via
		}
	}
	g.dir = refs
	raw, err := encodeJSON(g.row)
	if err != nil {
		return false, fmt.Errorf("aoh journal: encoding a %s row: %w", g.table, err)
	}
	g.raw = raw
	return true, nil
}

// ownerByCalendar says whether table's own account comes from its row's
// calendar (AccountRef rule "@calendar_account"), which no column names.
func ownerByCalendar(table string) bool {
	spec, ok := Spec(table)
	return ok && spec.Account != nil && spec.Account.Rules["calendar_id"] == "@calendar_account"
}

// place puts g into the current new batch, or a new one when it does not
// fit; false once room is used up (g and the rest wait).
func (p *packer) place(g *group) bool {
	if len(p.out) > 0 {
		if b := p.out[len(p.out)-1]; p.fits(b, g) {
			p.add(b, g)
			return true
		}
	}
	b := &newBatch{seq: p.next + uint64(len(p.out))}
	if p.size(b, g, false) > maxRecordBytes {
		p.big = append(p.big, g) // too large even unpadded: never ships
		return true
	}
	// A lone g that seals unpadded but not padded (dirBudget) takes a seq
	// alone: fits() refuses any group beside it. storeBatch leaves it
	// waiting if the write's recheck grows it past the limit.
	if len(p.out) == p.room {
		return false
	}
	p.out = append(p.out, b)
	p.add(b, g)
	return true
}

func (p *packer) add(b *newBatch, g *group) {
	if p.placed == nil {
		p.placed = map[string]bool{}
	}
	p.placed[g.table+"\x00"+g.nkey] = true
	g.row.Order = len(b.groups)
	g.raw, _ = encodeJSON(g.row) // fits encoded it already
	b.groups = append(b.groups, g)
	b.rows += len(g.raw)
	b.dir = mergeAccounts(b.dir, g.dir)
	if !slices.Contains(b.tags, g.tag) {
		b.tags = append(b.tags, g.tag)
		sort.Strings(b.tags)
	}
}

// fits says whether b with g added still seals, whichever of b's records:
// the header (every record carries all tags) plus all rows of b plus the
// directory of all their accounts (a record's directory names a subset)
// bounds each record, and the sealed record must stay within
// secure.MaxEnvelopeBytes.
func (p *packer) fits(b *newBatch, g *group) bool {
	return p.size(b, g, true) <= maxRecordBytes
}

// size is the largest record b with g added can make: with the directory
// padded for the write's recheck (budget, dirBudget) or exact. An encoding
// error counts as too large.
func (p *packer) size(b *newBatch, g *group, budget bool) int {
	r := *g.row
	r.Order = len(b.groups)
	raw, err := encodeJSON(r)
	if err != nil {
		return math.MaxInt
	}
	tags := b.tags
	if !slices.Contains(tags, g.tag) {
		tags = append(slices.Clone(tags), g.tag)
		sort.Strings(tags)
	}
	n := recordLen(p.w.header(b.seq, tags), b.rows+len(raw), len(b.groups)+1)
	dir := mergeAccounts(b.dir, g.dir)
	if budget {
		dir = dirBudget(dir)
	} else {
		dir = purgeFloor(dir)
	}
	dl, err := dirLen(dir)
	if err != nil {
		return math.MaxInt
	}
	return n + dl
}

// purgeFloor is dir with every keyed entry in the longer of its keyed form
// and the gone form the PURGE-02 directory step may rewrite it to after
// Pack commits (`"key":"","gone":true` is longer than a short key; the
// purge never adds a via). A lone row admitted on this exact size (place,
// storeBatch) so still seals after any purge; dirBudget pads beyond it.
func purgeFloor(dir []BatchAccount) []BatchAccount {
	out := slices.Clone(dir)
	for i, a := range out {
		if a.Gone {
			continue
		}
		gone := BatchAccount{Source: a.Source, ID: a.ID, Gone: true}
		ke, err1 := encodeJSON(a)
		ge, err2 := encodeJSON(gone)
		if err1 == nil && err2 == nil && len(ge) > len(ke) {
			out[i] = gone
		}
	}
	return out
}

// dirBudget is dir with every keyed entry at the largest Pack's write
// recheck (recheckDirectory) can rewrite it to: keyed via the widest id.
// The other rewrite, gone, is never larger: `"key":"","gone":true` adds
// 12 bytes against the 27 of `,"via":-9223372036854775808` (an entry that
// already has a via loses it). A record fits() admits so still seals
// whatever the recheck stores.
func dirBudget(dir []BatchAccount) []BatchAccount {
	out := slices.Clone(dir)
	for i := range out {
		if !out[i].Gone {
			out[i].Via = math.MinInt64
		}
	}
	return out
}

// write stores the new batches and drops what never ships, in one write
// transaction. Only log rows still unpacked are touched: a purge since the
// read wins.
func (p *packer) write(ctx context.Context, holdBack []string, cut string) error {
	tx, err := p.w.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	drop := slices.Clone(p.drop)
	for _, g := range p.kept {
		drop = append(drop, g.ids...)
	}
	for _, g := range p.gone {
		drop = append(drop, g.ids...)
	}
	if err := execIDs(ctx, tx, `DELETE FROM handback_log WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?))`, drop); err != nil {
		return err
	}
	for _, g := range p.big {
		res, err := tx.ExecContext(ctx, `INSERT INTO handback_skipped (tbl, nkey, reason, bytes, account_id, account_source)
			SELECT ?, ?, 'oversize', ?, ?, ? WHERE EXISTS (SELECT 1 FROM handback_log WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?)))`,
			g.table, g.nkey, len(g.raw), g.acctID, g.acctSrc, mustIDs(g.ids))
		if err != nil {
			return fmt.Errorf("aoh journal: pack: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			log.Printf("aoh journal: a %s row of %d bytes is too large for one record and never ships (handback_skipped)", g.table, len(g.raw))
		}
		if err := execIDs(ctx, tx, `DELETE FROM handback_log WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?))`, g.ids); err != nil {
			return err
		}
	}
	for _, g := range p.unresolved {
		if err := countUnresolved(ctx, tx, g); err != nil {
			return err
		}
	}
	if cut != "" {
		if err := voidKeys(ctx, tx, p.w.BaselineID, holdBack, cut); err != nil {
			return err
		}
	}
	top := p.next - 1
	left := map[string]bool{} // groups of this write left out, for their children in later seqs
	for _, b := range p.out {
		if err := p.w.storeBatch(ctx, tx, b, left, p.exempt); err != nil {
			return err
		}
		top = b.seq
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_ship_state (baseline_id, reserved_seq) VALUES (?1, ?2)
		ON CONFLICT (baseline_id) DO UPDATE SET reserved_seq = MAX(reserved_seq, ?2)`, p.w.BaselineID, int64(top)); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	if len(drop) > 0 {
		log.Printf("aoh journal: dropped %d log rows of unknown tables or of rows their filter keeps back", len(drop))
	}
	return nil
}

// storeBatch writes b and pins its log rows to it. A group the database
// changed under since the read is left out and its rows stay unpacked for
// the next Pack: one of its log rows is gone or packed (a purge of one of the
// accounts the key was logged under), or an upsert's row no longer has the
// account it was packed under (moved, its account mapping purged, or the row
// gone), or an account it references answers no key or another key now
// (recheckDirectory), or a NOT NULL parent it waits on was left out so in
// this write (left, across the write's seqs: leaveOutChildren). The seq is
// stored even empty, so seqs stay contiguous. The stored groups' account directory (their keys as Pack's
// snapshot read them, each read again in this transaction) is stored with
// the seq (handback_batch_directory) for Ship, which never reads a key again
// (directory).
func (w *Writer) storeBatch(ctx context.Context, tx *sql.Tx, b *newBatch, left map[string]bool, exempt string) error {
	var keep []*group
	for _, g := range b.groups {
		ok, err := w.unchanged(ctx, tx, g)
		if err != nil {
			return err
		}
		if ok {
			keep = append(keep, g)
		} else {
			left[g.table+"\x00"+g.nkey] = true
		}
	}
	now, err := w.recheckDirectory(ctx, tx, keep)
	if err != nil {
		return err
	}
	dirs := map[*group][]BatchAccount{}
	var packed []*group
	for _, g := range keep {
		gdir, ok := now.apply(g.dir)
		if !ok {
			left[g.table+"\x00"+g.nkey] = true
			continue
		}
		dirs[g] = gdir
		packed = append(packed, g)
	}
	packed = leaveOutChildren(packed, left)
	packed, err = leaveOutProjections(ctx, tx, packed, left, exempt)
	if err != nil {
		return err
	}
	var tags []string
	var dir []BatchAccount
	rows := 0
	for _, g := range packed {
		dir = mergeAccounts(dir, dirs[g])
		rows += len(g.raw)
		if !slices.Contains(tags, g.tag) {
			tags = append(tags, g.tag)
		}
	}
	sort.Strings(tags)
	if len(packed) > 0 {
		// A lone group packed on its exact size (place) that the recheck
		// grew past the limit waits rather than pin a seq Ship cannot seal;
		// a seq of several groups is budgeted (dirBudget) and never grows so.
		dl, err := dirLen(purgeFloor(dir))
		if err != nil {
			return err
		}
		if recordLen(w.header(b.seq, tags), rows, len(packed))+dl > maxRecordBytes {
			log.Printf("aoh journal: seq %d: its rows outgrew a record at Pack's write (an account entry rewritten); they wait for the next Pack", b.seq)
			for _, g := range packed {
				left[g.table+"\x00"+g.nkey] = true
			}
			packed, tags, dir = nil, nil, nil
		}
	}
	for _, g := range packed {
		if _, err := tx.ExecContext(ctx, `UPDATE handback_log SET shipped_seq = ?, baseline_id = ?
			WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?))`, int64(b.seq), w.BaselineID, mustIDs(g.ids)); err != nil {
			return fmt.Errorf("aoh journal: pack: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM handback_skipped WHERE reason = 'unresolved_account' AND tbl = ? AND nkey = ?`, g.table, g.nkey); err != nil {
			return fmt.Errorf("aoh journal: pack: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO handback_batch_rows
			(baseline_id, seq, ord, tbl, nkey, acct_tag, account_id, account_source, fenced, written_at, log_ids, row)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			w.BaselineID, int64(b.seq), g.row.Order, g.table, g.nkey, g.tag, g.acctID, g.acctSrc,
			fenced(g.table, w.Role), g.writtenAt, mustIDs(g.ids), string(g.raw)); err != nil {
			return fmt.Errorf("aoh journal: pack: %w", err)
		}
	}
	if len(tags) == 0 {
		tags = []string{peer.NoAccountTag}
	}
	tj, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_batches (baseline_id, seq, epoch, host, tags) VALUES (?, ?, ?, ?, ?)`,
		w.BaselineID, int64(b.seq), int64(w.Epoch), w.Host, string(tj)); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	if len(dir) > 0 {
		dj, err := encodeJSON(dir)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO handback_batch_directory (baseline_id, seq, accounts) VALUES (?, ?, ?)`,
			w.BaselineID, int64(b.seq), string(dj)); err != nil {
			return fmt.Errorf("aoh journal: pack: %w", err)
		}
	}
	return nil
}

// leaveOutChildren is groups without every group whose NOT NULL parent
// (g.parents) is in left, transitively; each group so left out joins left.
// A parent packed in an earlier seq is never in left, so its children stay.
// Without it a child would ship while its parent, left out at the write
// (unchanged, recheckDirectory), waits for the next Pack.
func leaveOutChildren(groups []*group, left map[string]bool) []*group {
	for changed := true; changed; {
		changed = false
		var out []*group
		for _, g := range groups {
			if slices.ContainsFunc(g.parents, func(k string) bool { return left[k] }) {
				left[g.table+"\x00"+g.nkey] = true
				changed = true
				continue
			}
			out = append(out, g)
		}
		groups = out
	}
	return groups
}

// leaveOutProjections is groups without each projection that a row logged
// before it would now outrun (placeProjections, #3121): read in the write
// transaction, after the earlier seqs of this write pinned their rows, so
// a row Pack placed but this write left out (unchanged,
// recheckDirectory, leaveOutChildren) or that holdOrphans took out holds
// the watermark back too. Each projection left out joins left and waits
// for the next Pack.
func leaveOutProjections(ctx context.Context, tx *sql.Tx, groups []*group, left map[string]bool, exempt string) ([]*group, error) {
	if !slices.ContainsFunc(groups, func(g *group) bool { _, proj := ProjectionFor(g.table); return proj }) {
		return groups, nil
	}
	here := []int64{}
	for _, g := range groups {
		here = append(here, g.ids...)
	}
	if exempt == "" {
		exempt = "[]"
	}
	first, err := firstCovered(ctx, tx, here, exempt)
	if err != nil {
		return nil, err
	}
	out := groups[:0:0]
	for _, g := range groups {
		if _, proj := ProjectionFor(g.table); proj && first.Valid && first.Int64 < g.lastID {
			left[g.table+"\x00"+g.nkey] = true
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

// acctRef names one directory entry: an account of a source.
type acctRef struct {
	source string
	id     int64
}

// rechecked is recheckDirectory's answer per keyed entry: the entry to
// store, or wait (the groups referencing it are left out of the seq).
type rechecked map[acctRef]recheck

type recheck struct {
	entry BatchAccount
	wait  bool
}

// apply rewrites a group's directory by the recheck; false: the group
// references an entry that waits, and is left out of the seq.
func (r rechecked) apply(dir []BatchAccount) ([]BatchAccount, bool) {
	out := make([]BatchAccount, len(dir))
	for i, a := range dir {
		out[i] = a
		if a.Gone {
			continue
		}
		c, ok := r[acctRef{a.Source, a.ID}]
		if !ok {
			continue
		}
		if c.wait {
			return nil, false
		}
		out[i] = c.entry
	}
	return out, true
}

// recheckDirectory reads every keyed entry of the groups' directories again
// inside Pack's write transaction, against what Pack's read snapshot saw:
//   - the account is gone here (ErrAccountKeyGone: a purge or removal
//     committed between the read and this transaction, its key held by no
//     live row): the entry is stored gone, with no key, so a packed seq
//     never keeps the identity of an account purged before the seq was
//     stored; the receiver removes the reference by the gone rules;
//   - the same key, now backed by another live row (the account removed
//     and signed in again as the same identity): the entry keeps its key
//     and records the new backing row (Via);
//   - no key, or another key (a Verify moved the key, or the row was
//     re-signed in as another identity): the entry is not stored at all;
//     the groups referencing it are left out and wait for the next Pack,
//     which reads the new answer (as tagGroup and unchanged leave a group
//     waiting).
//
// Writers of the keys: accounts.Verify, the account removal and the purge
// commit their own transactions; Pack's write transaction is BEGIN
// IMMEDIATE, so whichever commits first wins and this read sees it. A purge
// committed after this transaction rewrites the stored entry itself (the
// PURGE-02 step "aoh account directories"). The rows of an own account so
// changed were already left out (unchanged). Failure: a read error aborts
// the write transaction; nothing is stored.
func (w *Writer) recheckDirectory(ctx context.Context, tx *sql.Tx, groups []*group) (rechecked, error) {
	out := rechecked{}
	for _, g := range groups {
		for _, a := range g.dir {
			ref := acctRef{a.Source, a.ID}
			if _, seen := out[ref]; seen || a.Gone {
				continue
			}
			k, via, ok, err := w.Keys.Key(ctx, tx, a.Source, a.ID)
			switch {
			case errors.Is(err, ErrAccountKeyGone):
				out[ref] = recheck{entry: BatchAccount{Source: a.Source, ID: a.ID, Gone: true}}
				continue
			case err != nil:
				return nil, fmt.Errorf("aoh journal: pack: reading account keys: %w", err)
			}
			if !ok || k != a.Key {
				out[ref] = recheck{wait: true}
				continue
			}
			e := a
			e.Via = 0
			if via != a.ID {
				e.Via = via
			}
			out[ref] = recheck{entry: e}
		}
	}
	return out, nil
}

// unchanged says, inside the write transaction, whether g still stands as
// read: every log row behind it unpacked and, for an upsert with an account,
// the row's account read again by the trigger's expressions the same.
func (w *Writer) unchanged(ctx context.Context, tx *sql.Tx, g *group) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?))`,
		mustIDs(g.ids)).Scan(&n); err != nil {
		return false, fmt.Errorf("aoh journal: pack: %w", err)
	}
	if n != len(g.ids) {
		return false, nil
	}
	if g.row.Op == opProject {
		return true, nil // its id is its account: nothing moves under it
	}
	if g.row.Op == "delete" {
		// Its tag is its key's latest log row's, which may lie past the
		// pages read (not in g.ids): that row must still stand too.
		var (
			id  sql.NullInt64
			src string
		)
		err := tx.QueryRowContext(ctx, `SELECT account_id, account_source FROM handback_log WHERE id = ? AND shipped_seq IS NULL`, g.lastID).Scan(&id, &src)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("aoh journal: pack: %w", err)
		}
		return id == g.logID && src == g.logSrc, nil
	}
	if !g.acctID.Valid || g.acctSrc == "" {
		return true, nil
	}
	spec := Tables[g.table]
	idExpr, srcExpr := accountExprs(spec, quoteIdent(g.table))
	var (
		id  sql.NullInt64
		src string
	)
	// Every name comes from Tables, never from data; the key is bound.
	err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT %s, %s FROM %s WHERE %s LIMIT 1", idExpr, srcExpr, quoteIdent(g.table), keyMatch(spec)), g.nkey).Scan(&id, &src)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("aoh journal: reading a %s row: %w", g.table, err)
	}
	return id == g.acctID && src == g.acctSrc, nil
}

// pending loads the stored batches from `from` on, at most MaxPackBatches.
func (w *Writer) pending(ctx context.Context, from uint64) ([]Batch, error) {
	seqs, err := w.pendingSeqs(ctx, from)
	if err != nil {
		return nil, err
	}
	out := make([]Batch, 0, len(seqs))
	for _, s := range seqs {
		b, _, err := w.load(ctx, s)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// storedRow is a handback_batch_rows row.
type storedRow struct {
	ord       int
	table     string
	nkey      string
	tag       string
	acctID    sql.NullInt64
	acctSrc   string
	fenced    bool
	writtenAt string
	logIDs    string
	raw       []byte
	row       Row
}

// load reads a stored seq: the batch as it ships and its rows.
func (w *Writer) load(ctx context.Context, seq uint64) (Batch, []storedRow, error) {
	b, _, err := w.loadHeader(ctx, seq)
	if err != nil {
		return Batch{}, nil, err
	}
	rows, err := w.loadRows(ctx, seq, "")
	if err != nil {
		return Batch{}, nil, err
	}
	for _, r := range rows {
		b.Rows = append(b.Rows, r.row)
	}
	return b, rows, nil
}

// loadHeader reads a stored seq's header and whether it shipped.
func (w *Writer) loadHeader(ctx context.Context, seq uint64) (Batch, bool, error) {
	b := Batch{Format: Format, BaselineID: w.BaselineID, SeqFrom: seq, SeqTo: seq, Rows: []Row{}}
	var epoch int64
	var tags string
	var shipped bool
	err := w.DB.QueryRowContext(ctx, `SELECT epoch, host, tags, shipped FROM handback_batches WHERE baseline_id = ? AND seq = ?`,
		w.BaselineID, int64(seq)).Scan(&epoch, &b.Host, &tags, &shipped)
	if err != nil {
		return Batch{}, false, fmt.Errorf("aoh journal: loading seq %d: %w", seq, err)
	}
	b.Epoch = uint64(epoch)
	if err := json.Unmarshal([]byte(tags), &b.Tags); err != nil {
		return Batch{}, false, fmt.Errorf("aoh journal: loading seq %d: %w", seq, err)
	}
	return b, shipped, nil
}

// loadDirectory reads the account directory Pack stored with seq (none:
// its rows name no account).
func (w *Writer) loadDirectory(ctx context.Context, seq uint64) ([]BatchAccount, error) {
	var raw string
	err := w.DB.QueryRowContext(ctx, `SELECT accounts FROM handback_batch_directory WHERE baseline_id = ? AND seq = ?`,
		w.BaselineID, int64(seq)).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("aoh journal: loading seq %d's accounts: %w", seq, err)
	}
	var dir []BatchAccount
	if err := json.Unmarshal([]byte(raw), &dir); err != nil {
		return nil, fmt.Errorf("aoh journal: loading seq %d's accounts: %w", seq, err)
	}
	return dir, nil
}

// loadRows reads a stored seq's rows, of one tag ("" for all), in order.
func (w *Writer) loadRows(ctx context.Context, seq uint64, tag string) ([]storedRow, error) {
	rows, err := w.DB.QueryContext(ctx, `SELECT ord, tbl, nkey, acct_tag, account_id, account_source, fenced, written_at, log_ids, row
		FROM handback_batch_rows WHERE baseline_id = ?1 AND seq = ?2 AND (?3 = '' OR acct_tag = ?3) ORDER BY ord`, w.BaselineID, int64(seq), tag)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: loading seq %d: %w", seq, err)
	}
	defer rows.Close()
	var out []storedRow
	for rows.Next() {
		var r storedRow
		var raw string
		if err := rows.Scan(&r.ord, &r.table, &r.nkey, &r.tag, &r.acctID, &r.acctSrc, &r.fenced, &r.writtenAt, &r.logIDs, &raw); err != nil {
			return nil, fmt.Errorf("aoh journal: loading seq %d: %w", seq, err)
		}
		r.raw = []byte(raw)
		dec := json.NewDecoder(bytes.NewReader(r.raw))
		dec.UseNumber() // integers keep every digit
		if err := dec.Decode(&r.row); err != nil {
			return nil, fmt.Errorf("aoh journal: loading seq %d: %w", seq, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh journal: loading seq %d: %w", seq, err)
	}
	return out, nil
}

// Prune deletes what the peer has applied: the stored seqs of baselineID up
// to appliedSeq (handback_batches, handback_batch_rows) and the log rows
// pinned to them, in one transaction. The host runner (Task 16) calls it
// when the peer's applied_seq arrives; the peer never asks for an applied
// seq again, so nothing Ship would send is lost. Reserved_seq is kept, so a
// pruned seq is never reused. Never called, the tables only grow (one stored
// copy of each shipped row); correctness does not depend on it. A crash
// before the commit leaves everything in place and the next call prunes the
// same seqs; pruning again is a no-op.
//
// A seq that still has a handback_ship_saving row is left whole, even
// though the peer applied it: Ship saved it and crashed before the mark,
// and only the mark records the seq's relay order (handback_row_order)
// and lets Apply merge again (WaitShipPending). Pruned, the seq would
// never be marked and Apply would wait forever. The next Ship marks it
// and the next Prune takes it. A handback_ship_saving row with no
// unshipped seq behind it (none should exist: the mark deletes it with
// the flag) is deleted, so none pile up; so is such a
// handback_ship_replace row.
//
// Writers: Pack only adds seqs above reserved_seq and Ship only touches an
// unshipped seq, which the peer can have applied only after a crash
// between Ship's save and its mark, and Prune skips such a seq; Ship's
// handback_ship_saving insert comes before the seq's first save, so a peer
// that applied the seq implies the row. A purge deletes rows of an account
// wherever they are. None of them races Prune for a row.
func Prune(ctx context.Context, d *sql.DB, baselineID string, appliedSeq uint64) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh journal: prune: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	const unmarked = ` AND seq NOT IN (SELECT seq FROM handback_ship_saving WHERE baseline_id = ?1)`
	for _, q := range []string{
		`DELETE FROM handback_ship_saving AS s WHERE baseline_id = ?1 AND seq <= ?2
			AND NOT EXISTS (SELECT 1 FROM handback_batches b WHERE b.baseline_id = s.baseline_id AND b.seq = s.seq AND b.shipped = 0)`,
		`DELETE FROM handback_ship_replace AS s WHERE baseline_id = ?1 AND seq <= ?2
			AND NOT EXISTS (SELECT 1 FROM handback_batches b WHERE b.baseline_id = s.baseline_id AND b.seq = s.seq AND b.shipped = 0)`,
		`DELETE FROM handback_batch_rows WHERE baseline_id = ?1 AND seq <= ?2` + unmarked,
		`DELETE FROM handback_batch_directory WHERE baseline_id = ?1 AND seq <= ?2` + unmarked,
		`DELETE FROM handback_batches WHERE baseline_id = ?1 AND seq <= ?2` + unmarked,
		`DELETE FROM handback_log WHERE baseline_id = ?1 AND shipped_seq IS NOT NULL AND shipped_seq <= ?2
			AND shipped_seq NOT IN (SELECT seq FROM handback_ship_saving WHERE baseline_id = ?1)`,
	} {
		if _, err := tx.ExecContext(ctx, q, baselineID, int64(appliedSeq)); err != nil {
			return fmt.Errorf("aoh journal: prune: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh journal: prune: %w", err)
	}
	return nil
}

// header is a record of seq without rows.
func (w *Writer) header(seq uint64, tags []string) record {
	f := w.Format
	if f == 0 {
		f = Format
	}
	return record{Format: f, Version: w.Version, Epoch: w.Epoch, BaselineID: w.BaselineID, Host: w.Host, SeqFrom: seq, SeqTo: seq, Tags: tags, Rows: []json.RawMessage{}}
}

// recordLen is the encoded length of h carrying n rows of rowBytes in all:
// the header with "rows":[] plus the rows and the commas between them.
func recordLen(h record, rowBytes, n int) int {
	b, err := encodeJSON(h)
	if err != nil {
		return 1 << 30
	}
	return len(b) + rowBytes + max(n-1, 0)
}

// dirLen is the encoded size a directory adds to a record
// (`,"accounts":[…]`).
func dirLen(dir []BatchAccount) (int, error) {
	if len(dir) == 0 {
		return 0, nil
	}
	raw, err := encodeJSON(dir)
	if err != nil {
		return 0, err
	}
	return len(`,"accounts":`) + len(raw), nil
}

// maxRecordBytes is the largest plain record that seals under the relay's
// limit: a peer record (peer.SealRecord, secure.SealPeer) is its plain text
// plus secure.PeerOverhead, unpadded, at most secure.MaxEnvelopeBytes.
const maxRecordBytes = secure.MaxEnvelopeBytes - secure.PeerOverhead

// encodeJSON is the journal's one encoding: no HTML escaping (sizes are
// counted on these bytes), no trailing newline.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// readRow reads g's current state into g.row: nil when the row exists but
// may not ship, a delete when it is gone or when it exists but may not ship
// and its latest log row is a delete (withdrawn), else an upsert through Columns
// with the Scrub rules applied, and its account (g.acctID, g.acctSrc) read
// from the row by the trigger's own expressions.
func readRow(ctx context.Context, tx *sql.Tx, host string, g *group) error {
	if p, ok := ProjectionFor(g.table); ok {
		return readProjection(ctx, tx, p, g)
	}
	spec := Tables[g.table]
	cols := make([]string, len(spec.Columns))
	for i, c := range spec.Columns {
		cols[i] = quoteIdent(c)
		if e, ok := shipExpr(spec, g.table, c, host); ok {
			cols[i] = e
		} else if p, ok := remapParent(spec, c); ok {
			cols[i] = refExpr(g.table, c, p, host)
			if cond, ok := spec.RemapIf[c]; ok {
				t := quoteIdent(g.table)
				cols[i] = fmt.Sprintf("(CASE WHEN %s.%s = %s THEN %s ELSE %s.%s END)", t, quoteIdent(cond[0]), sqlString(cond[1]), cols[i], t, quoteIdent(c))
			}
		}
	}
	// Every name comes from Tables, never from data; the key is bound.
	acctID, acctSrc := accountExprs(spec, quoteIdent(g.table))
	query := fmt.Sprintf("SELECT %s, %s, %s, %s FROM %s WHERE %s LIMIT 1", allowedExpr(g.table, spec), acctID, acctSrc, strings.Join(cols, ", "), quoteIdent(g.table), keyMatch(spec)) //nolint:gosec // G201: names from Tables only
	dest := make([]any, len(cols)+3)
	var allowed bool
	dest[0], dest[1], dest[2] = &allowed, &g.acctID, &g.acctSrc
	vals := make([]any, len(cols))
	for i := range vals {
		dest[i+3] = &vals[i]
	}
	nkey, err := shippedKey(spec, host, g.nkey)
	if err != nil {
		return fmt.Errorf("aoh journal: %s: %w", g.table, err)
	}
	if nkey, err = shippedRefKey(ctx, tx, spec, host, nkey); err != nil {
		return fmt.Errorf("aoh journal: %s: %w", g.table, err)
	}
	r := &Row{Table: g.table, NKey: nkey}
	switch err := tx.QueryRowContext(ctx, query, g.nkey).Scan(dest...); {
	case errors.Is(err, sql.ErrNoRows):
		r.Op = "delete"
	case err != nil:
		return fmt.Errorf("aoh journal: reading a %s row: %w", g.table, err)
	case !allowed && g.logOp == "delete" && withdrawable(g.table):
		r.Op = "delete" // withdrawn (the private flip): the peer drops the copy it holds
	case !allowed:
		return nil
	default:
		r.Op = "upsert"
		r.Cols = make(map[string]any, len(cols))
		for i, c := range spec.Columns {
			v := vals[i]
			if rule, ok := spec.Scrub[c]; ok {
				if v, err = scrubValue(rule, v); err != nil {
					return err
				}
			}
			r.Cols[c] = v
		}
		for c, v := range r.Cols {
			if _, ref := remapParent(spec, c); ref && v != nil && refApplies(spec, c, r.Cols) {
				r.Cols[c] = json.RawMessage(asText(v))
			}
		}
	}
	g.row = r
	return nil
}

// readProjection reads a projection row (logged by SeedLog and the
// projection triggers): the account row's (or the workspace row's) shipped
// watermarks, its local id as Cols["id"] and as its account. A row gone since is left out (g.row
// nil: its log rows are dropped).
func readProjection(ctx context.Context, tx *sql.Tx, p Projection, g *group) error {
	cols := make([]string, len(p.Columns))
	for i, c := range p.Columns {
		cols[i] = quoteIdent(c)
	}
	src := projectionSource(p.Table)
	query := fmt.Sprintf("SELECT id, %s FROM %s WHERE id = json_extract(?1, '$[0]')", strings.Join(cols, ", "), quoteIdent(p.Table)) //nolint:gosec // G201: names from Projections only
	if src == "" {
		query = fmt.Sprintf("SELECT 0, %s FROM %s WHERE ?1 IS NOT NULL LIMIT 1", strings.Join(cols, ", "), quoteIdent(p.Table))
	}
	var id int64
	vals := make([]any, len(cols))
	dest := make([]any, len(cols)+1)
	dest[0] = &id
	for i := range vals {
		dest[i+1] = &vals[i]
	}
	switch err := tx.QueryRowContext(ctx, query, g.nkey).Scan(dest...); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("aoh journal: reading a %s projection: %w", p.Table, err)
	}
	r := &Row{Table: p.Table, NKey: json.RawMessage(g.nkey), Op: opProject, Cols: make(map[string]any, len(cols)+1)}
	for i, c := range p.Columns {
		r.Cols[c] = vals[i]
	}
	g.acctID, g.acctSrc = sql.NullInt64{}, ""
	if src != "" {
		r.Cols["id"] = id
		g.acctID, g.acctSrc = sql.NullInt64{Int64: id, Valid: true}, src
	}
	g.row = r
	return nil
}

// allowedExpr is the SQL condition a row of table must meet to ship: its
// Where (with the own-host filter), and for a meeting recap the recap
// reader's own predicate (MEETPRIV-02), whatever Where says.
func allowedExpr(table string, spec TableSpec) string {
	ok := "1"
	if w := shipWhere(table, spec); w != "" {
		ok = "(" + w + ")"
	}
	if table == "meeting_recaps" {
		ok += " AND EXISTS (SELECT 1 FROM meeting_recaps r WHERE r.rowid = meeting_recaps.rowid AND " + db.RecapNotPrivate + ")"
	}
	return ok
}

// shippedKey is the natural key as it ships: the logged one, except that a
// (host, origin_id) table logs its own row's local id and ships [host, id]
// (a peer's row is logged as [host, origin_id] already).
func shippedKey(spec TableSpec, host, logged string) (json.RawMessage, error) {
	if !hostOrigin(spec) {
		return json.RawMessage(logged), nil
	}
	var k []json.RawMessage
	if err := json.Unmarshal([]byte(logged), &k); err != nil || len(k) < 1 || len(k) > 2 {
		return nil, fmt.Errorf("malformed logged key")
	}
	if len(k) == 2 {
		return json.RawMessage(logged), nil
	}
	h, err := json.Marshal(host)
	if err != nil {
		return nil, err
	}
	return json.Marshal([]json.RawMessage{h, k[0]})
}

// remapParent is the table a Remap column references through that table's
// natural key; false for a "@<rule>" remap (Task 15/21) and an account table
// (the account map, Task 15), whose values ship as they are.
func remapParent(spec TableSpec, col string) (string, bool) {
	p, ok := spec.Remap[col]
	if !ok || strings.HasPrefix(p, "@") || strings.HasSuffix(p, "_accounts") {
		return "", false
	}
	_, known := Tables[p]
	return p, known
}

// refApplies says whether column c of a row with cols holds a reference
// (RemapIf: only when its condition column holds the value).
func refApplies(spec TableSpec, c string, cols map[string]any) bool {
	cond, ok := spec.RemapIf[c]
	if !ok {
		return true
	}
	v, ok := cols[cond[0]]
	return ok && v != nil && asText(v) == cond[1]
}

// refExpr is the SQL value a remapped reference of outer.col ships as: the
// referenced row's shipped natural key, a JSON array ([host, id] for this
// host's own row of a (host, origin_id) table, [host, origin_id] for a
// peer's; the automation key for automations), so the receiver finds its
// own copy. keptLocalRef when the parent is held but its Where keeps it
// back (a workbench target): the receiver keeps the value it has. NULL
// when the column is NULL or the parent row is gone.
func refExpr(outer, col, parent, host string) string {
	id := fmt.Sprintf("%s.%s", quoteIdent(outer), quoteIdent(col))
	return fmt.Sprintf("(CASE WHEN %s IS NULL THEN NULL ELSE COALESCE((%s), (SELECT %s FROM %s AS k__ WHERE k__.id = %s)) END)",
		id, refSelect(parent, host, id), sqlString(keptLocalRef), quoteIdent(parent), id)
}

// keptLocalRef is the reference value of a parent the sender holds but
// never ships (outside its table's Where): on update the receiver keeps
// the column as it is, on insert it writes NULL.
const keptLocalRef = `{"kept_local":true}`

// refSelect selects the shipped key of parent's row whose id is idExpr.
func refSelect(parent, host, idExpr string) string {
	ps := Tables[parent]
	key := nkeyExpr(ps, "p__")
	if hostOrigin(ps) {
		key = fmt.Sprintf("CASE WHEN p__.host = '' THEN json_array(%s, p__.id) ELSE json_array(p__.host, p__.origin_id) END", sqlString(host))
	}
	where := ""
	if ps.Where != "" {
		where = " AND (" + ps.Where + ")"
	}
	return fmt.Sprintf("SELECT %s FROM %s AS p__ WHERE p__.id = %s%s", key, quoteIdent(parent), idExpr, where)
}

// shippedRefKey rewrites the natural key's remapped columns (a child keyed by
// its run, automation_state by its automation) to the parent's shipped key,
// read by the logged id; null when the parent is gone (a deleted run's
// children go with it on the receiver too, by its own cascade).
func shippedRefKey(ctx context.Context, tx *sql.Tx, spec TableSpec, host string, nkey json.RawMessage) (json.RawMessage, error) {
	if hostOrigin(spec) || automationKey(spec) {
		return nkey, nil
	}
	var elems []json.RawMessage
	rewritten := false
	for i, c := range spec.NaturalKey {
		p, ok := remapParent(spec, c)
		if !ok {
			continue
		}
		if elems == nil {
			if err := json.Unmarshal(nkey, &elems); err != nil || len(elems) != len(spec.NaturalKey) {
				return nil, fmt.Errorf("malformed logged key")
			}
		}
		var key sql.NullString
		err := tx.QueryRowContext(ctx, refSelect(p, host, "json_extract(?1, '$')"), string(elems[i])).Scan(&key)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			elems[i] = json.RawMessage("null")
		case err != nil:
			return nil, fmt.Errorf("reading the parent key of %s: %w", c, err)
		case key.Valid:
			elems[i] = json.RawMessage(key.String)
		default:
			elems[i] = json.RawMessage("null")
		}
		rewritten = true
	}
	if !rewritten {
		return nkey, nil
	}
	return json.Marshal(elems)
}

// asText is a scanned TEXT value as a string.
func asText(v any) string {
	switch t := v.(type) {
	case []byte:
		return string(t)
	case string:
		return t
	}
	return fmt.Sprint(v)
}

// sqlString quotes s as an SQL string literal.
func sqlString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func mustIDs(ids []int64) string {
	b, _ := json.Marshal(ids) // []int64 always encodes
	return string(b)
}

func execIDs(ctx context.Context, tx *sql.Tx, query string, ids []int64, args ...any) error {
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, query, append([]any{mustIDs(ids)}, args...)...); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	return nil
}

// voidAfter is the void cut-off as handback_log.created_at writes it, or ""
// when nothing is void: the lease held, the primary (its fenced rows only
// wait), or no renewal known.
func (w *Writer) voidAfter(held bool) string {
	t := w.Fence.VoidAfter()
	if held || w.Role != RoleAOH || t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// countUnresolved counts a key whose account cannot be read, once, while
// any of its log rows is still unpacked. An upsert waits: its
// 'unresolved_account' row records the latest log row and the time it was
// read (Pack's read bound) and goes when the key ships. A delete can never
// resolve: its log rows are dropped and the drop is counted as
// 'unresolved_delete_dropped' instead (once per drop), which nothing clears.
func countUnresolved(ctx context.Context, tx *sql.Tx, g *group) error {
	reason := "unresolved_account"
	if g.row.Op == "delete" {
		reason = "unresolved_delete_dropped"
	}
	ids := mustIDs(g.ids)
	// 'unresolved_account' is one row per key; a dropped delete one per drop
	// (its latest log id: a key re-created and deleted again counts again).
	occurrence := ""
	if reason != "unresolved_account" {
		occurrence = strconv.FormatInt(g.lastID, 10)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_skipped (tbl, nkey, reason, account_source, log_id, occurrence)
		SELECT ?1, ?2, ?5, ?3, ?6, ?7
		WHERE NOT EXISTS (SELECT 1 FROM handback_skipped WHERE reason = ?5 AND tbl = ?1 AND nkey = ?2 AND occurrence = ?7)
		  AND EXISTS (SELECT 1 FROM handback_log WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?4)))`,
		g.table, g.nkey, UnresolvedSource, ids, reason, g.lastID, occurrence); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	if reason == "unresolved_account" {
		if _, err := tx.ExecContext(ctx, `UPDATE handback_skipped SET log_id = MAX(log_id, ?3), checked_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
			WHERE reason = 'unresolved_account' AND tbl = ?1 AND nkey = ?2`, g.table, g.nkey, g.lastID); err != nil {
			return fmt.Errorf("aoh journal: pack: %w", err)
		}
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_skipped WHERE reason = 'unresolved_account' AND tbl = ? AND nkey = ?
		AND EXISTS (SELECT 1 FROM handback_log WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?)))`, g.table, g.nkey, ids); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	return execIDs(ctx, tx, `DELETE FROM handback_log WHERE shipped_seq IS NULL AND id IN (SELECT value FROM json_each(?))`, g.ids)
}

// unshippedLog matches a handback_log row not shipped: unpacked, or pinned
// to a seq of baseline ?3 not shipped yet.
// Both terms of the OR use idx_handback_log_shipped_seq, so a void reads
// the unshipped rows only, not the whole log.
const unshippedLog = `(shipped_seq IS NULL OR (shipped_seq IN (SELECT seq FROM handback_batches WHERE baseline_id = ?3 AND shipped = 0) AND baseline_id = ?3))`

// unshippedSeq matches a handback_batch_rows row of a seq of baseline ?3 not
// shipped yet.
const unshippedSeq = `baseline_id = ?3 AND seq IN (SELECT seq FROM handback_batches WHERE baseline_id = ?3 AND shipped = 0)`

// markReplace records that record (seq, tag ?3) of baseline ?1 lost rows
// to a fence void or a held watermark while it may be on the relay (a handback_ship_saving row
// names the seq): the next Ship overwrites it (TransportSaver.ReplaceRecord)
// instead of keeping the first copy. The caller adds the seq condition.
const markReplace = `INSERT OR IGNORE INTO handback_ship_replace (baseline_id, seq, tag)
	SELECT s.baseline_id, s.seq, ?3 FROM handback_ship_saving s WHERE s.baseline_id = ?1`

// markReplaceRows is markReplace for each record of an unshipped seq of
// baseline ?3 holding a batch row br the caller's condition matches; run it
// before the rows are deleted. Writers of handback_ship_replace: a void
// (Pack's voidKeys, Ship's recheck through voidKey) and a held watermark
// (Ship's recheck: its wait for a projection row, holdProjections) insert,
// in their write transaction; Ship's mark deletes the seq's rows, and refuses to mark when
// a void took a row it saved since (voidedSinceSave); Prune deletes rows
// with no unshipped seq behind them. All run under the write lock, so a
// void either lands before the mark (the mark waits) or after it (the seq
// is shipped and final, the void leaves it).
const markReplaceRows = `INSERT OR IGNORE INTO handback_ship_replace (baseline_id, seq, tag)
	SELECT DISTINCT br.baseline_id, br.seq, br.acct_tag FROM handback_batch_rows br
	JOIN handback_ship_saving s ON s.baseline_id = br.baseline_id AND s.seq = br.seq
	WHERE br.baseline_id = ?3 AND br.seq IN (SELECT seq FROM handback_batches WHERE baseline_id = ?3 AND shipped = 0)`

// voidKeys voids each fenced key with a change written after cut that has
// not shipped (unpacked, or packed into an unshipped seq): its rows in
// unshipped seqs and all its unshipped log rows are deleted and the key is
// counted in handback_skipped ('fenced_void', under its latest log row's
// account) once per lease loss: the occurrence is the cut-off, so the same
// key void again after a later loss counts again. Shipped seqs are final and
// left alone.
func voidKeys(ctx context.Context, tx *sql.Tx, baselineID string, holdBack []string, cut string) error {
	hb, err := json.Marshal(holdBack)
	if err != nil {
		return err
	}
	late := `SELECT tbl, nkey FROM handback_log
		WHERE created_at > ?1 AND tbl IN (SELECT value FROM json_each(?2)) AND ` + unshippedLog
	args := []any{cut, string(hb), baselineID}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_skipped (tbl, nkey, reason, account_id, account_source, occurrence)
		SELECT l.tbl, l.nkey, 'fenced_void', l.account_id, l.account_source, ?1 FROM handback_log l
		WHERE l.id IN (SELECT MAX(id) FROM handback_log WHERE `+unshippedLog+` AND (tbl, nkey) IN (`+late+`) GROUP BY tbl, nkey)
		  AND NOT EXISTS (SELECT 1 FROM handback_skipped s WHERE s.reason = 'fenced_void' AND s.tbl = l.tbl AND s.nkey = l.nkey AND s.occurrence = ?1)`,
		args...); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	// A projection key's void is sticky (watermark.go): marked here, kept
	// out of every Pack until the host runner rewinds it.
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_watermarks (tbl, nkey, account_id, account_source, voided_at)
		SELECT l.tbl, l.nkey, l.account_id, l.account_source, ?1 FROM handback_log l
		WHERE l.id IN (SELECT MAX(id) FROM handback_log WHERE `+unshippedLog+` AND (tbl, nkey) IN (`+late+`) GROUP BY tbl, nkey)
		  AND l.tbl IN (SELECT value FROM json_each(?4))
		ON CONFLICT (tbl, nkey) DO UPDATE SET voided_at = CASE WHEN voided_at = '' THEN excluded.voided_at ELSE voided_at END`,
		append(args, watermarkTables)...); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	if _, err := tx.ExecContext(ctx, markReplaceRows+` AND (br.tbl, br.nkey) IN (`+late+`)`, args...); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_batch_rows WHERE `+unshippedSeq+` AND (tbl, nkey) IN (`+late+`)`, args...); err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM handback_log WHERE `+unshippedLog+` AND (tbl, nkey) IN (`+late+`)`, args...)
	if err != nil {
		return fmt.Errorf("aoh journal: pack: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("aoh journal: dropped %d journal log rows of keys changed after the lease was lost (void, spec §6.1)", n)
	}
	return nil
}

// voidKey voids one key as voidKeys does, counted under acctID/acctSrc.
func voidKey(ctx context.Context, tx *sql.Tx, baselineID, table, nkey, cut string, acctID sql.NullInt64, acctSrc string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_skipped (tbl, nkey, reason, account_id, account_source, occurrence)
		SELECT ?1, ?2, 'fenced_void', ?4, ?5, ?6
		WHERE NOT EXISTS (SELECT 1 FROM handback_skipped WHERE reason = 'fenced_void' AND tbl = ?1 AND nkey = ?2 AND occurrence = ?6)`,
		table, nkey, baselineID, acctID, acctSrc, cut); err != nil {
		return err
	}
	if err := markWatermarkVoid(ctx, tx, table, nkey, cut, acctID, acctSrc); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, markReplaceRows+` AND br.tbl = ?1 AND br.nkey = ?2`, table, nkey, baselineID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_batch_rows WHERE tbl = ?1 AND nkey = ?2 AND `+unshippedSeq, table, nkey, baselineID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM handback_log WHERE tbl = ?1 AND nkey = ?2 AND `+unshippedLog, table, nkey, baselineID)
	return err
}

// lateKeysQuery lists which [table, nkey] pairs of ?1 have a log row
// written after ?2 that has not shipped (baseline ?3).
const lateKeysQuery = `SELECT DISTINCT tbl, nkey FROM handback_log
	WHERE (tbl, nkey) IN (SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?1))
	  AND created_at > ?2 AND ` + unshippedLog

// lateKeys returns which of keys ([table, nkey] pairs) have a change written
// after cut that has not shipped: one query per write transaction, a seek
// per key on idx_handback_log_key, then map lookups.
func lateKeys(ctx context.Context, tx *sql.Tx, baselineID, cut string, keys [][2]string) (map[[2]string]bool, error) {
	late := map[[2]string]bool{}
	if len(keys) == 0 {
		return late, nil
	}
	kj, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, lateKeysQuery, string(kj), cut, baselineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k [2]string
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			return nil, err
		}
		late[k] = true
	}
	return late, rows.Err()
}
