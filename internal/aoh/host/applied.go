package host

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"strings"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// publishApplied saves applied/<self>: what this host applied of each
// writer, its newest resend ask, and its accounts and connections (ids and
// states only). It saves when the record changed, and at least every
// publishEvery. Writers: this runner and journal.RequestResend (no
// lists); the last save wins, and a foreign overwrite stands until this
// record next changes or publishEvery passes.
//
// Failure: an error leaves the relay's copy as it was; the next tick
// publishes again (lastPub is set only after a save).
func (h *Host) publishApplied(ctx context.Context, r *tickResult) error {
	saver, ok := h.saver()
	if !ok {
		return nil
	}
	rec := journal.AppliedRecord{Format: h.format, Host: h.cfg.Self}
	for w, s := range r.applied {
		rec.Applied = append(rec.Applied, journal.AppliedSeq{Writer: w[0], BaselineID: w[1], Seq: s})
	}
	sortApplied(rec.Applied)
	if a := h.newestAsk(); a != nil {
		rec.Resend = &journal.ResendFrom{Writer: a.Writer, BaselineID: a.BaselineID, From: a.From, AskedAt: a.AskedAt}
	}
	rec.Accounts, rec.Connections, rec.Grants = h.grantLists(ctx)
	rec.Stamps = rec.Grants // this build's lists carry access_ok_at
	if h.cfg.Report != nil {
		rec.Status = h.cfg.Report()
	}
	if h.cfg.Mem != nil {
		rec.Mem = h.cfg.Mem.MemApplied()
	}
	rec.ResendGone = h.st.Gone
	if h.cfg.Seeder != nil {
		h.cfg.Seeder.Publish(&rec)
	}
	plain, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	every := publishEvery
	if rec.Status != nil {
		every = reportEvery
	}
	// A new epoch republishes at once (Task 34, §6.5): the record is
	// long-lived and is rewritten under the current epoch by its writer, so
	// the old epoch can leave the ring.
	if bytes.Equal(plain, h.lastPub) && saver.Key.Epoch == h.lastPubEpoch && h.now().Sub(h.lastPubAt) < every {
		return nil
	}
	if err := journal.PublishApplied(ctx, saver, rec); err != nil {
		return err
	}
	h.lastPub, h.lastPubAt, h.lastPubEpoch = plain, h.now(), saver.Key.Epoch
	h.refused = false
	return nil
}

func sortApplied(as []journal.AppliedSeq) {
	for i := 1; i < len(as); i++ {
		for j := i; j > 0 && (as[j].Writer < as[j-1].Writer || as[j].Writer == as[j-1].Writer && as[j].BaselineID < as[j-1].BaselineID); j-- {
			as[j], as[j-1] = as[j-1], as[j]
		}
	}
}

// newestAsk is the resend ask asked last (one per record; asks repeat each
// ResendAfter, so several writers take turns).
func (h *Host) newestAsk() *ask {
	var out *ask
	for i := range h.st.Asks {
		if out == nil || h.st.Asks[i].AskedAt.After(out.AskedAt) {
			out = &h.st.Asks[i]
		}
	}
	return out
}

// grantLists is this host's accounts and connections (T24's contract:
// names, states and access stamps only; a state outside signed_in, revoked, error reads
// as error) and whether a list is known. A lister error keeps the last
// good lists, so a passing failure does not tell the peer everything is
// gone; before any good read the record says unknown (Grants false), never
// an empty list.
func (h *Host) grantLists(ctx context.Context) ([]journal.HostAccount, []journal.HostConnection, bool) {
	if h.cfg.Grants == nil {
		return nil, nil, false
	}
	accts, conns, err := h.cfg.Grants.Grants(ctx)
	if err != nil {
		log.Printf("aoh host: listing accounts: %v", err)
		return h.grants.accts, h.grants.conns, h.grants.known
	}
	clean := func(s string) string {
		switch s {
		case grantSignedIn, grantRevoked:
			return s
		}
		return grantError
	}
	a := make([]journal.HostAccount, 0, len(accts))
	for _, x := range accts {
		a = append(a, journal.HostAccount{Key: x.Key, Source: x.Source, Display: x.Display, State: clean(x.State), AccessOK: x.AccessOK})
	}
	c := make([]journal.HostConnection, 0, len(conns))
	for _, x := range conns {
		c = append(c, journal.HostConnection{Name: x.Name, URL: x.URL, State: clean(x.State)})
	}
	if len(a) == 0 {
		a = nil
	}
	if len(c) == 0 {
		c = nil
	}
	h.grants.known, h.grants.accts, h.grants.conns = true, a, c
	return a, c, true
}

// The states journal.HostAccount and HostConnection carry.
const (
	grantSignedIn = "signed_in"
	grantRevoked  = "revoked"
	grantError    = "error"
)

func decodeApplied(plain []byte) (journal.AppliedRecord, error) {
	var rec journal.AppliedRecord
	if err := json.Unmarshal(plain, &rec); err != nil {
		return rec, fmt.Errorf("aoh host: decoding an applied record: %w", err)
	}
	return rec, nil
}

