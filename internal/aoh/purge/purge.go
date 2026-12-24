// Package purge carries an account purge across the linked hosts of an
// always-on hub workspace (spec §6.3 "The relay's copies of a purged
// account", decisions 51–52, plan Task 19 part A): a purge on one host also
// removes the account's journal records from the relay, both hosts' copies,
// and leaves the peer a purge record that names the account by an opaque id
// tag. The record is also the request for the key-epoch rotation that
// shreds what the delete cannot reach (ask #2473; the rotation is Task 34).
//
// The flow:
//
//  1. Capture. A purge's map step (internal/db aohPurgeSteps) deletes the
//     account's handback_account_map row; journal.PurgeCaptureTrigger, in
//     that statement, keeps the key and generation in
//     handback_purge_pending. A purge stopped before its map step, or no
//     longer due, captures nothing. accounts.Verify's re-key delete holds
//     handback_map_rekey and captures nothing either.
//  2. Convert (RunOffline, first on every runner tick whatever the relay
//     does, and Tick). One write transaction turns every pending row into
//     opaque tags — peer.AcctTag of the key and generation under every
//     epoch of the ring — in handback_purge_relay (origin self), raises
//     the key's next generation (handback_purge_generation, by the
//     host-secret hash) and deletes the pending row: the plaintext key
//     lives until this tick only. A failed transaction leaves the pending
//     row for the next tick.
//  3. Relay work (Tick, no transaction open). For the current epoch's tag
//     it saves purge/<tag>/<self> (absent-only; an existing one counts as
//     saved), sealing {format, id_tag, id_epoch, generation}; for every
//     queued tag it
//     calls DeleteByTag on the zone. Each step is marked in its own short
//     write once the relay confirmed it; done rows are deleted. A failure
//     of one row alone (the save refused, without an outcome or not saved,
//     a tag the relay does not take) leaves that row for the next tick,
//     logged once, and the next rows go on; the relay unreachable (or a
//     database error) stops the tick's relay work. Either way the rows
//     stay and the next tick (this process or a restarted one: the queue
//     is in the database) retries; a row is never pruned by age, only
//     dropped once its record is saved and its delete done. Both relay
//     calls are idempotent, so a crash between a call and its mark
//     repeats the call only.
//  4. Peer records (Clean). A purge/<tag>/<host> of the other host, not
//     handled yet (handback_purge_peer), is read and opened. Its id tag is
//     matched against peer.AcctIDTag of every mapped key under the record's
//     id epoch. A match, in one write transaction: a map row already past
//     the record's generation G is a later sign-in here and is left alone;
//     otherwise (row generation L <= G) the map row's generation and the
//     key's next generation go to G+1 (so this host's next records of the
//     account carry a new tag), the account's journal rows not shipped yet
//     (handback_log, handback_batch_rows) are deleted, the tags of
//     generations L..G under every ring epoch are queued (origin peer, no
//     record due; L always, and of the ones above it — the other host's,
//     deleted by that host — at most the last maxPeerGenerations, logged
//     when capped); either way the name is marked handled. A generation
//     past MaxRecordGeneration is malformed. A record whose seq-1 cursor
//     expired is looked for by a scan from cursor 0, readPages a pass,
//     going on where the last pass got to (kept after each page). No match, a
//     record that does not open (tampered, malformed) or decode: marked
//     handled. A record sealed under, or naming, an epoch this host does
//     not hold yet: left unhandled — a later keybox brings the epoch and
//     the next pass handles it; marking it handled would lose the purge.
//     The queued deletes run at the next Tick (the runner's cleaner view
//     transport has no delete-by-tag).
//
// Writers and races:
//
//   - handback_purge_pending: the capture trigger inserts (in the purge
//     step's transaction), Tick's convert deletes (its own transaction):
//     SQLite serialises them; a capture committed after convert's read
//     waits for the next tick. One row per (key, generation), so a second
//     purge of the key before the tick keeps both generations.
//   - handback_purge_relay, handback_purge_peer and the Purger's in-memory
//     state (the logged waiting rows, the scan positions): only this
//     package, from the host runner's one goroutine (Tick and Clean never
//     overlap; the memory is lost on a restart, which logs and scans again).
//   - The key's generation: accounts.Verify starts a new map row at
//     max(1, handback_purge_generation, pending+1) and raises an existing
//     row to it; convert and the peer handling raise
//     handback_purge_generation (and the peer handling the map row) to
//     max(current, old+1). Every writer takes the maximum, so the higher
//     wins whatever the order; nothing lowers a generation.
//   - A purge record has one writer: the host its name ends in.
//   - The peer handling against a local purge of the same account: both
//     write transactions; if the purge commits first the handling finds no
//     map row and marks the record handled (the local purge queued its own
//     tags); if the handling commits first, the purge deletes the bumped
//     row and captures the new generation.
//
// Logs and errors name no key, tag or secret (FILES-01).
package purge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// RecordFormat is the purge record's format.
const RecordFormat = 1

