# Workbench: methodology, skills and hook commands

What a workbench's agents are told to do and which checks hold them: the methodology preset, the two checks, the installed skills with their on-demand sections, and the hook commands. Contracts PROJ-04 (install), PROJ-13 (ask guard) and PROJ-14 (finish check) in [docs/inventory/workbench.md](../inventory/workbench.md). Use: [guide](../guide/features/workbench/methodology.md). Spec: [configurable methodology](../superpowers/specs/2026-10-15-workbench-configurable-methodology-design.md). Part of [workbench.md](workbench.md).

## Settings and who wins

- Three settings: preset (`watchtower-flow`, `none`), ask guard (`strict`, `soft`, `off`) and finish check (`on`, `off`).
- Order: the owner's personal setting (`projects.methodology_preset`, `projects.ask_guard_mode`, `projects.finish_check`; NULL is unset), then the folder's `.watchtower/workflow.md`, then the default (`watchtower-flow`, `strict`, `on`).
- **The folder file sets only the preset.** Its `ask_guard` and `finish_check` keys are parsed and ignored, and every surface says so (`Effective.FileIgnored`). Repository content must never weaken a check: a clone, a pulled branch or an agent's own edit would do it.
- `internal/workbenchmethod` resolves all three. A hook or brief in a session reads that session's folder, so a worktree reads its own copy. A database failure or a malformed session variable resolves to strict and on.
- The file is read up to 64 KiB and never through a symlink. A refused file changes nothing, and the brief says why.
- Writer: `watchtower workbench methodology <id> [--preset …] [--ask-guard …] [--finish-check …] [--clear] [--create-file] [--json]`. The checks are refused under an agent's markers and otherwise need the owner's confirm in the running Desktop (AGENT-07). The value `file` drops one setting. The Desktop (**Project Setup… → Workflow**) writes only through this command.
- A workbench that is still marked `methodology_carry_pending` once gets its file's weaker checks copied into the owner's settings (`CarryOverFileChecks`). Only the owner's processes do it, never one under an agent.

## In the session

- **Brief.** A reserved slot of at most 1,400 characters: the `Checks:` line when a check is not at its default, the ignored keys, a preset mismatch, then the file's body up to 1,200 characters, else a pointer. Every body line is quoted with `| ` inside a fence that calls it data, so it cannot pass for a line of the brief.
- **Ask guard modes.** With the guard and the finish check both off, the Stop hook returns before any model call. `soft` raises a question for the owner only in a Watchtower terminal session and only while the Desktop runs. See [asks](workbench-asks.md).
- **Mismatch.** The brief names `workbench resync` when the installed preset skill does not match the setting. An edited preset skill is kept; the owner deletes it.

## Skills

- The installed core is `watchtower-workbench`. The preset `watchtower-flow` is a second skill, installed unless the preset is `none`. `watchtower-browser` is for the agent browser. Sources: `internal/devpack/workbenchskill`. An edited copy is kept, an unedited older copy is upgraded by its digest (DEV-04).
- **The core is small on purpose.** Claude Code inserts an invoked skill body again after every compaction. So the body holds the hard rules and one pointer per section, at most 14,000 characters (`TestWorkbenchSkill_CoreSizeBudget`, `TestWorkbenchSkill_CoreKeepsHardRules`).
- The full sections are in `internal/devpack/workbenchguide/watchtower-workbench.md`. That file is embedded, never installed; `load_skill` with `section` serves it by top-level `## ` heading. `internal/devpack/workbench_on_demand_test.go` keeps the pointers and the guide in step.
- When a section cannot be loaded (no MCP server, or one started before an app update), the agent says so and follows the core.
- **Tool descriptions.** A chat bound to a workbench never loads the skill. A tool mounted there keeps its hard facts (limits, refusals, field meanings) in its own description; only method may live in the skill.
- `TestToolSchemasUnchanged` compares every tool's input schema with `cmd/testdata/tool_schemas.golden.json`, descriptions left out. It has no update flag: edit the golden by hand.

## Hook commands

- `watchtower workbench hook --agent <id> <event> [--workbench N]` (`cmd/workbench_hook.go`) runs any hook for any agent. An unknown agent, event or flag is one line on stderr and exit 0, and nothing is read or written.
- Claude Code and Codex installs still write the older per-verb lines (`workbench session-state --workbench N`, …). They are aliases to the same handlers, matched by their own shape (`LegacyHookCommands()`), never guessed. Goldens: `cmd/testdata/hook_legacy`.
- Do not switch the installed lines without the owner's approval: a guard asserts them, the Desktop's `WorkbenchInstallCheck` looks for them, and Codex trust hashes the exact text, so every install would need Repair.

## Limits

- `workbench_info` and the brief's mismatch check read the workbench folder's file, not the worktree's.
- A worktree's own skill copies follow a preset change at its next install.
- The `cmd` test binary pins `--config` to a temporary home in `TestMain`, so tests never read the developer's settings.