// readView reads the zone's changes since the view cursor: the live names
// outside jr/ and the peer's newest applied record. A Reset (a read from 0)
// drops the names held. ErrTokenExpired reads again from 0.
//
// Failure: nothing is written; an error keeps the cursor and the view, and
// the next tick reads again.
func (h *Host) readView(ctx context.Context) error {
	cursor, view := h.st.ViewCursor, maps.Clone(h.st.View)
	if view == nil {
		view = map[string]uint64{}
	}
	env, envSeq, envAt := h.st.PeerApplied, h.st.PeerAppliedSeq, h.st.PeerAppliedAt
	peerName := ""
	if h.cfg.Peer != "" {
		peerName = peer.AppliedPrefix + h.cfg.Peer
	}
	for range 64 {
		b, err := h.relay.Changes(ctx, h.cfg.Zone, cursor)
		if errors.Is(err, transport.ErrTokenExpired) && cursor != 0 {
			cursor = 0
			continue
		}
		if err != nil {
			return err
		}
		if b.Reset {
			clear(view)
		}
		for _, s := range b.Changed {
			if strings.HasPrefix(s.Name, peer.JournalPrefix) {
				continue
			}
			view[s.Name] = s.RecordSeq
			if s.Name == peerName && s.RecordSeq >= envSeq {
				env, envSeq, envAt = s.Envelope, s.RecordSeq, s.SavedAt
			}
		}
		for _, n := range b.Deleted {
			delete(view, n)
		}
		cursor = b.NewSeq
		if !b.More {
			break
		}
	}
	if len(view) == 0 {
		view = nil
	}
	h.st.ViewCursor, h.st.View = cursor, view
	h.st.PeerAppliedAt = envAt
	if !bytes.Equal(env, h.st.PeerApplied) {
		h.st.PeerApplied, h.st.PeerAppliedSeq = env, envSeq
		h.setPeerRec(h.openPeerApplied(env))
	}
	return nil
}

// peerApplied is the seq of this host's baseline the peer applied, and
// whether its record says.
func (h *Host) peerApplied() (uint64, bool) {
	if h.peerRec == nil {
		return 0, false
	}
	for _, a := range h.peerRec.Applied {
		if a.Writer == h.cfg.Self && a.BaselineID == h.cfg.BaselineID {
			return a.Seq, true
		}
	}
	return 0, false
}

// prune drops this host's shipped journal the peer applied: only up to the
// seq its applied record names, never beyond what shipped; with no peer
// (Config.Peer ""), everything shipped. It runs when the bound rose or a
// seq shipped (a seq Prune skipped for its unfinished ship is taken then).
//
// Failure: Prune is one transaction; an error leaves everything and the
// next tick prunes again (PrunedTo moves only after it).
func (h *Host) prune(ctx context.Context, shipped bool) error {
	last, err := h.shippedSeq(ctx)
	if err != nil {
		return err
	}
	target := last
	if h.cfg.Peer != "" {
		s, ok := h.peerApplied()
		if !ok {
			return nil
		}
		target = min(s, last)
	}
	if target == 0 || (target <= h.st.PrunedTo && !shipped) {
		return nil
	}
	if err := journal.Prune(ctx, h.cfg.DB, h.cfg.BaselineID, target); err != nil {
		return err
	}
	h.st.PrunedTo = max(h.st.PrunedTo, target)
	return nil
}

// serveResend ships again every shipped seq from the peer's ask (Ship's
// resend path keeps the copies already there), once per distinct ask
// (From, AskedAt). Failure: the ask is marked served only after every seq
// shipped, so an error serves it again next tick.
func (h *Host) serveResend(ctx context.Context) error {
	if h.peerRec == nil || h.peerRec.Resend == nil {
		return nil
	}
	a := *h.peerRec.Resend
	if a.Writer != h.cfg.Self || a.BaselineID != h.cfg.BaselineID {
		return nil
	}
	if s := h.st.Served; s != nil && s.From == a.From && s.AskedAt.Equal(a.AskedAt) {
		return nil
	}
	saver, ok := h.saver()
	if !ok {
		return nil
	}
	last, err := h.shippedSeq(ctx)
	if err != nil {
		return err
	}
	gone := 0
	for seq := max(a.From, 1); seq <= last; seq++ {
		err := h.writer.Ship(ctx, saver, seq)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// Not stored here any more: pruned once the peer applied it,
			// or never kept (a lost database, or pruned with no peer).
			// Nothing to send: the ask is published as ResendGone, and
			// the asker asks for a reseed (Task 17). Retrying would fail
			// every tick.
			gone++
		case err != nil:
			return fmt.Errorf("seq %d: %w", seq, err)
		}
	}
	h.st.Served = &a
	h.st.Gone = nil
	if gone > 0 {
		h.st.Gone = &a
	}
	log.Printf("aoh host: resent seqs %d..%d (%d no longer stored)", a.From, last, gone)
	return nil
}

// clean runs the cleaners with the view.
func (h *Host) clean(ctx context.Context) {
	if len(h.cfg.Cleaners) == 0 {
		return
	}
	v := View{Records: maps.Clone(h.st.View), PeerApplied: h.peerRec, T: h.relay, Zone: h.cfg.Zone}
	if v.Records == nil {
		v.Records = map[string]uint64{}
	}
	for i, c := range h.cfg.Cleaners {
		if err := c.Clean(ctx, v); err != nil {
			log.Printf("aoh host: cleaner %d: %v", i, err)
		}
	}
}
