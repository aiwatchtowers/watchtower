-- +goose Up
-- Agent browser switches (#3215, spec
-- docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md §11, D11, S6).
-- projects.agent_browser: the workbench's switch, on by default, existing
-- workbenches included. agent_browser_settings: one row at most, the
-- workspace's "Agent browser in chats" for chats bound to no workbench; no
-- row = on. Writer of both: the CLI (`watchtower browser enable|disable`),
-- last write wins.
ALTER TABLE projects ADD COLUMN agent_browser INTEGER NOT NULL DEFAULT 1 CHECK (agent_browser IN (0,1));
CREATE TABLE agent_browser_settings (
    id    INTEGER PRIMARY KEY CHECK (id = 1),
    chats INTEGER NOT NULL DEFAULT 1 CHECK (chats IN (0,1))
);

-- +goose Down
DROP TABLE agent_browser_settings;
ALTER TABLE projects DROP COLUMN agent_browser;