// keep is how long a handled peer record's mark is kept: past the relay's
// 30-day retention the record is gone from the relay. A queued tag is not
// pruned by age: it goes once its relay work is done.
const keep = 31 * 24 * time.Hour

// maxPeerGenerations is the most generations above this host's own (L) of
// one account a peer purge record queues for delete here: the last ones up
// to the record's. Those generations are the other host's, which that host
// deletes itself; this host's live records are all under L, which is
// queued always. The cap keeps a record of a huge generation from one
// unbounded write transaction.
const maxPeerGenerations = 64

// MaxRecordGeneration bounds the generation a purge record may carry: a
// generation is bumped once per purge of an account, so 2^40 is never
// reached. A record at or past it is malformed, so the G+1 a peer stores on
// reading one stays within the bound and a later record of that account is
// still accepted (and nothing overflows the map's column or the loops over
// generations).
const MaxRecordGeneration = 1 << 40

// timeFormat matches SQLite's strftime('%Y-%m-%dT%H:%M:%fZ').
const timeFormat = "2006-01-02T15:04:05.000Z"

// Keys is the workspace key ring as the purge needs it.
type Keys interface {
	peer.KeyRing
	Current() (peer.WorkspaceKey, bool)
	Epochs() []peer.EpochInfo
}

// Record is a purge record's plaintext: the purged account's id tag
// (peer.AcctIDTag) under the key of IDEpoch, and the generation the purge
// ended (the peer acts only while its own generation of the account is not
// past it).
type Record struct {
	Format     int    `json:"format"`
	IDTag      string `json:"id_tag"`
	IDEpoch    uint32 `json:"id_epoch"`
	Generation int    `json:"generation"`
}

// Config is one host's purge runner.
type Config struct {
	DB   *sql.DB
	Keys Keys
	// Zone is the workspace's peer zone; Self this host's id.
	Zone, Self string
	// Now is the clock for the kept rows (default time.Now).
	Now func() time.Time
}

// Purger is the host runner's purge step: a host.Ticker and a
// host.Cleaner.
type Purger struct {
	cfg Config

	// mu guards the in-memory state below (the runner calls the steps from
	// one goroutine; the lock keeps a direct caller safe too).
	mu sync.Mutex
	// waiting is the queued tags whose relay work failed for that row
	// alone and was logged: logged once until it goes through.
	waiting map[string]bool
	// scan is, per peer record name, where the expired-cursor read of that
	// record goes on at the next Clean (readRecord).
	scan map[string]uint64
}

var (
	_ host.OfflineStep = (*Purger)(nil)
	_ host.Ticker      = (*Purger)(nil)
	_ host.Cleaner     = (*Purger)(nil)
)

// New returns the purge runner of cfg.
func New(cfg Config) *Purger {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Purger{cfg: cfg, waiting: map[string]bool{}, scan: map[string]uint64{}}
}

func (p *Purger) now() string { return p.cfg.Now().UTC().Format(timeFormat) }

