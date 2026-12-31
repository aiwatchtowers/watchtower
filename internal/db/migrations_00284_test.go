package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A criterion's tasks (#3950): the tool is seeded execute, an owner's earlier
// ask survives both ways, an old criterion keeps its verdict and is neither
// linked nor marked, a deleted task or criterion takes its links along, and
// Down leaves the criteria in place without the columns and the table.
func TestMigration00284_WatchmanCriterionTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ earlier, up, down string }{{"", "execute", ""}, {"ask", "ask", "ask"}} {
		raw := openRawDBAtVersion(t, 283)
		tcExec(t, raw, `INSERT INTO targets (id, text, period_start, period_end) VALUES (1, 'goal', '2026-12-29', '2026-12-29'),
			(2, 'a', '2026-12-29', '2026-12-29'), (3, 'b', '2026-12-29', '2026-12-29')`)
		tcExec(t, raw, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (1, 'ship', 'x', 'owner_ui')`)
		tcExec(t, raw, `INSERT INTO watchman_criteria (id, target_id, pos, text, verdict) VALUES (1, 1, 0, 'tests pass', 'met')`)
		if tc.earlier != "" {
			tcExec(t, raw, `INSERT INTO tool_trust (tool, surface, trust) VALUES ('watchman_criterion_tasks', 'watchman', 'ask')`)
		}
		trust := func() string {
			var got string
			require.NoError(t, raw.QueryRow(`SELECT COALESCE((SELECT trust FROM tool_trust
				WHERE tool = 'watchman_criterion_tasks' AND surface = 'watchman'), '')`).Scan(&got))
			return got
		}
		count := func(q string) (n int) {
			require.NoError(t, raw.QueryRow(q).Scan(&n))
			return n
		}
		// The table, the columns, and the index a target's delete looks up.
		shape := func() [4]int {
			return [4]int{
				count(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'watchman_criterion_tasks'`),
				count(`SELECT COUNT(*) FROM pragma_table_info('watchman_criteria') WHERE name IN ('uncheckable', 'rewrite_card_rev')`),
				count(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_watchman_criterion_tasks_target'`),
				count(`SELECT COUNT(*) FROM pragma_table_info('watchman_goals') WHERE name = 'plan_finished'`),
			}
		}

		applyNextMigration(t, raw)
		assert.Equal(t, tc.up, trust())
		assert.Equal(t, [4]int{1, 2, 1, 1}, shape())
		assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_criteria WHERE verdict = 'met' AND uncheckable = 0 AND rewrite_card_rev = 0`))
		assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_goals WHERE plan_finished = 0`))
		links := `SELECT COUNT(*) FROM watchman_criterion_tasks`
		tcExec(t, raw, `INSERT INTO watchman_criterion_tasks (criterion_id, target_id) VALUES (1, 2), (1, 3)`)
		tcExec(t, raw, `DELETE FROM targets WHERE id = 2`)
		assert.Equal(t, 1, count(links), "a deleted task takes its link along")
		tcExec(t, raw, `INSERT INTO watchman_criteria (id, target_id, pos, text) VALUES (2, 1, 1, 'docs')`)
		tcExec(t, raw, `INSERT INTO watchman_criterion_tasks (criterion_id, target_id) VALUES (2, 3)`)
		tcExec(t, raw, `DELETE FROM watchman_criteria WHERE id = 2`)
		assert.Equal(t, 1, count(links), "a removed criterion takes its links along")

		require.NoError(t, gooseDown(raw, "migrations"))
		assert.Equal(t, tc.down, trust())
		assert.Equal(t, [4]int{}, shape())
		assert.Equal(t, 1, count(`SELECT COUNT(*) FROM watchman_criteria WHERE id = 1 AND verdict = 'met'`))
	}
}
