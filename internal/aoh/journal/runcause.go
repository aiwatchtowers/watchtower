package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ResolveRunCause finds the pipeline_runs row a vault commit cause
// "run:<id>" names (internal/memory: the memory pipeline writes the vault
// on the primary only, with its own run id). On the primary that is its own
// row (host ”, the id itself); on the always-on host the primary's runs
// arrive host-scoped, keyed (host = primary, origin_id = id) (spec §6.1),
// so the id is looked up there. ok false: not a run cause, or the run has
// not arrived (yet). The resolver only reads; the rows' writers are the
// primary's pipelines and Apply.
func ResolveRunCause(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, h ApplyHost, cause string) (int64, bool, error) {
	raw, ok := strings.CutPrefix(cause, "run:")
	if !ok {
		return 0, false, nil
	}
	origin := positiveID(raw)
	if origin == 0 {
		return 0, false, nil
	}
	query, args := `SELECT id FROM pipeline_runs WHERE host = '' AND id = ?`, []any{origin}
	if h.Self != h.Primary {
		query, args = `SELECT id FROM pipeline_runs WHERE host = ? AND origin_id = ?`, []any{h.Primary, origin}
	}
	var id int64
	err := q.QueryRowContext(ctx, query, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("aoh journal: resolving %s: %w", cause, err)
	}
	return id, true, nil
}
