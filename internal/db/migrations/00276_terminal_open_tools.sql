-- +goose Up
-- terminal_sessions.agent_open_tools (#3033): the tool calls of the session's
-- agent that are open now, JSON {"<conversation id>": {"<step>": open time}},
-- times in agent_state_at format; NULL = none. An agent whose permission
-- dialog no hook reports may draw one for as long as a call is open, so a line
-- typed for the owner keeps its Return back then. Writers: the workbench hooks
-- of the main conversation and of its subagents, and the session host
-- (internal/db/terminal_open_tools.go).
ALTER TABLE terminal_sessions ADD COLUMN agent_open_tools TEXT;

-- +goose Down
ALTER TABLE terminal_sessions DROP COLUMN agent_open_tools;
