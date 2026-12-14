package ai

// Claude in Chrome on the connect surface (agent connect spec §5.2, §10
// "Task 0 outcome" S1–S3). Checked with Claude Code 2.1.330.
const (
	// BrowserToolsToken allows every Claude in Chrome tool, the probe's
	// list_connected_browsers among them (S1, S3.argv).
	BrowserToolsToken = "mcp__claude-in-chrome__*"
	// BrowserNavigateTool is the tool the host guard hook watches (S2).
	BrowserNavigateTool = "mcp__claude-in-chrome__navigate"
	// BrowserDeniedTools are hidden from a browser run (S2's deny list):
	// browser_batch can nest navigate calls the hook does not see,
	// javascript_tool could set location, and the uploads have no place in
	// a connect run.
	BrowserDeniedTools = "mcp__claude-in-chrome__browser_batch,mcp__claude-in-chrome__javascript_tool," +
		"mcp__claude-in-chrome__file_upload,mcp__claude-in-chrome__upload_image"
	// BrowserGuardCommand is the watchtower verb the navigate hook runs
	// (cmd's `ai connect-guard`), one --host per allowed host.
	BrowserGuardCommand = "ai connect-guard"
)

// BrowserProbeTool is the probe turn's one allowed tool (S1): the run
// asks Claude in Chrome which browsers are connected, nothing else.
const BrowserProbeTool = "mcp__claude-in-chrome__list_connected_browsers"
