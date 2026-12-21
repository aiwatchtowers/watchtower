package db

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"watchtower/internal/dbfile"
	"watchtower/internal/sqlcipher"
)

// The Stage 3 seam (spec §6.2 steps 2–3): copy a database into a new
// encrypted file and check the copy before anything replaces the original.

// ExportEncrypted copies the main database of src into the new file
// dstPath, encrypted with key: ATTACH with the path and the key bound as
// parameters (the key as the raw x'<hex>' literal, never formatted into the
// SQL), sqlcipher_export, the user_version copied, DETACH. dstPath must not
// exist yet (a left-over file from an interrupted export is the caller's to
// remove). src must not be inside a transaction: SQLite refuses ATTACH there.
func ExportEncrypted(ctx context.Context, src *sql.Conn, dstPath string, key []byte) (err error) {
	if len(key) != sqlcipher.KeyLen {
		return fmt.Errorf("export key is %d bytes, want %d", len(key), sqlcipher.KeyLen)
	}
	if state, err := dbfile.Classify(dstPath); err != nil {
		return err
	} else if state != dbfile.Absent {
		return fmt.Errorf("export destination %s already exists", dstPath)
	}

	lit := make([]byte, 0, 3+2*len(key))
	lit = append(lit, 'x', '\'')
	lit = hex.AppendEncode(lit, key)
	lit = append(lit, '\'')
	defer clear(lit)

	if _, err := src.ExecContext(ctx, `ATTACH DATABASE ? AS dst KEY ?`, dstPath, lit); err != nil {
		return fmt.Errorf("attaching the export file: %w", err)
	}
	defer func() {
		if _, derr := src.ExecContext(context.WithoutCancel(ctx), `DETACH DATABASE dst`); derr != nil {
			err = errors.Join(err, fmt.Errorf("detaching the export file: %w", derr))
		}
	}()
	if _, err := src.ExecContext(ctx, `SELECT sqlcipher_export('dst')`); err != nil {
		return fmt.Errorf("exporting: %w", err)
	}
	var userVersion int64
	if err := src.QueryRowContext(ctx, `PRAGMA main.user_version`).Scan(&userVersion); err != nil {
		return fmt.Errorf("reading user_version: %w", err)
	}
	if _, err := src.ExecContext(ctx, fmt.Sprintf(`PRAGMA dst.user_version = %d`, userVersion)); err != nil {
		return fmt.Errorf("copying user_version: %w", err)
	}
	return nil
}

// verifyCountTables are the big tables whose row counts VerifyCopy
// compares, each where it exists.
var verifyCountTables = []string{"messages", "chat_messages", "workbench_targets", "memory_nodes"}

// VerifyCopy checks that dst, an encrypted copy, holds what src holds:
// PRAGMA cipher_integrity_check and quick_check pass on dst, and both have
// the same goose max version, the same sqlite_master row count and the same
// count(*) on verifyCountTables (whichever exist in either).
func VerifyCopy(ctx context.Context, src, dst *sql.Conn) error {
	if err := cipherIntegrity(ctx, dst); err != nil {
		return err
	}
	var quick string
	if err := dst.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&quick); err != nil {
		return fmt.Errorf("copy quick_check: %w", err)
	}
	if quick != "ok" {
		return fmt.Errorf("copy quick_check: %s", quick)
	}

	checks := []copyCheck{
		{"goose max version", gooseMaxVersion},
		{"sqlite_master count", func(ctx context.Context, c *sql.Conn) (string, error) {
			return scanString(ctx, c, `SELECT count(*) FROM sqlite_master`)
		}},
	}
	for _, table := range verifyCountTables {
		checks = append(checks, copyCheck{table + " count", func(ctx context.Context, c *sql.Conn) (string, error) {
			return tableCount(ctx, c, table)
		}})
	}
	for _, ch := range checks {
		a, err := ch.read(ctx, src)
		if err != nil {
			return fmt.Errorf("source %s: %w", ch.what, err)
		}
		b, err := ch.read(ctx, dst)
		if err != nil {
			return fmt.Errorf("copy %s: %w", ch.what, err)
		}
		if a != b {
			return fmt.Errorf("copy differs: %s is %s, source has %s", ch.what, b, a)
		}
	}
	return nil
}

// copyCheck is one value VerifyCopy reads from both databases.
type copyCheck struct {
	what string
	read func(context.Context, *sql.Conn) (string, error)
}

// cipherIntegrity runs PRAGMA cipher_integrity_check, which returns a row
// per problem and none when every page's MAC holds.
func cipherIntegrity(ctx context.Context, c *sql.Conn) error {
	rows, err := c.QueryContext(ctx, `PRAGMA cipher_integrity_check`)
	if err != nil {
		return fmt.Errorf("copy cipher_integrity_check: %w", err)
	}
	defer rows.Close()
	var problems []error
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return fmt.Errorf("copy cipher_integrity_check: %w", err)
		}
		problems = append(problems, errors.New(p))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("copy cipher_integrity_check: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("copy cipher_integrity_check: %w", errors.Join(problems...))
	}
	return nil
}

func scanString(ctx context.Context, c *sql.Conn, q string, args ...any) (string, error) {
	var v sql.NullString
	if err := c.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
		return "", err
	}
	if !v.Valid {
		return "NULL", nil
	}
	return v.String, nil
}

func copyHasTable(ctx context.Context, c *sql.Conn, table string) (bool, error) {
	var ok bool
	err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, table).Scan(&ok)
	return ok, err
}

// gooseMaxVersion is the highest applied goose version, "none" without the
// table.
func gooseMaxVersion(ctx context.Context, c *sql.Conn) (string, error) {
	ok, err := copyHasTable(ctx, c, "goose_db_version")
	if err != nil || !ok {
		return "none", err
	}
	return scanString(ctx, c, `SELECT max(version_id) FROM goose_db_version WHERE is_applied = 1`)
}

// tableCount is table's row count, "absent" without the table. table is one
// of verifyCountTables, never input.
func tableCount(ctx context.Context, c *sql.Conn, table string) (string, error) {
	ok, err := copyHasTable(ctx, c, table)
	if err != nil || !ok {
		return "absent", err
	}
	return scanString(ctx, c, `SELECT count(*) FROM "`+table+`"`)
}
