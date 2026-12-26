package db

import (
	"database/sql"
	"errors"
	"fmt"
)

// ensureWorkspaceRowSQL creates the workspace singleton when the table is
// empty. The row holds install-wide settings and watermarks (Inbox, memory,
// ideas, the secretary and style profiles, synced_at). Only the old
// single-team Slack sync ever inserted it, so an install that started after
// multi-account Slack (00048) has none, and every `UPDATE workspace SET …`
// would match no row and drop its value. Each writer of a value that must
// persist runs this first. The id is ” (no Slack team): readers that want a
// team id already treat ” as "none" (SlackAccountHomeTeam,
// fallbackSlackTeam). The statement is atomic under SQLite's write lock, and
// the Desktop's twin in SecretaryProfileQueries is the same statement, so two
// writers racing on an empty table still leave one row.
//
// The ideas floors start at the current top of their source tables, as
// 00050 and 00154 seeded them on an install that had the row: the registry
// mines what comes after it starts, never the history (IDEA-01: chats from
// before the row are never mined).
const ensureWorkspaceRowSQL = `INSERT OR IGNORE INTO workspace
	(id, name, ideas_digest_floor, ideas_stream_digest_floor, ideas_transcript_floor, ideas_chat_floor)
	SELECT '', '',
		(SELECT COALESCE(MAX(id), 0) FROM digest_topics),
		(SELECT COALESCE(MAX(id), 0) FROM stream_digests),
		(SELECT COALESCE(MAX(id), 0) FROM meeting_transcripts),
		(SELECT COALESCE(MAX(id), 0) FROM chat_messages)
	WHERE NOT EXISTS (SELECT 1 FROM workspace)`

// ensureWorkspaceRow runs ensureWorkspaceRowSQL on ex (the DB or a tx).
func ensureWorkspaceRow(ex execer) error {
	if _, err := ex.Exec(ensureWorkspaceRowSQL); err != nil {
		return fmt.Errorf("creating the workspace row: %w", err)
	}
	return nil
}

// EnsureWorkspaceRow creates the workspace singleton when none exists (see
// ensureWorkspaceRowSQL). For callers whose writer keeps a strict
// "no workspace row" error (the ideas floors, IDEA-01) and must create the row
// before their run.
func (db *DB) EnsureWorkspaceRow() error {
	return ensureWorkspaceRow(db)
}

// UpsertWorkspace inserts or updates a workspace.
func (db *DB) UpsertWorkspace(ws Workspace) error {
	_, err := db.Exec(`
		INSERT INTO workspace (id, name, domain, synced_at)
		VALUES (?, ?, ?, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			domain = excluded.domain,
			synced_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`,
		ws.ID, ws.Name, ws.Domain,
	)
	if err != nil {
		return fmt.Errorf("upserting workspace %s: %w", ws.ID, err)
	}
	return nil
}

// GetWorkspace returns the first workspace found, or nil if none exist.
func (db *DB) GetWorkspace() (*Workspace, error) {
	var ws Workspace
	err := db.QueryRow(`
		SELECT id, name, domain, synced_at FROM workspace LIMIT 1`,
	).Scan(&ws.ID, &ws.Name, &ws.Domain, &ws.SyncedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("getting workspace: %w", err)
	}
	return &ws, nil
}

// TouchSyncedAt updates the workspace synced_at timestamp to now.
func (db *DB) TouchSyncedAt() error {
	if err := ensureWorkspaceRow(db); err != nil {
		return err
	}
	_, err := db.Exec(`UPDATE workspace SET synced_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`)
	return err
}

// GetDigestFastForwardTS returns the persisted Slack-digest fast-forward floor.
// Slack digests have no advancing watermark of their own — the pipeline derives
// the next window from MAX(digests.period_to) — so this floor is what lets a
// slack-digests re-enable (FEAT-03) resume from "now" instead of re-digesting
// the backlog. lastDigestTime returns max(derived, this). 0 = never set.
func (db *DB) GetDigestFastForwardTS() (float64, error) {
	var ts float64
	err := db.QueryRow(`SELECT COALESCE(digest_fastforward_ts, 0) FROM workspace LIMIT 1`).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("getting digest fast-forward ts: %w", err)
	}
	return ts, nil
}

// SetDigestFastForwardTS stamps the Slack-digest fast-forward floor.
func (db *DB) SetDigestFastForwardTS(ts float64) error {
	if err := ensureWorkspaceRow(db); err != nil {
		return fmt.Errorf("setting digest fast-forward ts: %w", err)
	}
	_, err := db.Exec(`UPDATE workspace SET digest_fastforward_ts = ?`, ts)
	if err != nil {
		return fmt.Errorf("setting digest fast-forward ts: %w", err)
	}
	return nil
}

// GetSecretaryProfile returns the user-written secretary brief text.
func (db *DB) GetSecretaryProfile() (string, error) {
	var s string
	err := db.QueryRow(`SELECT secretary_profile FROM workspace LIMIT 1`).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return s, err
}

// SetSecretaryProfile stores the user-written secretary brief text.
func (db *DB) SetSecretaryProfile(text string) error {
	if err := ensureWorkspaceRow(db); err != nil {
		return fmt.Errorf("setting secretary_profile: %w", err)
	}
	res, err := db.Exec(`UPDATE workspace SET secretary_profile = ? WHERE id = (SELECT id FROM workspace LIMIT 1)`, text)
	if err != nil {
		return fmt.Errorf("setting secretary_profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting secretary_profile: no workspace row exists")
	}
	return nil
}

// GetStyleProfile returns the stored communication style profile text.
func (db *DB) GetStyleProfile() (string, error) {
	var s string
	err := db.QueryRow(`SELECT style_profile FROM workspace LIMIT 1`).Scan(&s)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("getting style_profile: %w", err)
	}
	return s, nil
}

// GetStyleProfileUpdatedAt returns when the style profile was last generated
// or edited ("" when never or when no workspace row exists).
func (db *DB) GetStyleProfileUpdatedAt() (string, error) {
	var s sql.NullString
	err := db.QueryRow(`SELECT style_profile_updated_at FROM workspace LIMIT 1`).Scan(&s)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("getting style_profile_updated_at: %w", err)
	}
	return s.String, nil
}

// SetStyleProfile stores the communication style profile and stamps its
// generation/edit time.
func (db *DB) SetStyleProfile(text string) error {
	if err := ensureWorkspaceRow(db); err != nil {
		return fmt.Errorf("setting style_profile: %w", err)
	}
	res, err := db.Exec(`UPDATE workspace SET style_profile = ?,
		style_profile_updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		WHERE id = (SELECT id FROM workspace LIMIT 1)`, text)
	if err != nil {
		return fmt.Errorf("setting style_profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting style_profile: no workspace row exists")
	}
	return nil
}
