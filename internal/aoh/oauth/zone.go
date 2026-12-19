package oauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// Entry is one oauth/ record as read from the zone, opened.
type Entry struct {
	Name  string
	Plain []byte
	// SavedAt is the relay's clock at the record's last write; zero when
	// the transport gives none (the record's age is then unknown and it
	// counts as expired).
	SavedAt time.Time
}

// Zone is the peer zone as the flow uses it. One Zone per host; it is not
// shared between goroutines unless the implementation says so.
type Zone interface {
	// Records returns every live oauth/ record (opened) and the relay's
	// clock at the read. A record that does not open under this host's
	// keys is left out.
	Records(ctx context.Context) ([]Entry, time.Time, error)
	// Put seals and saves plain under name, overwriting.
	Put(ctx context.Context, name string, plain []byte) error
	// Delete removes the records by name; an absent one is no error.
	Delete(ctx context.Context, names ...string) error
}

// Keys gives the current workspace key and opens older epochs
// (peer.KeyStore).
type Keys interface {
	peer.KeyRing
	Current() (peer.WorkspaceKey, bool)
}

// TransportZone is a Zone over a relay transport. It keeps a cursor into the
// zone's changes and the records under Prefix it has seen, so a Records call
// reads only what changed since the last one. Safe for one goroutine.
type TransportZone struct {
	T    transport.Transport
	Zone string // transport.PeerZone(<workspace link>)
	Keys Keys
	// Prefix is the record names Records returns; "" is peer.OAuthPrefix
	// (Task 18's owner actions read peer.ActionPrefix through it).
	Prefix string

	mu    sync.Mutex
	since uint64
	seen  map[string]transport.Stored
}

func (z *TransportZone) prefix() string {
	if z.Prefix == "" {
		return peer.OAuthPrefix
	}
	return z.Prefix
}

// Records pages the zone's changes after the cursor and returns the
// records under Prefix held. A reset cursor (ErrTokenExpired, Batch.Reset) reads the
// zone again from the start.
func (z *TransportZone) Records(ctx context.Context) ([]Entry, time.Time, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.seen == nil {
		z.seen = map[string]transport.Stored{}
	}
	var now time.Time
	for {
		b, err := z.T.Changes(ctx, z.Zone, z.since)
		if errors.Is(err, transport.ErrTokenExpired) && z.since != 0 {
			z.since, z.seen = 0, map[string]transport.Stored{}
			continue
		}
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("aoh oauth: reading the peer zone: %w", err)
		}
		if b.Reset {
			z.seen = map[string]transport.Stored{}
		}
		for _, c := range b.Changed {
			if strings.HasPrefix(c.Name, z.prefix()) {
				z.seen[c.Name] = c
			}
		}
		for _, name := range b.Deleted {
			delete(z.seen, name)
		}
		z.since, now = b.NewSeq, b.RelayNow
		if !b.More {
			break
		}
	}
	out := make([]Entry, 0, len(z.seen))
	for name, st := range z.seen {
		plain, err := peer.Open(z.Keys, name, st.Envelope)
		if err != nil {
			continue // another link's key or tampered: never acted on
		}
		out = append(out, Entry{Name: name, Plain: plain, SavedAt: st.SavedAt})
	}
	return out, now, nil
}

// ErrRecordRefused marks a Put that failed for this one record (it did not
// seal, or the relay refused it); any other Put error is the transport's.
var ErrRecordRefused = errors.New("aoh oauth: record refused")

// Put seals plain under the current epoch and overwrites name.
func (z *TransportZone) Put(ctx context.Context, name string, plain []byte) error {
	k, ok := z.Keys.Current()
	if !ok {
		return errors.New("aoh oauth: no workspace key")
	}
	rec, err := peer.SealRecord(k, z.Zone, name, plain)
	if err != nil {
		return fmt.Errorf("aoh oauth: sealing %s: %w: %w", name, ErrRecordRefused, err)
	}
	outs, err := z.T.Save(ctx, []transport.SaveItem{{Record: rec, Expect: transport.Expect{Mode: transport.ExpectNone}}})
	if err != nil {
		return fmt.Errorf("aoh oauth: saving %s: %w", name, err)
	}
	if len(outs) != 1 || outs[0].Refused != nil || !outs[0].Saved {
		var why error
		if len(outs) == 1 {
			why = outs[0].Refused
		}
		return fmt.Errorf("aoh oauth: saving %s: %w: %v", name, ErrRecordRefused, why)
	}
	return nil
}

// Delete removes the named records.
func (z *TransportZone) Delete(ctx context.Context, names ...string) error {
	if len(names) == 0 {
		return nil
	}
	items := make([]transport.DeleteItem, len(names))
	for i, n := range names {
		items[i] = transport.DeleteItem{Name: n}
	}
	outs, err := z.T.Delete(ctx, z.Zone, items)
	if err != nil {
		return fmt.Errorf("aoh oauth: deleting %d records: %w", len(names), err)
	}
	for _, o := range outs {
		if o.Refused != nil {
			return fmt.Errorf("aoh oauth: deleting a record: refused: %w", o.Refused)
		}
	}
	return nil
}

// flow is one flow's records as read.
type flow struct {
	n       string
	client  *ClientRecord
	request *RequestRecord
	code    *CodeRecord
	// clientAt and requestAt are the records' relay save times.
	clientAt, requestAt time.Time
	// bad names the parts that did not decode (left for expiry).
	bad []string
}

// group sorts entries into flows by id; names that are not oauth/ flow
// names are skipped.
func group(entries []Entry) map[string]*flow {
	out := map[string]*flow{}
	for _, e := range entries {
		n, part, ok := ParseName(e.Name)
		if !ok {
			continue
		}
		f := out[n]
		if f == nil {
			f = &flow{n: n}
			out[n] = f
		}
		switch part {
		case PartClient:
			var c ClientRecord
			if decode(e.Plain, &c) != nil {
				f.bad = append(f.bad, e.Name)
				continue
			}
			f.client, f.clientAt = &c, e.SavedAt
		case PartRequest:
			var r RequestRecord
			if decode(e.Plain, &r) != nil {
				f.bad = append(f.bad, e.Name)
				continue
			}
			f.request, f.requestAt = &r, e.SavedAt
		case PartCode:
			var c CodeRecord
			if decode(e.Plain, &c) != nil {
				f.bad = append(f.bad, e.Name)
				continue
			}
			f.code = &c
		}
	}
	return out
}

// startedAt is the flow's start in relay time: the client record's save,
// else the request's. Zero when neither carries one.
func (f *flow) startedAt() time.Time {
	if !f.clientAt.IsZero() {
		return f.clientAt
	}
	return f.requestAt
}

// expired reports whether the flow is past FlowTTL at relay time now. An
// unknown age (a zero save time, a zero now) counts as expired, as the
// transport documents.
func (f *flow) expired(now time.Time) bool {
	at := f.startedAt()
	if at.IsZero() || now.IsZero() {
		return true
	}
	return now.Sub(at) >= FlowTTL
}
