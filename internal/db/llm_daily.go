package db

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

// llm_daily (migration 00244, spec
// docs/superpowers/specs/2026-12-15-agent-token-report-design.md §4) keeps
// the ledger's per-day spend for good: the daemon rolls every finished local
// day of llm_calls into it before the 90-day prune deletes the raw rows.
// Nothing deletes from it (AGENTLOG-08).

// llmLedgerDays is how many finished local days the ledger prune keeps: it
// deletes every call before local midnight of today − 89 days.
const llmLedgerDays = 89

// LLMDailyRow is one llm_daily row: the calls of one local day, surface and
// purpose ("process:<name>" for untagged calls).
type LLMDailyRow struct {
	Day, Surface, Purpose string
	Calls                 int
	InputTokens           int64
	CacheReadTokens       int64
	CacheWriteTokens      int64 // 5m + 1h writes
	OutputTokens          int64
	CostUSD               float64 // reported when non-zero, else the estimate (LLMCallCost)
}

// LLMPruneCutoff is where the ledger prune cuts: the first instant of the
// local day 89 days before now's day in loc. It always cuts at the start of a
// day, so the oldest day left in llm_calls is complete and every later
// rollup writes it with the same totals.
func LLMPruneCutoff(now time.Time, loc *time.Location) time.Time {
	y, m, d := now.In(loc).Date()
	return LocalDayStart(y, m, d-llmLedgerDays, loc)
}

// LocalDayStart is the first instant of the local date y-m-d (normalised, so
// d may be out of range). Where a DST change skips local midnight (e.g.
// America/Santiago), time.Date lands on the day before; the day then starts
// at the end of that zone period, the transition. Where a clock rollback
// repeats local midnight (e.g. Antarctica/Vostok on 2023-12-18), time.Date
// may pick the second occurrence; the day starts at the first, under the
// previous zone's offset.
func LocalDayStart(y int, m time.Month, d int, loc *time.Location) time.Time {
	y, m, d = time.Date(y, m, d, 12, 0, 0, 0, loc).Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if ty, tm, td := t.Date(); ty != y || tm != m || td != d {
		_, t = t.ZoneBounds()
		return t
	}
	if start, _ := t.ZoneBounds(); !start.IsZero() {
		_, prevOff := start.Add(-time.Nanosecond).Zone()
		first := time.Date(y, m, d, 0, 0, 0, 0, time.FixedZone("", prevOff))
		if l := first.In(loc); first.Before(start) && l.Hour() == 0 && l.Minute() == 0 && l.Day() == d {
			t = first.In(loc)
		}
	}
	return t
}

type llmDailyKey struct{ day, surface, purpose string }

