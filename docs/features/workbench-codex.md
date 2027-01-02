# Workbench: Codex as the session agent

A workbench session can run Codex CLI instead of Claude Code, with the same brief, skill, MCP server, drift check, ask guard, states, report and resume. This note covers only what is different for Codex. The general rules for any agent are in [adding-a-harness.md](adding-a-harness.md). Use: [guide](../guide/features/workbench/codex.md). Spec: [Codex workbench agent](../superpowers/specs/2026-10-12-codex-workbench-agent-design.md) (§15 lists what shipped differently). Part of [workbench.md](workbench.md).

## Install and trust

- `watchtower integrate codex --workbench N [--remove]` copies the workbench skill into `.agents/skills` and adds its exclude line. It writes no MCP or hook settings into the folder: those are launch flags.
- Codex can import hooks from Claude's settings. The install removes our own commands from such a `.codex/hooks.json` or `.codex/config.toml`, keeps the owner's entries and comments, and never writes a file it cannot parse or edit in place.
- Hook trust goes through `codex app-server`: list the hooks, then one `config/batchWrite` of trusted hashes for our own session-flag hooks only. It has a 10 s budget, and the process group is killed on timeout. It never writes `projects.*` and never uses the flag that bypasses hook trust.
- **One trust key covers every folder.** For this reason no hook command names a workbench; each finds its row through `WATCHTOWER_TERMINAL_SESSION_ID` (`resolveCodexHookRow`). For the same reason `--remove` and a workbench delete leave the trust entries.
- **Keep event, group and position stable.** They are part of the trust key, and the hash covers the exact command and timeout. A change sends every install to **Repair install**. A dev build that trusts its own binary path un-trusts the release build until Repair.
- `integrate status --json` has a `codex` object (found, skill state, hooks trusted, trust error). It starts `codex app-server`, but only when Codex is found and the folder has our skill copy.

## Launch and resume

- `watchtower workbench launch-args --agent codex --workbench N --json` prints `{binary, path_prepend, args}`; exit 3 with `codex_not_found` when there is no Codex.
- The args switch off the startup update check (its notice takes Return as "Update now"), mount the MCP server with every tool approved, and pass the hooks. `env_vars` must name `WATCHTOWER_TERMINAL_SESSION_ID`, because Codex starts MCP servers with a filtered environment.
- Codex starts through `workbench codex-run`, which gives Watchtower an input channel besides the terminal. See [native delivery](workbench-native-delivery.md).
- The Desktop's login shell runs a fixed `eval` of `WATCHTOWER_CODEX_COMMAND` from the environment. Only `resume '<id>'` and the first prompt are appended: an option after `resume` would replace the root `-c` flags.
- A Codex row has no `agent_session_id` until its first SessionStart. Resume needs an id and a rollout file (`agent_transcript_path`, else a search under `$CODEX_HOME/sessions`). Without them the session starts anew and the id is cleared (`resetAgentSession`).
- `CODEX_HOME` comes from the login shell, like `PATH`, so trust, status and rollout lookup use the home that the launched Codex uses.

## Hooks and states

- The hook table is `codexHookSpecs` in `internal/harness/codex/session.go`. One Stop handler runs the drift check and the ask guard and records `waiting` only when both let the turn end, because Codex runs separate handlers at the same time.
- Codex has no StopFailure and no idle hook, and a failed turn fires no Stop. So the session host watches the rollout while the row reads `working` (`internal/sessionhost/codexwatch.go`, every 2 s) and writes the failed or interrupted turn through the hooks' own write path.
- A rollout that stays missing for 30 s, or that cannot be read, marks the row **Working · not watched** (`agent_watch_issue`) instead of a silent "Working". Any hook event clears the mark. The watch never stops on a failing database, because an attached app learns "watched" only when it launches or attaches.
- When the host does not watch a run (an older host, no database yet), the Desktop checks every 5 s with `workbench session-probe`: same writes, same limits.
- The PermissionRequest hook also fires when Codex's automatic reviewer decides. Codex's own terminal status (`internal/harness/codex/session_status.go`) says whether a dialog is really on screen; with an older Codex or host, only the hook counts.
- Rollouts are read plain or zstd-compressed (`rollout.Open`).

## Limits

- Only workbench sessions: no standalone or external-terminal Codex.
- Permission prompts are answered on the Mac only. While a hook holds the request, Codex hides its own prompt, so the phone hook stays off for it (`permission_wait` is false).
- A phone or Workchat line waits for the end of the turn: a form that Codex opens in the middle of a turn raises no state.
- There is no hook for work outside the bench; the skill text covers it (see [folders](workbench-folders.md)).

## Code and tests

- `internal/harness/codex` (`workbench_hooks.go`, `workbench_install.go`, `session.go`, `codexrun/`), `cmd/workbench_launch_args.go`, `cmd/workbench_hook_row.go`; payload fixtures in `cmd/testdata/codex_hooks`.
- The agent kind and its abilities: `internal/agentkind`, `internal/sessionagent/agent_capabilities.json`, and the Swift `AgentKind`.
