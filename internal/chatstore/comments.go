package chatstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/db"
)

// artifactCommentsTextTx reads ids — open comments of one artifact key of
// conv — and composes the owner message that sends them
// (ArtifactCommentMessage.compose over the key's current version), the
// comments in the given order. ErrNotFound when a comment or its version is
// missing; ErrInvalid when one is no longer open, the keys differ, or the
// version it was made on is not on the visible branch (the branch changed
// between the panel's read and the send).
func artifactCommentsTextTx(ctx context.Context, tx *sql.Tx, conv int64, ids []int64) (string, error) {
	items := make([]CommentItem, 0, len(ids))
	key := ""
	for _, id := range ids {
		var (
			k, status string
			version   int
			it        CommentItem
		)
		err := tx.QueryRow(`SELECT artifact_key, status, artifact_version, anchor_quote, anchor_heading, body FROM chat_artifact_comments
			WHERE id = ? AND conversation_id = ?`, id, conv).Scan(&k, &status, &version, &it.Quote, &it.Heading, &it.Body)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		if err != nil {
			return "", fmt.Errorf("reading artifact comment %d: %w", id, err)
		}
		if status != "open" || (key != "" && k != key) {
			return "", ErrInvalid
		}
		if err := commentVersionVisibleTx(ctx, tx, conv, k, version); err != nil {
			return "", err
		}
		key = k
		items = append(items, it)
	}
	current, err := db.CurrentChatArtifact(ctx, tx, conv, key)
	if err != nil {
		return "", err
	}
	if current == nil {
		return "", ErrNotFound
	}
	return ComposeArtifactComments(current.Title, key, current.Version, items), nil
}

// commentVersionVisibleTx refuses a comment whose version is not on the
// visible branch (ErrInvalid) or is gone (ErrNotFound).
func commentVersionVisibleTx(ctx context.Context, tx *sql.Tx, conv int64, key string, version int) error {
	var messageID int64
	err := tx.QueryRowContext(ctx, `SELECT message_id FROM chat_artifacts
		WHERE conversation_id = ? AND artifact_key = ? AND version = ?`, conv, key, version).Scan(&messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("reading version %d of artifact %q: %w", version, key, err)
	}
	visible, err := db.MessageOnVisibleBranch(ctx, tx, conv, messageID)
	if err != nil {
		return err
	}
	if !visible {
		return ErrInvalid
	}
	return nil
}

// markCommentsSentTx is ArtifactCommentQueries.markSent in the start
// transaction: exactly ids, each still open, become `sent` at the owner
// row's created_at. A comment that stopped being open meanwhile refuses the
// start.
func markCommentsSentTx(tx *sql.Tx, conv int64, ids []int64, at float64) error {
	for _, id := range ids {
		res, err := tx.Exec(`UPDATE chat_artifact_comments SET status = 'sent', sent_at = ?
			WHERE id = ? AND conversation_id = ? AND status = 'open'`, at, id, conv)
		if err != nil {
			return fmt.Errorf("marking artifact comment %d sent: %w", id, err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrInvalid
		}
	}
	return nil
}

func hasDuplicate(ids []int64) bool {
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if seen[id] || id <= 0 {
			return true
		}
		seen[id] = true
	}
	return false
}
