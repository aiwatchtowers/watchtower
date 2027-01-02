# Folder tools of a harness

How a harness gets `ReadFolder: folder_tools`: Watchtower's own `folder_list`, `folder_search` and `folder_read` instead of the CLI's file tools. What the tools show and their known limits are in [adding-a-harness.md](adding-a-harness.md), "Reading a folder".

## The server

One `watchtower mcp` per folder turn, with one of two command lines and `--ready-file <path>`. Any other flag of `mcp` itself is refused by name (`checkMCPFolderFlags`, `cmd/mcp_folder.go`); the global flags (`--config`, `--workspace`, `--provider`, `--verbose`) are not checked and mount no tool:

- `mcp --read-folder <folder> --db-path <db>`: the folder tools and Watchtower's read-only tools. No write tool, no proposal, no Quick Connection.
- `mcp --read-folder <folder> --folder-only`: the folder tools alone, with no config and no database (the spec reviewer, and any call with `NoMCP` or without a database).

## Switching it on

1. `NewQuerier` and `NewAgentClient` honour `Options.ReadFolder` and `NoMCP`; `MaxTurns` is `NewAgentClient`'s alone. The modules pass the folder on with their client's `SetReadFolder`. A folder call then has exactly one MCP server entry, one of the two above (`acpkit.ToolServerArgs`); it leaves the caller's extra server flags (`SetMCPArgs`) out, uses no gate and no kept session, and does not start the CLI in the folder, so the folder's own config and instructions are not loaded.
2. The CLI's own file, shell and web tools stay closed, as in every call.
3. Pass `--ready-file` to the server. It creates the file at the MCP handshake and holds a lock on it while it serves. At the end of the turn, **before** the agent is closed (closing it ends the server too), call `acpkit.ToolServerAlive(readyFile)`. `ErrToolsNotStarted`, `ErrToolsStopped` and a check that failed each make the turn a `transport` failure, never an answer; `acpkit.ToolsLost(err, "<product name>")` is its text for the owner. The first failure of the turn stays its reason. The check sees that moment only: a server that died and was started again passes.
4. Set `ReadFolder: caps.ReadFolderFolderTools` and run `make gen-agents`, then regenerate `ai_models_capabilities.json` ([adding-a-harness.md](adding-a-harness.md), "An LLM transport"). The Desktop, the router and `ai query --read-folder` read the capability, so they need no change.
5. The suite's cell `llm/stream/read-folder` must pass; a harness without the capability lists it in its conformance row as unsupported, with the reason.
6. Write the module's `folder_test.go` after those of `internal/harness/opencode/`, `internal/harness/copilot/` and `internal/harness/agy/`: the one server entry with and without a database, tools that never started or died on the way (`TestOpencodeFolder_ToolsMustLiveToTheEnd`, `TestCopilotFolder_ToolsMustLiveToTheEnd`, `TestAgyFolder_ToolsMustLiveToTheEnd`), the first failure, the call's profile. `TestSpecReviewModuleClient` checks the spec reviewer's options.
7. **The live tests.** Add `folderlive_test.go` with two tests. Both start the real CLI and are skipped unless the variable names the harness: `WATCHTOWER_LIVE_FOLDER=<id> go test ./internal/harness/<id> -run TestFolderLive -v -count=1 -timeout 45m`.
   - `TestFolderLive_ServerLifetime` over `acpkittest.NewFolderLive`: does the CLI keep an MCP server until its process ends? Step 3 rests on that. Copilot's and agy's run on the owner's account, OpenCode's signed out against a local stub model.
   - `TestFolderLive_Turn` over `acpkittest.FolderTurns`, whole turns through the module's client on a throw-away repository, on the owner's account. A call of any tool but the three fails every turn. `files`: the answer has all four marker words spread over one page of the full 16 KB, so a cut in the middle shows too; an ignored file and a link leading out are refused, and their text is in no tool result the client got and not in the answer; a call too many fails it. `short`: a turn without a tool call. `long`: several calls and a long answer, the server alive at its end. `cancelled`: a cancel is reported as one, and neither the CLI nor the server is left.

   Keep `ReadFolderNone` until both have passed:

   | Outcome | What follows |
   |---|---|
   | Both pass | Switch the harness on (step 4) |
   | The CLI ends the server before the turn is over | Step 3 would fail good turns: stop the wiring and change the check first |
   | The CLI cuts the 16 KB result | Lower `foldertools.MaxResultBytes` to what arrives whole on every CLI, then run again |
   | The text of a forbidden file comes back | No merge until the cause is fixed |
   | The CLI is not signed in, or the run cannot be done | The code may merge with `none`; the task stays open |
