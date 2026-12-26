-- +goose Up
-- Always-on hub (AOH) sticky watermark void, #3122 (AOH-04, owner ask
-- #2682: a voided watermark stays void until this host holds the lease
-- again and processes the window itself). A new table only, created
-- idempotently, so the drift repair can replay the file.

-- handback_watermarks: per projection key (a projected account row,
-- json_array(id), or the workspace row, '[]') what this host knows a peer
-- has of its watermarks, and whether a fence void took a change of them.
--   safe: a JSON object, column -> the furthest value a peer has: merged
--     (ProjectCursors' order) from every projection row this host shipped
--     (Ship's mark) and every one it applied from a peer (ProjectCursors).
--   voided_at: '' or the cut-off of the first fence void of the key not
--     rewound yet. While set, Pack ships nothing of the key; the host runner
--     rewinds the key's watermarks to safe (journal.RewindVoidedWatermarks)
--     before its gate opens under the regained lease, and clears it.
-- Account columns as in handback_log, for the account purge.
CREATE TABLE IF NOT EXISTS handback_watermarks (
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    safe           TEXT NOT NULL DEFAULT '{}',
    voided_at      TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (tbl, nkey)
);

-- +goose Down
DROP TABLE IF EXISTS handback_watermarks;
