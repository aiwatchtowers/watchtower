package journal

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
)

// accountTranslation is a batch's rows in this host's account ids.
type accountTranslation struct {
	rows []Row
	// stalls: the account keys not mapped here; the batch waits.
	stalls []accountStall
	// dropped counts rows naming an account gone here, left out.
	dropped int
}

// accountStall is one account a waiting batch needs: its key, or, for an
// account the writer shipped no key for, "unkeyed:<source>:<writer id>".
type accountStall struct {
	key, source string
}

// translateAccounts maps every account reference of rows (sorted) from
// the writer's ids to this host's (mapRowAccounts), through b's account
// directory and accts, read through q (Apply's write transaction). Each
// account is resolved once per call.
//
// Each row is decided only once all of its references are resolved, in
// sorted order (rowAccountRefs), so the outcome never depends on which
// column comes first:
//   - one of its own accounts (ownAccounts: its Owner, its primaryAccount)
//     gone (AccountGone here: removed, purged or repurposed since it was
//     mapped; or marked Gone in the directory by the writer) → the row is
//     dropped with a log note, counted Skipped, and records no stall
//     (spec §6.3: the receiver drops that account's rows until re-login);
//   - else any reference unmapped (the directory has no key for it, or
//     accts finds the key unmapped) → a stall: the whole batch waits
//     (Apply returns WaitUnmappedAccount and applied_seq stays); only the
//     rows that would survive record their stalls;
//   - else mapped. A reference to a gone account that is not the row's
//     own is removed, never rewritten to another local account: the JSON
//     element holding it goes (a team pulse entry), a nullable column
//     becomes NULL, and a NOT NULL column or a natural key element drops
//     the row with a note.
//
// A read error stops Apply.
func translateAccounts(ctx context.Context, q dbtx, b Batch, rows []Row, accts AccountMapper) (accountTranslation, error) {
	dir := map[BatchAccount]BatchAccount{}
	for _, a := range b.Accounts {
		k := BatchAccount{Source: a.Source, ID: a.ID}
		had, ok := dir[k]
		switch {
		case !ok:
			dir[k] = a
		case had.Gone:
		case a.Gone || a.Key < had.Key:
			dir[k] = a // gone wins, else the smaller key (as mergeAccounts)
		}
	}
	type local struct {
		id    int64
		state AccountState
		stall accountStall
	}
	cache := map[BatchAccount]local{}
	resolve := func(ref BatchAccount) (local, error) {
		if l, ok := cache[ref]; ok {
			return l, nil
		}
		e, ok := dir[ref]
		var l local
		switch {
		case ok && e.Gone:
			l = local{state: AccountGone} // gone on the writer
		case !ok || e.Key == "":
			l = local{state: AccountUnmapped, stall: accountStall{key: fmt.Sprintf("unkeyed:%s:%d", ref.Source, ref.ID), source: ref.Source}}
		default:
			n, st, err := accts.Resolve(ctx, q, ref.Source, e.Key)
			if err != nil {
				return local{}, err
			}
			l = local{id: n, state: st, stall: accountStall{key: e.Key, source: ref.Source}}
		}
		cache[ref] = l
		return l, nil
	}
	notNull := notNullCols{}
	stalled := map[accountStall]bool{}
	var out accountTranslation
	drop := func(r Row, why string) {
		log.Printf("aoh journal: %s seq %d: a %s %s %s; dropped", b.Host, b.SeqFrom, r.Table, r.Op, why)
		out.dropped++
	}
	for _, r := range rows {
		refs, err := rowAccountRefs(r)
		if err != nil {
			return accountTranslation{}, fmt.Errorf("%s row: %w", r.Table, err)
		}
		state := map[BatchAccount]local{}
		for _, ref := range refs {
			l, err := resolve(ref)
			if err != nil {
				return accountTranslation{}, fmt.Errorf("%s row: %w", r.Table, err)
			}
			state[ref] = l
		}
		if slices.ContainsFunc(ownAccounts(r), func(a BatchAccount) bool { return state[a].state == AccountGone }) {
			drop(r, "belongs to an account gone here")
			continue
		}
		var waits []accountStall
		for _, ref := range refs {
			if state[ref].state != AccountMapped && state[ref].state != AccountGone {
				waits = append(waits, state[ref].stall)
			}
		}
		if len(waits) > 0 {
			for _, w := range waits {
				stalled[w] = true
			}
			continue
		}
		spec, _ := Spec(r.Table)
		nullable := func(col string) (bool, error) {
			if col == "id" || slices.Contains(spec.NaturalKey, col) {
				return false, nil
			}
			nn, err := notNull.of(ctx, q, r.Table)
			if err != nil {
				return false, err
			}
			return !nn[col], nil
		}
		nr, err := mapRowAccounts(r, func(source string, id int64) (int64, error) {
			l := state[BatchAccount{Source: source, ID: id}]
			if l.state == AccountGone {
				return 0, errAccountGone
			}
			return l.id, nil
		}, nullable)
		switch {
		case errors.Is(err, errAccountGone):
			drop(r, "names an account gone here where no value can stand in")
			continue
		case err != nil:
			return accountTranslation{}, fmt.Errorf("%s row: %w", r.Table, err)
		}
		out.rows = append(out.rows, nr)
	}
	for s := range stalled {
		out.stalls = append(out.stalls, s)
	}
	slices.SortFunc(out.stalls, func(a, b accountStall) int { return strings.Compare(a.key, b.key) })
	return out, nil
}

// recordStalls notes the unmapped accounts a waiting batch of host needs
// (handback_account_stall; accounts.StalledAccounts shows them). Writers:
// Apply upserts (here) and, once the writer's next seq applies, deletes a
// host's rows; accounts.Verify deletes the key it maps. All in write
// transactions, so the last one wins: a key Verify mapped is not stalled
// again, as the next Apply finds it mapped.
func recordStalls(ctx context.Context, tx dbtx, host string, stalls []accountStall) error {
	for _, s := range stalls {
		if _, err := tx.ExecContext(ctx, `INSERT INTO handback_account_stall (account_key, account_source, writer_host) VALUES (?, ?, ?)
			ON CONFLICT (account_key) DO UPDATE SET writer_host = excluded.writer_host,
				last_seen_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`, s.key, s.source, host); err != nil {
			return fmt.Errorf("recording an unmapped account: %w", err)
		}
	}
	return nil
}
