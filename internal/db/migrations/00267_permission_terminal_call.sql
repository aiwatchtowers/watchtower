-- +goose Up
-- permission_requests.terminal_call_id (#3700): the tool_use_id of a call whose
-- dialog Claude Code draws itself and only the terminal can answer (the
-- computer-use MCP tools' request_access and request_full_control); '' = an
-- ordinary permission prompt, which the PermissionRequest hook waits on. Writer:
-- the session state hooks (internal/db/terminal_dialogs.go). No client offers
-- Allow or Deny for a row that has it.
ALTER TABLE permission_requests ADD COLUMN terminal_call_id TEXT NOT NULL DEFAULT '';
-- terminal_agent_id: the subagent that made that call, '' = the main agent (or an
-- ordinary prompt). A Stop leaves the dialog of a subagent that works on.
ALTER TABLE permission_requests ADD COLUMN terminal_agent_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_permission_requests_terminal_call
    ON permission_requests(terminal_session_id, terminal_call_id) WHERE terminal_call_id <> '';

-- +goose Down
DROP INDEX idx_permission_requests_terminal_call;
ALTER TABLE permission_requests DROP COLUMN terminal_agent_id;
ALTER TABLE permission_requests DROP COLUMN terminal_call_id;
