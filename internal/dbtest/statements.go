// Package dbtest is database test support that needs no production code of
// internal/db.
package dbtest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"

	"watchtower/internal/sqlcipher"
)

// OpenWatched opens the database file at path on one connection and calls
// onStatement with the context and the text of every statement that reaches
// the driver: a call without a context arrives with context.Background().
func OpenWatched(t *testing.T, path string, onStatement func(ctx context.Context, query string)) *sql.DB {
	t.Helper()
	d := sql.OpenDB(watchedConnector{&sqlcipher.Connector{Path: "file:" + path, Params: "mode=rw"}, onStatement})
	d.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

type watchedConnector struct {
	driver.Connector
	onStatement func(context.Context, string)
}

func (c watchedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return watchedConn{conn, c.onStatement}, nil
}

// watchedConn offers only Prepare and BeginTx, so every statement passes
// through PrepareContext with the context of its call.
type watchedConn struct {
	driver.Conn
	onStatement func(context.Context, string)
}

func (c watchedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.onStatement(ctx, query)
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c watchedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}