// RunOffline converts the pending purges: database only, run by the host
// runner first on every tick whatever the relay does, so a purged
// account's key does not wait for the relay.
func (p *Purger) RunOffline(ctx context.Context) error { return p.convert(ctx) }

// Tick converts the pending purges (a capture since RunOffline) and runs
// the queued relay work over t.
func (p *Purger) Tick(ctx context.Context, t transport.Transport) error {
	if err := p.convert(ctx); err != nil {
		return err
	}
	return p.relay(ctx, t)
}

// ringKeys is every key of the ring, oldest first.
func (p *Purger) ringKeys() []peer.WorkspaceKey {
	var out []peer.WorkspaceKey
	for _, e := range p.cfg.Keys.Epochs() {
		if k, ok := p.cfg.Keys.Key(e.Epoch); ok {
			out = append(out, k)
		}
	}
	return out
}

type pending struct {
	key, source string
	gen         int
}

// convert turns the pending purges into queued tags, in one write
// transaction. Without a current key it waits (the rows stay).
func (p *Purger) convert(ctx context.Context) error {
	cur, ok := p.cfg.Keys.Current()
	if !ok {
		return nil
	}
	// A read first: most ticks have nothing pending and take no write lock.
	var due bool
	if err := p.cfg.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM handback_purge_pending)`).Scan(&due); err != nil {
		return fmt.Errorf("aoh purge: converting: %w", err)
	}
	if !due {
		return nil
	}
	ring := p.ringKeys()
	tx, err := p.cfg.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh purge: converting: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ps, err := readPending(ctx, tx)
	if err != nil || len(ps) == 0 {
		return err
	}
	now := p.now()
	for _, r := range ps {
		idTag := peer.AcctIDTag(cur, r.key)
		for _, k := range ring {
			// Only the current epoch's row saves the purge record: one
			// record, so one rotation request, per purge.
			saved := 1
			if k.Epoch == cur.Epoch {
				saved = 0
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO handback_purge_relay
				(tag, origin, id_tag, id_epoch, generation, record_saved, deleted, created_at) VALUES (?, 'self', ?, ?, ?, ?, 0, ?)`,
				peer.AcctTag(k, r.key, r.gen), idTag, cur.Epoch, r.gen, saved, now); err != nil {
				return fmt.Errorf("aoh purge: converting: %w", err)
			}
		}
		if err := raiseNext(ctx, tx, r.source, r.key, r.gen+1); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM handback_purge_pending WHERE account_key = ? AND generation = ?`, r.key, r.gen); err != nil {
			return fmt.Errorf("aoh purge: converting: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh purge: converting: %w", err)
	}
	return nil
}

// readPending is every pending purge, read in the conversion's transaction.
func readPending(ctx context.Context, tx *sql.Tx) ([]pending, error) {
	rows, err := tx.QueryContext(ctx, `SELECT account_key, account_source, generation FROM handback_purge_pending`)
	if err != nil {
		return nil, fmt.Errorf("aoh purge: converting: %w", err)
	}
	defer rows.Close()
	var ps []pending
	for rows.Next() {
		var r pending
		if err := rows.Scan(&r.key, &r.source, &r.gen); err != nil {
			return nil, fmt.Errorf("aoh purge: converting: %w", err)
		}
		ps = append(ps, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh purge: converting: %w", err)
	}
	return ps, nil
}

// raiseNext raises key's next generation (handback_purge_generation) to
// at least gen. A host that never verified anything has no host secret and
// no hash: nothing to raise.
func raiseNext(ctx context.Context, tx *sql.Tx, source, key string, gen int) error {
	hash, ok, err := accounts.SeenHash(ctx, tx, key)
	if err != nil || !ok {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_purge_generation (account_source, key_hash, generation) VALUES (?, ?, ?)
		ON CONFLICT (account_source, key_hash) DO UPDATE SET generation = max(generation, excluded.generation)`, source, hash, gen); err != nil {
		return fmt.Errorf("aoh purge: raising the generation: %w", err)
	}
	return nil
}

