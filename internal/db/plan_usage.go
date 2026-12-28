package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PlanUsageRows is one provider's plan-usage rows without an account scope:
// Claude's, and those of every harness module whose limits the generic poller
// stores. Codex keeps scoped rows of its own (codex_plan_usage.go).
type PlanUsageRows struct {
	db       *DB
	provider string // "" is Claude (planProviderSQL)
}

// PlanUsageOf is provider's unscoped plan-usage rows.
func (db *DB) PlanUsageOf(provider string) PlanUsageRows { return PlanUsageRows{db, provider} }

// planProviderSQL is the bound provider; the empty one is Claude's, whose
// rows the *DB methods without a provider read and write.
const planProviderSQL = `COALESCE(NULLIF(?, ''), 'claude')`

// PlanUsageSample is one poll's percent of one plan limit
// (spec 2026-10-15 "Storage"). A zero ResetsAt means the window has not started.
type PlanUsageSample struct {
	LimitKey string
	TakenAt  time.Time
	Percent  float64
	ResetsAt time.Time
}

// PlanUsageStatus is a provider's plan_usage_status row the daemon writes and
// the Desktop and `usage plan` read; LimitsJSON already carries the projection.
type PlanUsageStatus struct {
	State, Reason, Plan       string
	FetchedAt                 *time.Time
	LastError                 string
	LastErrorAt               *time.Time
	LimitsJSON, BreakdownJSON string
	PlotJSON                  string
	PublicationProof          string `json:"-"`
	UpdatedAt                 time.Time
}

func planTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	// Whole seconds, fixed width: string comparison in SQL then matches time
	// order (RFC3339Nano trims trailing zeros, so "…00.5Z" < "…00Z").
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func parsePlanTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s) // also accepts a fractional part
}

func planNullTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: planTime(*t), Valid: true}
}

// InsertPlanUsageSamples writes one poll's samples in one transaction; a
// repeated (limit_key, taken_at) is ignored.
func (db *DB) InsertPlanUsageSamples(samples []PlanUsageSample) error {
	return db.InsertPlanUsageSamplesContext(context.Background(), samples)
}

func (db *DB) InsertPlanUsageSamplesContext(ctx context.Context, samples []PlanUsageSample) error {
	return db.PlanUsageOf("").InsertPlanUsageSamplesContext(ctx, samples)
}

