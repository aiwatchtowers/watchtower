package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// This file hosts Jira analytics queries (per-user delivery stats, epic
// aggregates), the release upsert, and the custom-field / board-field-map
// store. CRUD-style mutations and primary-key lookups stay in jira.go
// alongside the issue scanner (scanJiraIssue).

func (db *DB) GetJiraDeliveryStats(slackID string, from, to string) (*DeliveryStats, error) {
	stats := &DeliveryStats{}

	// Issues closed in range.
	err := db.QueryRow(`SELECT COUNT(*) FROM jira_issues
		WHERE assignee_slack_id = ? AND status_category = 'done' AND resolved_at >= ? AND resolved_at <= ? AND is_deleted = 0`,
		slackID, from, to).Scan(&stats.IssuesClosed)
	if err != nil {
		return nil, fmt.Errorf("counting closed issues: %w", err)
	}

	// Average cycle time (days from created_at to resolved_at) for closed issues.
	var avgCycle sql.NullFloat64
	err = db.QueryRow(`SELECT AVG(
			(julianday(resolved_at) - julianday(created_at))
		) FROM jira_issues
		WHERE assignee_slack_id = ? AND status_category = 'done' AND resolved_at >= ? AND resolved_at <= ?
			AND resolved_at != '' AND is_deleted = 0`,
		slackID, from, to).Scan(&avgCycle)
	if err != nil {
		return nil, fmt.Errorf("computing avg cycle time: %w", err)
	}
	if avgCycle.Valid {
		stats.AvgCycleTimeDays = avgCycle.Float64
	}

	// Story points completed.
	var sp sql.NullFloat64
	err = db.QueryRow(`SELECT COALESCE(SUM(story_points), 0) FROM jira_issues
		WHERE assignee_slack_id = ? AND status_category = 'done' AND resolved_at >= ? AND resolved_at <= ? AND is_deleted = 0`,
		slackID, from, to).Scan(&sp)
	if err != nil {
		return nil, fmt.Errorf("summing story points: %w", err)
	}
	if sp.Valid {
		stats.StoryPointsCompleted = sp.Float64
	}

	// Open issues (non-done).
	err = db.QueryRow(`SELECT COUNT(*) FROM jira_issues
		WHERE assignee_slack_id = ? AND status_category != 'done' AND is_deleted = 0`,
		slackID).Scan(&stats.OpenIssues)
	if err != nil {
		return nil, fmt.Errorf("counting open issues: %w", err)
	}

	// Overdue issues (due_date < today, not done).
	today := time.Now().Format("2006-01-02")
	err = db.QueryRow(`SELECT COUNT(*) FROM jira_issues
		WHERE assignee_slack_id = ? AND status_category != 'done' AND due_date != '' AND due_date < ? AND is_deleted = 0`,
		slackID, today).Scan(&stats.OverdueIssues)
	if err != nil {
		return nil, fmt.Errorf("counting overdue issues: %w", err)
	}

	// Distinct components from closed issues.
	compRows, err := db.Query(`SELECT DISTINCT components FROM jira_issues
		WHERE assignee_slack_id = ? AND status_category = 'done' AND resolved_at >= ? AND resolved_at <= ?
			AND components != '[]' AND is_deleted = 0`,
		slackID, from, to)
	if err != nil {
		return nil, fmt.Errorf("querying components: %w", err)
	}
	defer compRows.Close()

	compSet := make(map[string]bool)
	for compRows.Next() {
		var raw string
		if err := compRows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scanning components: %w", err)
		}
		var arr []string
		if json.Unmarshal([]byte(raw), &arr) == nil {
			for _, c := range arr {
				compSet[c] = true
			}
		}
	}
	if err := compRows.Err(); err != nil {
		return nil, err
	}
	for c := range compSet {
		stats.Components = append(stats.Components, c)
	}

	// Distinct labels from closed issues.
	labelRows, err := db.Query(`SELECT DISTINCT labels FROM jira_issues
		WHERE assignee_slack_id = ? AND status_category = 'done' AND resolved_at >= ? AND resolved_at <= ?
			AND labels != '[]' AND is_deleted = 0`,
		slackID, from, to)
	if err != nil {
		return nil, fmt.Errorf("querying labels: %w", err)
	}
	defer labelRows.Close()

	labelSet := make(map[string]bool)
	for labelRows.Next() {
		var raw string
		if err := labelRows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scanning labels: %w", err)
		}
		var arr []string
		if json.Unmarshal([]byte(raw), &arr) == nil {
			for _, l := range arr {
				labelSet[l] = true
			}
		}
	}
	if err := labelRows.Err(); err != nil {
		return nil, err
	}
	for l := range labelSet {
		stats.Labels = append(stats.Labels, l)
	}

	return stats, nil
}

