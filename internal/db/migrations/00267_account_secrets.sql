-- +goose Up
-- Sign-ins of the connected accounts, each sealed under a key derived from
-- the database key (#994, internal/db/secrets.go). No foreign key: accounts
-- live in several tables. No CHECK on kind: a new connector needs no rebuild.
CREATE TABLE account_secrets (
    kind       TEXT    NOT NULL,
    account_id INTEGER NOT NULL,
    sealed     BLOB    NOT NULL,
    updated_at TEXT    NOT NULL,  -- UTC, milliseconds
    PRIMARY KEY (kind, account_id)
);

-- +goose Down
DROP TABLE account_secrets;