type queued struct {
	tag, idTag        string
	origin, createdAt string
	idEpoch           uint32
	gen               int
	saved, delete     bool
}

// rowError is a relay failure of one queued row alone (a refused save, a
// save with no outcome, a tag the relay does not take): the relay is
// there, so the rows after it go on.
type rowError struct{ err error }

func (e rowError) Error() string { return e.err.Error() }
func (e rowError) Unwrap() error { return e.err }

// relay saves the due purge records and deletes the queued tags on the
// relay, in queue order, then drops the done rows. A row whose work failed
// for that row alone (rowError) waits for the next tick, logged once (its
// age and origin, never its tag), and the next rows go on; any other error
// (the relay unreachable, the database) stops the tick.
func (p *Purger) relay(ctx context.Context, t transport.Transport) error {
	qs, err := p.queue(ctx)
	if err != nil || len(qs) == 0 {
		return err
	}
	pz, ok := t.(transport.PeerZones)
	if !ok {
		return errors.New("aoh purge: the transport has no delete by tag")
	}
	for _, q := range qs {
		err := p.relayRow(ctx, t, pz, q)
		var re rowError
		switch {
		case err == nil:
			p.mu.Lock()
			delete(p.waiting, q.tag)
			p.mu.Unlock()
		case errors.As(err, &re):
			p.mu.Lock()
			logged := p.waiting[q.tag]
			p.waiting[q.tag] = true
			p.mu.Unlock()
			if !logged {
				log.Printf("aoh purge: a %s purge queued at %s waits for the relay: %v", q.origin, q.createdAt, err)
			}
		default:
			return err
		}
	}
	if _, err := p.cfg.DB.ExecContext(ctx, `DELETE FROM handback_purge_relay WHERE record_saved = 1 AND deleted = 1`); err != nil {
		return fmt.Errorf("aoh purge: dropping done rows: %w", err)
	}
	return nil
}

// relayRow saves q's purge record if due, then deletes its tag.
func (p *Purger) relayRow(ctx context.Context, t transport.Transport, pz transport.PeerZones, q queued) error {
	if !q.saved {
		if err := p.saveRecord(ctx, t, q); err != nil {
			return err
		}
		if _, err := p.cfg.DB.ExecContext(ctx, `UPDATE handback_purge_relay SET record_saved = 1 WHERE tag = ?`, q.tag); err != nil {
			return fmt.Errorf("aoh purge: marking a record saved: %w", err)
		}
	}
	if q.delete {
		if _, err := pz.DeleteByTag(ctx, p.cfg.Zone, q.tag); err != nil {
			err = fmt.Errorf("aoh purge: deleting on the relay: %w", err)
			if errors.Is(err, transport.ErrInvalidTag) {
				return rowError{err}
			}
			return err
		}
		if _, err := p.cfg.DB.ExecContext(ctx, `UPDATE handback_purge_relay SET deleted = 1 WHERE tag = ?`, q.tag); err != nil {
			return fmt.Errorf("aoh purge: marking a delete done: %w", err)
		}
	}
	return nil
}

func (p *Purger) queue(ctx context.Context) ([]queued, error) {
	rows, err := p.cfg.DB.QueryContext(ctx, `SELECT tag, id_tag, origin, created_at, id_epoch, generation, record_saved, deleted FROM handback_purge_relay
		WHERE record_saved = 0 OR deleted = 0 ORDER BY created_at, tag`)
	if err != nil {
		return nil, fmt.Errorf("aoh purge: reading the queue: %w", err)
	}
	defer rows.Close()
	var out []queued
	for rows.Next() {
		var q queued
		var deleted bool
		if err := rows.Scan(&q.tag, &q.idTag, &q.origin, &q.createdAt, &q.idEpoch, &q.gen, &q.saved, &deleted); err != nil {
			return nil, fmt.Errorf("aoh purge: reading the queue: %w", err)
		}
		q.delete = !deleted
		out = append(out, q)
	}
	return out, rows.Err()
}

