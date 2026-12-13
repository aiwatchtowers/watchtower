-- +goose Up
-- Agent browser (#2816, final review): the sign-in ask of browser_login is
-- owner-only like a grant ask. Its row makes IsBrowserGrantAsk match it, so
-- the Watchman chat refuses to answer it and the twin parks it.
CREATE TABLE browser_sign_ins (
    ask_id     INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS browser_sign_ins;
