package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// SeqRef names one seq of a writer's journal.
type SeqRef struct {
	Host       string
	BaselineID string
	Seq        uint64
}

// Incomplete is a seq of which some, not all, records of its Tags are in
// the zone: it waits, and past ResendAfter (from SavedAt, its earliest
// record's relay save time) the receiver asks for it again.
type Incomplete struct {
	SeqRef
	SavedAt time.Time
}

// PullResult is one Pull: the complete batches of peer writers in seq order
// per writer, the seqs still incomplete, and a cursor.
type PullResult struct {
	Batches    []Batch
	Incomplete []Incomplete
	// Cursor is the zone position to pull from next: the zone's NewSeq, held
	// below the earliest record of an incomplete seq, so its records come
	// again with the rest. The caller persists it only once it applied (or
	// may re-pull) every returned batch: a batch Apply left waiting is not
	// returned again from a later cursor; pull it again from the cursor the
	// caller kept, or from 0 (Apply of a seq already applied is a no-op).
	Cursor   uint64
	RelayNow time.Time
	// Malformed counts the records skipped because they do not open
	// (tampered, corrupt) or name another seq in their header.
	Malformed int
}

// Pull reads the peer zone's changes since since, page by page, and
// returns the journal records (jr/…) of writers other than self as
// batches, one per (writer, baseline, seq) once every record of its Tags
// is there. Each batch carries RecordSeq per tag and SavedAt, its earliest
// record's relay save time. Other prefixes are skipped. No database access
// and no write: a crash or a closed host loses nothing, the next Pull
// reads again from the caller's cursor.
//
// Each record counts in its newest copy only (highest RecordSeq: a re-save
// between two pages lists both), rows and relay order together, so a batch
// never mixes two copies of one record. A record under a key epoch not held
// yet leaves its seq incomplete and holds the cursor below it (the key may
// arrive; the seq is asked again after ResendAfter like a missing record).
// A malformed record (does not open or decode, or its header names another
// seq) is logged, counted in Malformed and leaves its seq incomplete without
// holding the cursor, which would otherwise stay pinned below it for good;
// the seq is asked again after ResendAfter, and a resend whose other records
// lie before the cursor completes it only on a pull from 0 (Task 17's
// reseed). A Reset from the relay (a read from 0: the pages list the zone's
// whole live set) drops what the earlier pages gave. Writers: the relay
// alone orders the copies; Pull writes nothing. RelayNow stays zero where the transport gives
// no relay time, and then no resend is due (ResendDue).
//
// applied is this host's handback_applied (appliedSeqs): a record of a seq
// at or below its writer's applied seq is dropped on its name, before it is
// opened (no decrypt, no key wait, not counted as malformed), and never
// holds the cursor. Apply would skip it anyway, and a replacement of one tag of
// a seq applied already (a fence replace, TransportSaver.ReplaceRecord)
// would otherwise stay incomplete, its other records lying before the
// cursor, and pin the cursor below it on every Pull. The peer keeps the
// copy it applied (the lease cut's race, spec §6.1). A stale applied (the
// caller read it before an Apply) only lets a seq through again, which
// Apply then skips.
func Pull(ctx context.Context, t transport.Transport, zone string, keys peer.KeyRing, self string, since uint64, applied []AppliedSeq) (PullResult, error) {
	done := map[[2]string]uint64{}
	for _, a := range applied {
		done[[2]string{a.Writer, a.BaselineID}] = a.Seq
	}
	// recCopy is the newest copy of one record seen: its relay order, and its
	// batch once it opened (nil: it waits for its key, or is malformed).
	type recCopy struct {
		recSeq    uint64
		b         *Batch
		malformed bool
	}
	type group struct {
		copies  map[string]recCopy
		minSeq  uint64
		savedAt time.Time
	}
	groups := map[SeqRef]*group{}
	cursor := since
	var relayNow time.Time
	for {
		page, err := t.Changes(ctx, zone, cursor)
		if err != nil {
			return PullResult{}, fmt.Errorf("aoh journal: pulling %s: %w", zone, err)
		}
		if page.Reset {
			// A read from 0: this page and the next list the whole live set.
			groups = map[SeqRef]*group{}
		}
		if !page.RelayNow.IsZero() {
			relayNow = page.RelayNow
		}
		for _, s := range page.Changed {
			if !strings.HasPrefix(s.Name, peer.JournalPrefix) {
				continue
			}
			baseline, host, seq, tag, err := peer.ParseJournalName(s.Name)
			if err != nil {
				log.Printf("aoh journal: skipping record %q: %v", s.Name, err)
				continue
			}
			if host == self {
				continue
			}
			// Applied already: dropped on its name, before any decrypt, so a
			// pull from 0 neither opens the applied history again nor waits
			// on a key epoch it no longer holds.
			if seq <= done[[2]string{host, baseline}] {
				continue
			}
			ref := SeqRef{host, baseline, seq}
			g := groups[ref]
			if g == nil {
				g = &group{copies: map[string]recCopy{}, minSeq: s.RecordSeq}
				groups[ref] = g
			}
			g.minSeq = min(g.minSeq, s.RecordSeq)
			if g.savedAt.IsZero() || s.SavedAt.Before(g.savedAt) {
				g.savedAt = s.SavedAt
			}
			if c, ok := g.copies[tag]; ok && c.recSeq >= s.RecordSeq {
				continue // an older copy of a record re-saved since
			}
			b, err := openRecord(keys, s)
			switch {
			case errors.Is(err, peer.ErrUnknownEpoch):
				log.Printf("aoh journal: record %s waits for its key: %v", s.Name, err)
				g.copies[tag] = recCopy{recSeq: s.RecordSeq}
				continue
			case err != nil:
				log.Printf("aoh journal: record %s is malformed; skipped: %v", s.Name, err)
				g.copies[tag] = recCopy{recSeq: s.RecordSeq, malformed: true}
				continue
			case b.Host != host || b.BaselineID != baseline || b.SeqFrom != seq || !containsTag(b.Tags, tag):
				log.Printf("aoh journal: record %s: its header names another seq; skipped", s.Name)
				g.copies[tag] = recCopy{recSeq: s.RecordSeq, malformed: true}
				continue
			}
			g.copies[tag] = recCopy{recSeq: s.RecordSeq, b: &b}
		}
		if page.NewSeq > cursor {
			cursor = page.NewSeq
		}
		if !page.More {
			break
		}
	}
	res := PullResult{Cursor: cursor, RelayNow: relayNow}
	for ref, g := range groups {
		// The header comes from the newest copy that opened; every record
		// of the seq repeats it.
		var head *Batch
		var headSeq uint64
		malformed := false
		for _, c := range g.copies {
			if c.malformed {
				res.Malformed++
				malformed = true
			}
			if c.b != nil && (head == nil || c.recSeq > headSeq) {
				head, headSeq = c.b, c.recSeq
			}
		}
		complete := head != nil
		if complete {
			for _, tag := range head.Tags {
				complete = complete && g.copies[tag].b != nil
			}
		}
		if !complete {
			res.Incomplete = append(res.Incomplete, Incomplete{ref, g.savedAt})
			// A missing record or one waiting for its key holds the cursor,
			// so the seq's records come again with the rest. A malformed
			// copy does not: it would pin the cursor for good; the seq
			// waits and is asked again like a missing one.
			if !malformed && g.minSeq > 0 && g.minSeq-1 < res.Cursor {
				res.Cursor = g.minSeq - 1
			}
			continue
		}
		b := *head
		b.Rows, b.RecordSeq, b.OrigSeq, b.Accounts = nil, map[string]uint64{}, 0, nil
		for _, tag := range head.Tags {
			c := g.copies[tag]
			b.Rows = append(b.Rows, c.b.Rows...)
			b.Accounts = mergeAccounts(b.Accounts, c.b.Accounts)
			// A replacement (a fence void) ranks at its first save's
			// order, as its writer records it (TransportSaver.ReplaceRecord).
			b.RecordSeq[tag] = c.recSeq
			if c.b.OrigSeq > 0 {
				b.RecordSeq[tag] = c.b.OrigSeq
			}
		}
		b.SavedAt, b.RelayNow = g.savedAt, relayNow
		sort.SliceStable(b.Rows, func(i, j int) bool { return b.Rows[i].Order < b.Rows[j].Order })
		res.Batches = append(res.Batches, b)
	}
	sort.Slice(res.Batches, func(i, j int) bool {
		a, b := res.Batches[i], res.Batches[j]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.BaselineID != b.BaselineID {
			return a.BaselineID < b.BaselineID
		}
		return a.SeqFrom < b.SeqFrom
	})
	sort.Slice(res.Incomplete, func(i, j int) bool { return res.Incomplete[i].Seq < res.Incomplete[j].Seq })
	return res, nil
}

