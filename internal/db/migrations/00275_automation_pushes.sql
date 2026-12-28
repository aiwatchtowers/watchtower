-- +goose Up
-- automation_pushes (#3778): the queue of approved workbench recipes the app
-- pushes to the default branch of an In Git folder, one row per recipe path.
-- path has no foreign key: a deletion outlives its automation. recipe_text is
-- the exact approved bytes ('delete': the text that was deleted), and that text
-- is what goes out, never the file. generation rises on every enqueue, so a
-- push that ends late cannot settle a newer save. pushed and idle rows are
-- kept: pushed_blob and pushed_commit are what the app knows about main.
-- base_commit is the folder's HEAD when the text was approved: what main may
-- hold without being a change nobody was shown.
-- main_exact is 1 after Keep Mine: only pushed_blob may be replaced on main.
CREATE TABLE automation_pushes (
    path            TEXT PRIMARY KEY,
    workbench_id    INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    op              TEXT NOT NULL CHECK (op IN ('write','delete')),
    recipe_text     TEXT NOT NULL,
    state           TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','waiting_network','refused_hook','conflict','refused_remote','refused_setup','pushed','idle')),
    saved_here      INTEGER NOT NULL DEFAULT 0 CHECK (saved_here IN (0,1)),
    generation      INTEGER NOT NULL DEFAULT 1,
    pushed_blob     TEXT NOT NULL DEFAULT '',
    pushed_commit   TEXT NOT NULL DEFAULT '',
    base_commit     TEXT NOT NULL DEFAULT '',
    main_exact      INTEGER NOT NULL DEFAULT 0 CHECK (main_exact IN (0,1)),
    detail          TEXT NOT NULL DEFAULT '',
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT,
    synced          INTEGER NOT NULL DEFAULT 0 CHECK (synced IN (0,1)),
    notified_at     TEXT,
    queued_at       TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

-- +goose Down
DROP TABLE automation_pushes;