// RollupLLMDaily recomputes every finished local day still in llm_calls,
// from the oldest call's day to yesterday, and upserts one row per day,
// surface and purpose. The calls are read in a read-only transaction and
// grouped in Go; the rows are then written in one short write transaction.
// Today is never written, and no row is deleted: a group cannot vanish,
// since calls leave llm_calls only by the prune (at a day start, after the
// rollup). A stored row is never shrunk: a past day's calls only grow (a
// late spool import) or leave by a prune, so a recomputed group with fewer
// calls than its row (a day an older binary's 90 × 24 h prune cut into)
// keeps the row. A call whose at does not parse is skipped and counted in one log
// line, so one bad row does not stop the rollup and with it the prune.
func (db *DB) RollupLLMDaily(ctx context.Context, now time.Time, loc *time.Location) error {
	y, m, d := now.In(loc).Date()
	groups, err := db.readLLMDailyGroups(ctx, LocalDayStart(y, m, d, loc), loc)
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		return nil
	}
	keys := make([]llmDailyKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.day != b.day {
			return a.day < b.day
		}
		if a.surface != b.surface {
			return a.surface < b.surface
		}
		return a.purpose < b.purpose
	})
	writtenAt := now.UTC().Format(time.RFC3339)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin llm_daily rollup: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO llm_daily (
		day, surface, purpose, calls, input_tokens, cache_read_tokens, cache_write_tokens,
		output_tokens, cost_usd, written_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(day, surface, purpose) DO UPDATE SET
		calls = excluded.calls, input_tokens = excluded.input_tokens,
		cache_read_tokens = excluded.cache_read_tokens, cache_write_tokens = excluded.cache_write_tokens,
		output_tokens = excluded.output_tokens, cost_usd = excluded.cost_usd, written_at = excluded.written_at
		WHERE excluded.calls >= llm_daily.calls`)
	if err != nil {
		return fmt.Errorf("prepare llm_daily upsert: %w", err)
	}
	defer stmt.Close()
	for _, k := range keys {
		g := groups[k]
		if _, err := stmt.ExecContext(ctx, g.Day, g.Surface, g.Purpose, g.Calls, g.InputTokens,
			g.CacheReadTokens, g.CacheWriteTokens, g.OutputTokens, g.CostUSD, writtenAt); err != nil {
			return fmt.Errorf("upsert llm_daily: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit llm_daily rollup: %w", err)
	}
	return nil
}

// readLLMDailyGroups sums the calls with at < to by local day, surface and
// purpose, in one read-only transaction (the ledger holds at most ~90 days).
func (db *DB) readLLMDailyGroups(ctx context.Context, to time.Time, loc *time.Location) (map[llmDailyKey]*LLMDailyRow, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin llm_daily read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		SELECT at, surface, CASE WHEN purpose = '' THEN 'process:' || process ELSE purpose END,
		       input_tokens, cache_read_tokens, cache_write_5m_tokens + cache_write_1h_tokens,
		       output_tokens, reported_cost_usd, est_cost_usd
		FROM llm_calls WHERE at < ?`, to.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("query llm_calls for llm_daily: %w", err)
	}
	defer rows.Close()
	groups := map[llmDailyKey]*LLMDailyRow{}
	badAt := 0
	for rows.Next() {
		var (
			at, surface, purpose              string
			in, cacheRead, cacheWrite, output int64
			reported, est                     sql.NullFloat64
		)
		if err := rows.Scan(&at, &surface, &purpose, &in, &cacheRead, &cacheWrite, &output, &reported, &est); err != nil {
			return nil, fmt.Errorf("scan llm_calls for llm_daily: %w", err)
		}
		t, err := time.Parse(time.RFC3339, at)
		if err != nil {
			badAt++
			continue
		}
		k := llmDailyKey{t.In(loc).Format("2006-01-02"), surface, purpose}
		g := groups[k]
		if g == nil {
			g = &LLMDailyRow{Day: k.day, Surface: surface, Purpose: purpose}
			groups[k] = g
		}
		cost, _, _ := LLMCallCost(nullFloatPtr(reported), nullFloatPtr(est))
		g.Calls++
		g.InputTokens += in
		g.CacheReadTokens += cacheRead
		g.CacheWriteTokens += cacheWrite
		g.OutputTokens += output
		g.CostUSD += cost
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read llm_calls for llm_daily: %w", err)
	}
	if badAt > 0 {
		log.Printf("llm_daily: rollup skipped %d calls with an unreadable time", badAt)
	}
	return groups, nil
}

func nullFloatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// LLMDaily returns the stored rows with from <= day <= to (YYYY-MM-DD), of
// the given surfaces (nil or empty = every surface), ordered by day, surface
// and purpose.
func (db *DB) LLMDaily(from, to string, surfaces []string) ([]LLMDailyRow, error) {
	q := `SELECT day, surface, purpose, calls, input_tokens, cache_read_tokens, cache_write_tokens,
		output_tokens, cost_usd FROM llm_daily WHERE day >= ? AND day <= ?`
	args := []any{from, to}
	if len(surfaces) > 0 {
		q += ` AND surface IN (?` + strings.Repeat(",?", len(surfaces)-1) + `)`
		for _, s := range surfaces {
			args = append(args, s)
		}
	}
	rows, err := db.Query(q+` ORDER BY day, surface, purpose`, args...)
	if err != nil {
		return nil, fmt.Errorf("query llm_daily: %w", err)
	}
	defer rows.Close()
	var out []LLMDailyRow
	for rows.Next() {
		var r LLMDailyRow
		if err := rows.Scan(&r.Day, &r.Surface, &r.Purpose, &r.Calls, &r.InputTokens, &r.CacheReadTokens,
			&r.CacheWriteTokens, &r.OutputTokens, &r.CostUSD); err != nil {
			return nil, fmt.Errorf("scan llm_daily: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read llm_daily: %w", err)
	}
	return out, nil
}