func containsTag(tags []string, tag string) bool {
	for _, t := range tags {
		if t == tag {
			return true
		}
	}
	return false
}

// openRecord opens one stored journal record and decodes it.
func openRecord(keys peer.KeyRing, s transport.Stored) (Batch, error) {
	plain, err := peer.Open(keys, s.Name, s.Envelope)
	if err != nil {
		return Batch{}, err
	}
	return decodeRecord(plain)
}

// decodeRecord decodes a record's plaintext, numbers kept exact
// (json.Number: an id or a unix time past 2^53 stays whole).
func decodeRecord(plain []byte) (Batch, error) {
	d := json.NewDecoder(bytes.NewReader(plain))
	d.UseNumber()
	var b Batch
	if err := d.Decode(&b); err != nil {
		return Batch{}, fmt.Errorf("decoding a journal record: %w", err)
	}
	return b, nil
}

// AppliedRecord is a host's applied/<host> record: what it applied of each
// peer writer's journal (the writer prunes its log up to it, Prune), and a
// resend request (spec §6.3: a seq waiting past ResendAfter asks the writer
// to ship again from From). One record per host, overwritten; its one
// writer is that host's runner (Task 16), which also fills Accounts and
// Connections (UI spec §8: ids, states and access stamps only, never a
// token or a secret).
type AppliedRecord struct {
	Format  int          `json:"format"`
	Host    string       `json:"host"`
	Applied []AppliedSeq `json:"applied"`
	Resend  *ResendFrom  `json:"resend_from,omitempty"`
	// Accounts and Connections are the host's own sign-ins (T24, UI spec
	// §2.4): names, states and each account's last confirmed access (the
	// access stamp, P12), never a token, a secret or an error text. The
	// record's relay time is their as-of. Grants says the
	// record carries them: two writers share the record (the runner's
	// grant publication and RequestResend), and a writer that does not
	// publish the lists leaves Grants false, so a reader shows the host's
	// list as unknown rather than empty. The last overwrite wins.
	Grants bool `json:"grants,omitempty"`
	// Stamps says the lists carry each account's access stamp
	// (HostAccount.AccessOK, P12): a build before the stamps publishes
	// Grants without it, and a reader must not take its empty AccessOK
	// for "no access yet" (host.stampOutcome fails closed on it).
	Stamps      bool             `json:"stamps,omitempty"`
	Accounts    []HostAccount    `json:"accounts,omitempty"`
	Connections []HostConnection `json:"connections,omitempty"`
	// Mem is the last memory vault copy (mem/manifest/<version>, Task 23)
	// the always-on host moved into its vault; the primary deletes that
	// version's records once it reads it. 0: none, or a writer that does
	// not say (RequestResend); a reader never reads 0 as an ack.
	Mem uint64 `json:"mem,omitempty"`
	// SeedAsk is this host's open seed request (Task 17, seed.go): the
	// peer answers with Seed. Seed is this host's answer to the peer's
	// request: the seqs to skip and to apply up to. The runner's seeder
	// fills both on every publish; RequestResend leaves them out, so a
	// record it overwrote carries the request again at the runner's next
	// publish (a request the peer misses for a moment only waits).
	SeedAsk string     `json:"seed_ask,omitempty"`
	Seed    *SeedOffer `json:"seed,omitempty"`
	// ResendGone is the peer's last resend ask (Resend) this host served
	// with seqs it no longer stores (lost with its database, or pruned
	// with no peer to wait for): the asker can never apply past them and
	// asks for a reseed instead. Nil: the last ask served whole. The
	// runner fills it on every publish; RequestResend leaves it out.
	ResendGone *ResendFrom `json:"resend_gone,omitempty"`
	// Status is the host's report for the peer's status block (Task 26);
	// nil from a writer that does not report (RequestResend) or an older
	// build: a reader keeps the last report it saw.
	Status *HostStatus `json:"status,omitempty"`
}

