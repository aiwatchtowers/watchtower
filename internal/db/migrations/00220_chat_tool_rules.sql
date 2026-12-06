-- +goose Up
-- Chats with workbench parity (#2595, asks #2069, #2078): the owner's
-- "Allow always" rules for a chat's Claude Code built-ins. Edit covers Write
-- and NotebookEdit, Read covers Grep, Glob and LS. pattern is a Bash program
-- (plus its subcommand), an Edit workbench folder, a Read folder, a
-- WebFetch host or a Skill name (exact, ask #2119). Written only by an owner press (`actions approve --always`,
-- the phone's chat_action_answer) and removed by `watchtower chat-rules
-- remove`; UNIQUE + INSERT OR IGNORE make two presses one row.
CREATE TABLE IF NOT EXISTS chat_tool_rules (
    id         INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused: a stale Remove cannot hit a newer rule
    tool       TEXT NOT NULL CHECK (tool IN ('Bash','Edit','Read','WebFetch','Skill')),
    pattern    TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE (tool, pattern)
);

-- +goose Down
DROP TABLE IF EXISTS chat_tool_rules;