// EpicAggRow holds aggregated issue counts for a single epic.
type EpicAggRow struct {
	EpicKey          string
	Total            int
	Done             int
	InProgress       int
	ResolvedLastWeek int
	ResolvedLast4W   int
}

// GetJiraEpicAggregates returns aggregated issue counts per epic_key.
// Only non-deleted issues with a non-empty epic_key are included.
// The weekAgo and fourWeeksAgo parameters are ISO8601 datetime strings used to
// count recently resolved issues.
func (db *DB) GetJiraEpicAggregates(weekAgo, fourWeeksAgo string) ([]EpicAggRow, error) {
	rows, err := db.Query(`
		SELECT
			epic_key,
			COUNT(*) AS total,
			COUNT(*) FILTER (WHERE LOWER(status_category) = 'done') AS done,
			COUNT(*) FILTER (WHERE LOWER(status_category) = 'in_progress' OR LOWER(status_category) = 'in progress' OR LOWER(status_category) = 'indeterminate') AS in_progress,
			COUNT(*) FILTER (WHERE LOWER(status_category) = 'done' AND resolved_at >= ?) AS resolved_last_week,
			COUNT(*) FILTER (WHERE LOWER(status_category) = 'done' AND resolved_at >= ?) AS resolved_last_4w
		FROM jira_issues
		WHERE epic_key != '' AND is_deleted = 0
		GROUP BY epic_key
	`, weekAgo, fourWeeksAgo)
	if err != nil {
		return nil, fmt.Errorf("querying epic aggregates: %w", err)
	}
	defer rows.Close()

	var result []EpicAggRow
	for rows.Next() {
		var r EpicAggRow
		if err := rows.Scan(&r.EpicKey, &r.Total, &r.Done, &r.InProgress, &r.ResolvedLastWeek, &r.ResolvedLast4W); err != nil {
			return nil, fmt.Errorf("scanning epic aggregate: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// GetJiraIssuesByKeysMap returns issues matching the given keys as a map keyed by issue key.
func (db *DB) GetJiraIssuesByKeysMap(keys []string) (map[string]JiraIssue, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	issues, err := db.GetJiraIssuesByKeys(keys)
	if err != nil {
		return nil, err
	}
	m := make(map[string]JiraIssue, len(issues))
	for _, issue := range issues {
		m[issue.Key] = issue
	}
	return m, nil
}

// UpsertJiraRelease inserts or updates a Jira release (fix version).
func (db *DB) UpsertJiraRelease(r JiraRelease) error {
	_, err := db.Exec(`INSERT INTO jira_releases (account_id, id, project_key, name, description, release_date, released, archived, synced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, id) DO UPDATE SET project_key=excluded.project_key, name=excluded.name,
			description=excluded.description, release_date=excluded.release_date,
			released=excluded.released, archived=excluded.archived, synced_at=excluded.synced_at`,
		r.AccountID, r.ID, r.ProjectKey, r.Name, r.Description, r.ReleaseDate, r.Released, r.Archived, r.SyncedAt)
	if err != nil {
		return fmt.Errorf("upserting jira release %d (%s): %w", r.ID, r.Name, err)
	}
	return nil
}

// uniqueKeys converts a map[string]bool to a string slice.
func uniqueKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// UpsertJiraCustomField inserts or updates a custom field.
func (db *DB) UpsertJiraCustomField(f JiraCustomField) error {
	_, err := db.Exec(`INSERT INTO jira_custom_fields (account_id, id, name, field_type, items_type, is_useful, usage_hint, synced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, id) DO UPDATE SET name=excluded.name, field_type=excluded.field_type,
		items_type=excluded.items_type, synced_at=excluded.synced_at`,
		f.AccountID, f.ID, f.Name, f.FieldType, f.ItemsType, f.IsUseful, f.UsageHint, f.SyncedAt)
	return err
}

// UpdateJiraCustomFieldClassification updates LLM classification for a field.
func (db *DB) UpdateJiraCustomFieldClassification(accountID int64, id string, isUseful bool, usageHint string) error {
	_, err := db.Exec(`UPDATE jira_custom_fields SET is_useful=?, usage_hint=? WHERE account_id=? AND id=?`,
		isUseful, usageHint, accountID, id)
	return err
}

// GetJiraCustomFields returns one account's custom fields.
func (db *DB) GetJiraCustomFields(accountID int64) ([]JiraCustomField, error) {
	rows, err := db.Query(`SELECT account_id, id, name, field_type, items_type, is_useful, usage_hint, synced_at
		FROM jira_custom_fields WHERE account_id = ? ORDER BY name`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fields []JiraCustomField
	for rows.Next() {
		var f JiraCustomField
		if err := rows.Scan(&f.AccountID, &f.ID, &f.Name, &f.FieldType, &f.ItemsType, &f.IsUseful, &f.UsageHint, &f.SyncedAt); err != nil {
			return nil, err
		}
		fields = append(fields, f)
	}
	return fields, rows.Err()
}

// GetUsefulJiraCustomFields returns one account's fields marked as useful by LLM.
func (db *DB) GetUsefulJiraCustomFields(accountID int64) ([]JiraCustomField, error) {
	rows, err := db.Query(`SELECT account_id, id, name, field_type, items_type, is_useful, usage_hint, synced_at
		FROM jira_custom_fields WHERE account_id = ? AND is_useful = 1 ORDER BY usage_hint, name`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fields []JiraCustomField
	for rows.Next() {
		var f JiraCustomField
		if err := rows.Scan(&f.AccountID, &f.ID, &f.Name, &f.FieldType, &f.ItemsType, &f.IsUseful, &f.UsageHint, &f.SyncedAt); err != nil {
			return nil, err
		}
		fields = append(fields, f)
	}
	return fields, rows.Err()
}

// GetJiraCustomFieldsSyncedAt returns the most recent synced_at for one account's custom fields.
func (db *DB) GetJiraCustomFieldsSyncedAt(accountID int64) (string, error) {
	var syncedAt string
	err := db.QueryRow(`SELECT COALESCE(MAX(synced_at), '') FROM jira_custom_fields WHERE account_id = ?`, accountID).Scan(&syncedAt)
	return syncedAt, err
}

// UpsertJiraBoardFieldMap sets the field mapping for a board. Replaces all existing mappings.
func (db *DB) UpsertJiraBoardFieldMap(accountID int64, boardID int, mappings []JiraBoardFieldMap) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM jira_board_field_map WHERE account_id = ? AND board_id = ?`, accountID, boardID); err != nil {
		return err
	}
	for _, m := range mappings {
		if _, err := tx.Exec(`INSERT INTO jira_board_field_map (account_id, board_id, field_id, role) VALUES (?, ?, ?, ?)`,
			accountID, boardID, m.FieldID, m.Role); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetJiraBoardFieldMap returns field mappings for a board.
func (db *DB) GetJiraBoardFieldMap(accountID int64, boardID int) ([]JiraBoardFieldMap, error) {
	rows, err := db.Query(`SELECT account_id, board_id, field_id, role FROM jira_board_field_map WHERE account_id = ? AND board_id = ?`, accountID, boardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var mappings []JiraBoardFieldMap
	for rows.Next() {
		var m JiraBoardFieldMap
		if err := rows.Scan(&m.AccountID, &m.BoardID, &m.FieldID, &m.Role); err != nil {
			return nil, err
		}
		mappings = append(mappings, m)
	}
	return mappings, rows.Err()
}