// RecordName is the purge record host writes for tag.
func RecordName(tag, host string) string { return peer.PurgePrefix + tag + "/" + host }

// saveRecord saves q's purge record absent-only: a record already there
// (this host's earlier save whose mark was lost) counts as saved.
func (p *Purger) saveRecord(ctx context.Context, t transport.Transport, q queued) error {
	k, ok := p.cfg.Keys.Current()
	if !ok {
		return errors.New("aoh purge: no workspace key")
	}
	plain, err := json.Marshal(Record{Format: RecordFormat, IDTag: q.idTag, IDEpoch: q.idEpoch, Generation: q.gen})
	if err != nil {
		return fmt.Errorf("aoh purge: encoding a record: %w", err)
	}
	rec, err := peer.SealRecord(k, p.cfg.Zone, RecordName(q.tag, p.cfg.Self), plain)
	if err != nil {
		return rowError{fmt.Errorf("aoh purge: sealing a record: %w", err)}
	}
	out, err := t.Save(ctx, []transport.SaveItem{{Record: rec, Expect: transport.Expect{Mode: transport.ExpectAbsent}}})
	if err != nil {
		return fmt.Errorf("aoh purge: saving a record: %w", err)
	}
	switch {
	case len(out) != 1:
		return rowError{errors.New("aoh purge: saving a record: no outcome")}
	case out[0].Refused != nil:
		return rowError{fmt.Errorf("aoh purge: saving a record: %w", out[0].Refused)}
	case !out[0].Saved && out[0].Conflict == nil:
		return rowError{errors.New("aoh purge: saving a record: not saved")}
	}
	return nil
}

// Clean handles the peer's purge records the view lists and prunes the
// kept rows past the relay's retention.
func (p *Purger) Clean(ctx context.Context, v host.View) error {
	names, err := p.unhandled(ctx, v.Records)
	if err != nil {
		return err
	}
	p.mu.Lock()
	for name := range p.scan {
		if !slices.Contains(names, name) {
			delete(p.scan, name) // handled, or no longer listed
		}
	}
	p.mu.Unlock()
	if len(names) > 0 {
		for _, name := range names {
			env, ok, err := p.readRecord(ctx, v.T, v.Zone, name, v.Records[name])
			if err != nil {
				return err
			}
			if !ok {
				continue // gone or replaced since the view was read
			}
			if err := p.handle(ctx, name, env); err != nil {
				return err
			}
		}
	}
	return p.prune(ctx)
}

