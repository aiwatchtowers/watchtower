# Lessons from the harnesses we added

What Copilot, OpenCode and Antigravity taught. Check each point against a live CLI before you design a new module. The checklist is [adding-a-harness.md](adding-a-harness.md).

## Lessons from Copilot

See [copilot-harness.md](copilot-harness.md).

- **A user-level hook file is shared.** It fires in every session of that CLI, ours or not: outside a Watchtower terminal each hook must do nothing, and a hook that fails must let the agent go on (`|| true` and a time limit). Own one file by name, replace only the shapes we shipped (keep the list, `earlierHookFiles`), and leave any other content alone with `harness.ErrHooksForeign`. Publish it with a hard link, not a rename: a file that another tool made meanwhile then wins.
- **A foreign harness can fire Claude's hooks.** Copilot also runs the hooks of a trusted folder's `.claude/settings.json`, so each event came twice. The module says so (`RunsForeignHooks`); the launch puts its row id in `WATCHTOWER_FOREIGN_HOOK_ROW`, and the other modules' handlers do nothing for that row. The CLI's own variable (`COPILOT_CLI`) is no such marker: a Claude Code session started from inside Copilot inherits it.
- **A session folder is no proof of a session.** Copilot makes it at startup, before any prompt, and then refuses to resume it. Find the file that only a real turn writes (`events.jsonl`).
- **Our own run mark decides resume.** The mark a hook leaves on the row (`agent_turns.since`, or a stored transcript path) comes before anything on disk: a home can be moved, not mounted or unreadable. The disk only answers for a row with no mark, and "could not read" is not "never ran".
- **The CLI has caches of its own.** Copilot keeps the tool lists of MCP servers on disk; session launches turn that off as LLM calls do (`COPILOT_MCP_TOOL_CACHE=false`). List the CLI's home before and after a run.
- **The app does not see the owner's shell variables.** A home set in a shell profile is known only to a login shell. Ask it once per launch, with a time limit, and print the value between two marks, since a profile can print too. No answer pins nothing. Inside one of our own sessions the variable is our pin, not the owner's choice, so ignore it there.

## Lessons from OpenCode

- **A plugin as the signal source** works for an agent with no shell hooks, but it can lose events, fail to load or be replaced by an update. It needs a "lost" state that holds every line, a mark of the run that does not depend on the plugin, and a capture for each tool name before the guard may trust it (`Caps.HookPlugin`, `Caps.Unguarded`, [adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md)).
- **A feed from an event log** (`sessionfeed.PulledFeed`) for an agent with no transcript file: the log is append only with a sequence number, a gap or a cut falls back to the agent's export, and the reader writes neither.
- **Pulled facet methods** (`agentlog.AnalyticsPuller`, `PulledFeed`, `sessionfeed.Dropper`): the host asks the module for data instead of reading files. The module bounds each pull in time and size, opens no transaction and writes nothing. For analytics the host (`agentlog.Scan`) stores each returned batch in its own short transaction, which compares that cursor's revision (`ApplyPulledBatch`).
- **A session without hooks that can add text** gets the board brief and the owner's session instructions only through its `SessionPreparer`: write `PrepareInput.Brief` to a file its own config names, as OpenCode does. When a hook can add text, implement `harness.BriefInjector`, as Antigravity does.

See [opencode-harness.md](opencode-harness.md).

## Lessons from Antigravity

See [agy-harness.md](agy-harness.md).

- **The harness may pick the conversation id.** Take it, with the transcript path, from the hooks, and move the row when it changes. Check what resume does with an unknown id: agy silently opens an empty conversation, so look for the stored transcript first and start fresh when it is gone. A resumed run may send no start hook at all.
- **Check each parity row with a test that names it.** The rows "launch with brief" and "the brief's folder list" were marked "same" while no hook gave the brief to agy: `-i` carries the launch prompt, which is another text.
- **No permission event means an open-tool-call hold.** A prompt no hook reports can be on screen while any tool call is open, so keep the Return of a typed line until none is (`terminal_sessions.agent_open_tools`), a subagent's calls too. Then decide what closes a call that sends no end event (denied, declined, interrupted, the process gone).
- **Hooks in a project file** fire for every run of the CLI in that folder. Each command does nothing without `WATCHTOWER_TERMINAL_SESSION_ID` and never fails the agent. Merge our entry beside the owner's, leave a malformed file alone, and remove only what we wrote.
- **Model calls may need a private root,** also when the CLI has no switch per call for MCP servers and history. When it cannot be made, refuse the call (`capability`): never use the owner's root or another provider.
- **On This Mac Only.** Keep the harness out of `config.DefaultFallbackPeers`, so ticked data never goes to it (`providers.TakesTicked`). Each Watchtower server the module starts must judge by the same config file: pass `--config` and `--workspace` on (`acpkit.ConfigScope`; a file-only server runs with `--folder-only` and needs neither), or let the server inherit `WATCHTOWER_CONFIG_PATH` from the session.