// InsertPlanUsageSamplesContext is the same for the rows' provider.
func (r PlanUsageRows) InsertPlanUsageSamplesContext(ctx context.Context, samples []PlanUsageSample) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("plan usage samples: begin: %w", err)
	}
	defer tx.Rollback() // no-op after Commit
	for _, s := range samples {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO plan_usage_samples (provider, scope, taken_at, limit_key, percent, resets_at) VALUES (`+planProviderSQL+`, '', ?, ?, ?, ?)`,
			r.provider, planTime(s.TakenAt), s.LimitKey, s.Percent, planTime(s.ResetsAt)); err != nil {
			return fmt.Errorf("plan usage samples: insert %s: %w", s.LimitKey, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("plan usage samples: commit: %w", err)
	}
	return nil
}

// PlanUsageSamplesSince returns limitKey's samples taken at or after since,
// oldest first.
func (db *DB) PlanUsageSamplesSince(limitKey string, since time.Time) ([]PlanUsageSample, error) {
	return db.PlanUsageSamplesSinceContext(context.Background(), limitKey, since)
}

func (db *DB) PlanUsageSamplesSinceContext(ctx context.Context, limitKey string, since time.Time) ([]PlanUsageSample, error) {
	return db.PlanUsageOf("").PlanUsageSamplesSinceContext(ctx, limitKey, since)
}

// PlanUsageSamplesSinceContext is the same for the rows' provider.
func (r PlanUsageRows) PlanUsageSamplesSinceContext(ctx context.Context, limitKey string, since time.Time) ([]PlanUsageSample, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT taken_at, percent, resets_at FROM plan_usage_samples
		WHERE provider = `+planProviderSQL+` AND scope = '' AND limit_key = ? AND taken_at >= ? ORDER BY taken_at`, r.provider, limitKey, planTime(since))
	if err != nil {
		return nil, fmt.Errorf("plan usage samples: query %s: %w", limitKey, err)
	}
	defer rows.Close()
	var out []PlanUsageSample
	for rows.Next() {
		var taken, resets string
		s := PlanUsageSample{LimitKey: limitKey}
		if err := rows.Scan(&taken, &s.Percent, &resets); err != nil {
			return nil, fmt.Errorf("plan usage samples: scan: %w", err)
		}
		if s.TakenAt, err = parsePlanTime(taken); err != nil {
			return nil, fmt.Errorf("plan usage samples: taken_at %q: %w", taken, err)
		}
		if s.ResetsAt, err = parsePlanTime(resets); err != nil {
			return nil, fmt.Errorf("plan usage samples: resets_at %q: %w", resets, err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// PrunePlanUsageSamples deletes samples taken before the cutoff.
func (db *DB) PrunePlanUsageSamples(before time.Time) (int64, error) {
	return db.PrunePlanUsageSamplesContext(context.Background(), before)
}

func (db *DB) PrunePlanUsageSamplesContext(ctx context.Context, before time.Time) (int64, error) {
	return db.PlanUsageOf("").PrunePlanUsageSamplesContext(ctx, before)
}

// PrunePlanUsageSamplesContext is the same for the rows' provider.
func (r PlanUsageRows) PrunePlanUsageSamplesContext(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM plan_usage_samples WHERE provider = `+planProviderSQL+` AND taken_at < ?`, r.provider, planTime(before))
	if err != nil {
		return 0, fmt.Errorf("plan usage samples: prune: %w", err)
	}
	return res.RowsAffected()
}

// UpsertPlanUsageStatus replaces the singleton status row.
func (db *DB) UpsertPlanUsageStatus(s PlanUsageStatus) error {
	return db.UpsertPlanUsageStatusContext(context.Background(), s)
}

func (db *DB) UpsertPlanUsageStatusContext(ctx context.Context, s PlanUsageStatus) error {
	return db.PlanUsageOf("").UpsertPlanUsageStatusContext(ctx, s)
}

// UpsertPlanUsageStatusContext is the same for the rows' provider.
func (r PlanUsageRows) UpsertPlanUsageStatusContext(ctx context.Context, s PlanUsageStatus) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("plan usage status: begin publication: %w", err)
	}
	defer tx.Rollback()
	if s.PlotJSON == "" {
		s.PlotJSON = "{}"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO plan_usage_status
		(provider, state, reason, plan, fetched_at, last_error, last_error_at, limits_json, breakdown_json, updated_at, plot_json, publication_proof)
		VALUES (`+planProviderSQL+`, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider) DO UPDATE SET state=excluded.state, reason=excluded.reason, plan=excluded.plan,
		fetched_at=excluded.fetched_at, last_error=excluded.last_error, last_error_at=excluded.last_error_at,
		limits_json=excluded.limits_json, breakdown_json=excluded.breakdown_json, updated_at=excluded.updated_at, plot_json=excluded.plot_json, publication_proof=excluded.publication_proof`,
		r.provider, s.State, s.Reason, s.Plan, planNullTime(s.FetchedAt), s.LastError, planNullTime(s.LastErrorAt),
		s.LimitsJSON, s.BreakdownJSON, planTime(s.UpdatedAt), s.PlotJSON, s.PublicationProof)
	if err != nil {
		return fmt.Errorf("plan usage status: upsert: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("plan usage status: commit publication: %w", err)
	}
	return nil
}

// GetPlanUsageStatus reads the singleton row; nil, nil before the first write.
func (db *DB) GetPlanUsageStatus() (*PlanUsageStatus, error) {
	return db.GetPlanUsageStatusContext(context.Background())
}

func (db *DB) GetPlanUsageStatusContext(ctx context.Context) (*PlanUsageStatus, error) {
	return db.PlanUsageOf("").GetPlanUsageStatusContext(ctx)
}

// GetPlanUsageStatusContext is the same for the rows' provider.
func (r PlanUsageRows) GetPlanUsageStatusContext(ctx context.Context) (*PlanUsageStatus, error) {
	var s PlanUsageStatus
	var fetched, lastErrAt sql.NullString
	var updated string
	err := r.db.QueryRowContext(ctx, `SELECT state, reason, plan, fetched_at, last_error, last_error_at, limits_json, breakdown_json, updated_at, plot_json, publication_proof
		FROM plan_usage_status WHERE provider = `+planProviderSQL, r.provider).Scan(&s.State, &s.Reason, &s.Plan, &fetched, &s.LastError, &lastErrAt, &s.LimitsJSON, &s.BreakdownJSON, &updated, &s.PlotJSON, &s.PublicationProof)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("plan usage status: read: %w", err)
	}
	for _, p := range []struct {
		src sql.NullString
		dst **time.Time
	}{{fetched, &s.FetchedAt}, {lastErrAt, &s.LastErrorAt}} {
		if p.src.Valid && p.src.String != "" {
			t, err := parsePlanTime(p.src.String)
			if err != nil {
				return nil, fmt.Errorf("plan usage status: time %q: %w", p.src.String, err)
			}
			*p.dst = &t
		}
	}
	if s.UpdatedAt, err = parsePlanTime(updated); err != nil {
		return nil, fmt.Errorf("plan usage status: updated_at %q: %w", updated, err)
	}
	return &s, nil
}