// unhandled is the peer's purge record names in records not handled yet.
func (p *Purger) unhandled(ctx context.Context, records map[string]uint64) ([]string, error) {
	handled, err := p.handled(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for name := range records {
		rest, ok := strings.CutPrefix(name, peer.PurgePrefix)
		if !ok {
			continue
		}
		i := strings.LastIndexByte(rest, '/')
		if i < 0 || rest[i+1:] == p.cfg.Self {
			continue
		}
		if !handled[name] {
			out = append(out, name)
		}
	}
	return out, nil
}

// handled is the names of the peer records handled already (at most a
// month of purges).
func (p *Purger) handled(ctx context.Context) (map[string]bool, error) {
	rows, err := p.cfg.DB.QueryContext(ctx, `SELECT name FROM handback_purge_peer`)
	if err != nil {
		return nil, fmt.Errorf("aoh purge: reading the handled records: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("aoh purge: reading the handled records: %w", err)
		}
		out[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh purge: reading the handled records: %w", err)
	}
	return out, nil
}

// readPages bounds one record read from cursor 0, as the runner's zone
// view does (a var for the tests).
var readPages = 64

// readRecord reads the sealed bytes of name, listed at relay seq seq. The
// transport has no read by name, so this reads the zone's changes from just
// below seq: one page, whose first change is the record (a purge record is
// written once). A cursor the relay no longer keeps (ErrTokenExpired: an
// old record) falls back to a scan of the zone from cursor 0, page by
// page, at most readPages a call: where it got to is kept in memory
// (p.scan) after each page, and the next Clean goes on from there, past
// the cap or after a transient error part-way, so a record past the cap is
// found within a few ticks. The scan ends at the record, past seq
// or at the zone's head; a kept position the relay no longer keeps starts
// it again from 0. A record not found is reported absent; the next view
// lists it again if it is still live, and its read starts over.
func (p *Purger) readRecord(ctx context.Context, t transport.Transport, zone, name string, seq uint64) ([]byte, bool, error) {
	if seq == 0 {
		return nil, false, nil
	}
	since, scanning := seq-1, false
	p.mu.Lock()
	if at, ok := p.scan[name]; ok {
		since, scanning = at, true
	}
	p.mu.Unlock()
	done := func(env []byte, ok bool) ([]byte, bool, error) {
		p.mu.Lock()
		delete(p.scan, name)
		p.mu.Unlock()
		return env, ok, nil
	}
	for range readPages {
		b, err := t.Changes(ctx, zone, since)
		if errors.Is(err, transport.ErrTokenExpired) && since != 0 {
			since, scanning = 0, true
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("aoh purge: reading the peer's purge record: %w", err)
		}
		for _, s := range b.Changed {
			if s.Name == name && s.RecordSeq == seq {
				return done(s.Envelope, true)
			}
		}
		// Past seq, or the head: the record is gone or replaced.
		if !b.More || b.NewSeq >= seq || !scanning {
			return done(nil, false)
		}
		since = b.NewSeq
		// Kept after each page, so an error on the next one keeps it.
		p.mu.Lock()
		p.scan[name] = since
		p.mu.Unlock()
	}
	return nil, false, nil
}

type mapped struct {
	key, source string
	id          int64
	gen         int
}

// handle opens the peer's purge record name and acts on it.
func (p *Purger) handle(ctx context.Context, name string, env []byte) error {
	plain, err := peer.Open(p.cfg.Keys, name, env)
	switch {
	case errors.Is(err, peer.ErrUnknownEpoch):
		return nil // a later keybox brings the epoch
	case err != nil:
		return p.markHandled(ctx, name)
	}
	var r Record
	if err := json.Unmarshal(plain, &r); err != nil || r.Format != RecordFormat || r.IDTag == "" || r.Generation < 1 || r.Generation >= MaxRecordGeneration {
		return p.markHandled(ctx, name)
	}
	idKey, ok := p.cfg.Keys.Key(r.IDEpoch)
	if !ok {
		return nil // as above: the id epoch comes with a later keybox
	}
	m, found, err := p.match(ctx, idKey, r.IDTag)
	if err != nil {
		return err
	}
	if !found {
		return p.markHandled(ctx, name)
	}
	return p.purgePeer(ctx, name, m, r.Generation)
}

// match finds the mapped account whose id tag under k is idTag.
func (p *Purger) match(ctx context.Context, k peer.WorkspaceKey, idTag string) (mapped, bool, error) {
	rows, err := p.cfg.DB.QueryContext(ctx, `SELECT account_key, account_source, account_id, generation FROM handback_account_map`)
	if err != nil {
		return mapped{}, false, fmt.Errorf("aoh purge: reading the account map: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m mapped
		if err := rows.Scan(&m.key, &m.source, &m.id, &m.gen); err != nil {
			return mapped{}, false, fmt.Errorf("aoh purge: reading the account map: %w", err)
		}
		if peer.AcctIDTag(k, m.key) == idTag {
			return m, true, nil
		}
	}
	return mapped{}, false, rows.Err()
}

// purgePeer applies the peer's purge of m, which ended generation purged,
// here, in one write transaction. The map row is read again inside it: a
// local purge or re-key committed since the match leaves nothing to bump
// (that purge queued its own tags). A map row already past purged is a
// later sign-in of the account (this host purged it too and signed it in
// again before reading the record): its data is not the purged data, so
// the record changes nothing. Otherwise the row's generation L and every
// one above it up to purged go to delete, and the next starts past purged.
// L is the only generation this host holds live records under (a host's
// generation only rises); the ones above L are the other host's, which
// that host deletes itself, so they are queued here only as a backstop:
// the last maxPeerGenerations of them, their tags computed before the
// transaction. L is queued always, also when it is below that range.
func (p *Purger) purgePeer(ctx context.Context, name string, m mapped, purged int) error {
	ring := p.ringKeys()
	tagsAt := func(g int) []string { // g's tag under each ring key
		ts := make([]string, 0, len(ring))
		for _, k := range ring {
			ts = append(ts, peer.AcctTag(k, m.key, g))
		}
		return ts
	}
	first := max(1, purged-maxPeerGenerations+1)
	tagsOf := make([][]string, 0, purged-first+1) // tagsOf[g-first]
	for g := first; g <= purged; g++ {
		tagsOf = append(tagsOf, tagsAt(g))
	}
	tx, err := p.cfg.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh purge: handling a peer record: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var gen int
	capped := false
	err = tx.QueryRowContext(ctx, `SELECT generation FROM handback_account_map WHERE account_key = ? AND account_source = ? AND account_id = ?`,
		m.key, m.source, m.id).Scan(&gen)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("aoh purge: handling a peer record: %w", err)
	case gen > purged: // a later sign-in: nothing of it is purged
	default:
		now := p.now()
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`UPDATE handback_account_map SET generation = max(generation, ?) WHERE account_key = ?`, []any{purged + 1, m.key}},
			{`DELETE FROM handback_log WHERE account_source = ? AND account_id = ?`, []any{m.source, m.id}},
			{`DELETE FROM handback_batch_rows WHERE account_source = ? AND account_id = ?`, []any{m.source, m.id}},
		} {
			if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
				return fmt.Errorf("aoh purge: handling a peer record: %w", err)
			}
		}
		var queue []string
		capped = gen < first
		if capped {
			queue = tagsAt(max(gen, 1)) // L itself: a few HMACs, no I/O
		}
		for g := max(gen, first); g <= purged; g++ {
			queue = append(queue, tagsOf[g-first]...)
		}
		for _, tag := range queue {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO handback_purge_relay
				(tag, origin, record_saved, deleted, created_at) VALUES (?, 'peer', 1, 0, ?)`,
				tag, now); err != nil {
				return fmt.Errorf("aoh purge: handling a peer record: %w", err)
			}
		}
		if err := raiseNext(ctx, tx, m.source, m.key, purged+1); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO handback_purge_peer (name, handled_at) VALUES (?, ?)`, name, p.now()); err != nil {
		return fmt.Errorf("aoh purge: handling a peer record: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh purge: handling a peer record: %w", err)
	}
	if capped {
		log.Printf("aoh purge: a peer purge covered %d generations of a %s account; queued this host's own and the last %d for delete",
			purged-gen+1, m.source, maxPeerGenerations)
	}
	return nil
}

func (p *Purger) markHandled(ctx context.Context, name string) error {
	if _, err := p.cfg.DB.ExecContext(ctx, `INSERT OR IGNORE INTO handback_purge_peer (name, handled_at) VALUES (?, ?)`, name, p.now()); err != nil {
		return fmt.Errorf("aoh purge: marking a peer record handled: %w", err)
	}
	return nil
}

// prune drops the handled-record marks older than keep. A queued tag is
// never pruned: relay drops a row once its record is saved and its delete
// done, and a row whose relay work is not done — an unsaved purge record
// (the purge's rotation request) or a delete that never went through —
// stays whatever its age, until the relay takes it.
func (p *Purger) prune(ctx context.Context) error {
	cut := p.cfg.Now().Add(-keep).UTC().Format(timeFormat)
	if _, err := p.cfg.DB.ExecContext(ctx, `DELETE FROM handback_purge_peer WHERE handled_at < ?`, cut); err != nil {
		return fmt.Errorf("aoh purge: pruning: %w", err)
	}
	return nil
}
