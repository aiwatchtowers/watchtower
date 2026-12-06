-- +goose Up
-- Late echoes the hub owes a phone (#2573): a held phone line's later outcome
-- (went, failed, expired, cancelled, held for a new reason). The row is
-- written in the same transaction that removes the held line (or stores its
-- new reason), and goes once the processor has decided the echo (or refused
-- it for good), so a hub that stops in between, or a write that fails,
-- writes it on the next start or pass. A record has one owed echo at most
-- under a link (linked_at, ms; 0 = not known): a newer one replaces it. id
-- keeps the order and is never reused; echo is a SealLocal blob of the
-- action's identity and the outcome (no params).
CREATE TABLE late_echoes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    record_name TEXT NOT NULL,
    linked_at INTEGER NOT NULL,
    echo BLOB NOT NULL
);

-- +goose Down
DROP TABLE late_echoes;