// HostStatus is a host's report to its peer (Task 26, UI spec §2.2/§2.6):
// names, versions and reason codes only — no error text, no secret.
type HostStatus struct {
	Name    string   `json:"name,omitempty"`
	Kind    string   `json:"kind,omitempty"` // pi | server | mac
	Version string   `json:"version,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
	// LLMRoute is key | plan | none, "" when not known; BackgroundAI the host's own consent
	// (the heartbeat's background_ai values).
	LLMRoute     string `json:"llm_route,omitempty"`
	BackgroundAI string `json:"background_ai,omitempty"`
	// StalledAccounts names the accounts whose changes the host cannot
	// map (account_unmapped), by display name.
	Stalled []string `json:"stalled_accounts,omitempty"`
	// LocalOnly: this build applies On This Mac Only from the config record.
	// A report without it is from a host that sends ticked text to its cloud
	// model.
	LocalOnly bool `json:"local_only,omitempty"`
}

// HostAccount is one account signed in on the host.
type HostAccount struct {
	Key     string `json:"key"` // handback_account_map's account key
	Source  string `json:"source"`
	Display string `json:"display"`
	State   string `json:"state"` // signed_in | revoked | error
	// AccessOK is the host's access_ok_at for the account (RFC 3339 UTC;
	// "" for a source without access facts, or none yet): P12's access
	// stamp (spec §6.1, decision 53). The other host's runner moves its
	// own access_ok_at forward to it (db.ApplyPeerAccessStamp), so the
	// 30-day purge lease counts the lease holder's syncs. A time, not a
	// secret.
	AccessOK string `json:"access_ok_at,omitempty"`
}

// HostConnection is one MCP connection registered on the host.
type HostConnection struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	State string `json:"state"` // signed_in | revoked | error
}

// AppliedSeq is handback_applied's row: the last seq of writer's baseline
// applied here.
type AppliedSeq struct {
	Writer     string `json:"writer"`
	BaselineID string `json:"baseline_id"`
	Seq        uint64 `json:"seq"`
}

// ResendFrom asks writer to ship its baseline's seqs again from From.
// AskedAt (relay time, optional) tells one ask from its repeat: the writer
// serves each distinct (From, AskedAt) once.
type ResendFrom struct {
	Writer     string    `json:"writer"`
	BaselineID string    `json:"baseline_id"`
	From       uint64    `json:"from"`
	AskedAt    time.Time `json:"asked_at,omitzero"`
}

// ReadApplied reads this host's handback_applied (ordered by writer and
// baseline) in a read-only transaction: the applied list Pull drops by
// and the applied/<self> record carries.
func ReadApplied(ctx context.Context, d *sql.DB) ([]AppliedSeq, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("aoh journal: reading the applied seqs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	out, err := appliedSeqs(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: reading the applied seqs: %w", err)
	}
	return out, nil
}

// PublishApplied saves rec as this host's applied/<rec.Host> record
// (overwritten whole; the last save wins). Failure: the save is the only
// write; an error leaves the record as it was or overwritten whole, and
// the caller publishes again on its next tick.
func PublishApplied(ctx context.Context, saver RecordSaver, rec AppliedRecord) error {
	if rec.Format == 0 {
		rec.Format = Format
	}
	plain, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("aoh journal: encoding the applied record: %w", err)
	}
	if _, err := saver.SaveRecord(ctx, peer.AppliedPrefix+rec.Host, plain); err != nil {
		return fmt.Errorf("aoh journal: saving the applied record: %w", err)
	}
	return nil
}

// RequestResend saves this host's applied/<self> record carrying the
// applied seqs (read from handback_applied in a read-only transaction) and
// a resend request for writer's baseline from from. The writer's side
// (Ship of a shipped seq again) is Ship's resend path. The host runner
// composes the record itself (it adds the account list) and saves it with
// PublishApplied; this is the bare form.
//
// Failure: the save is the only write; an error (the host closed, the relay
// dropped the answer) leaves the record as it was or overwritten whole, and
// the caller asks again on its next tick while the gap lasts. Writers: this
// host only (the name carries its id); the next overwrite wins.
func RequestResend(ctx context.Context, d *sql.DB, saver RecordSaver, self, writer, baselineID string, from uint64) error {
	applied, err := ReadApplied(ctx, d)
	if err != nil {
		return fmt.Errorf("aoh journal: asking %s for a resend: %w", writer, err)
	}
	rec := AppliedRecord{Format: Format, Host: self, Applied: applied, Resend: &ResendFrom{Writer: writer, BaselineID: baselineID, From: from}}
	if err := PublishApplied(ctx, saver, rec); err != nil {
		return fmt.Errorf("aoh journal: asking %s for a resend: %w", writer, err)
	}
	return nil
}

// appliedSeqs reads handback_applied, ordered, without the seed markers
// (writer names starting with '#', seed.go).
func appliedSeqs(ctx context.Context, tx *sql.Tx) ([]AppliedSeq, error) {
	rows, err := tx.QueryContext(ctx, `SELECT writer_host, baseline_id, applied_seq FROM handback_applied WHERE substr(writer_host, 1, 1) != '#' ORDER BY writer_host, baseline_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AppliedSeq
	for rows.Next() {
		var a AppliedSeq
		var seq int64
		if err := rows.Scan(&a.Writer, &a.BaselineID, &seq); err != nil {
			return nil, err
		}
		a.Seq = uint64(seq)
		out = append(out, a)
	}
	return out, rows.Err()
}
