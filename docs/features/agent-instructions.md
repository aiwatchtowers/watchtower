# Agent instructions

The owner's standing directions as plain text: what every workbench agent gets at the start, what it gets when it takes a target, and what every AI chat follows. The owner writes them; the model can only propose a change through the [agent coach](agent-coach.md).

Specs: `docs/superpowers/specs/2026-10-17-agent-instructions-design.md`, `docs/superpowers/specs/2026-10-23-chat-owner-instructions-design.md`. Contracts: PROJ-22 ([inventory](../inventory/workbench.md)), DEV-06 (the `procedure` key). Guide: [instructions](../guide/features/workbench/instructions.md).

## The texts and who gets them

| Text | Stored in | Reaches |
|---|---|---|
| Session, global | `owner_instructions` scope `session` | the brief of every new workbench session, and every AI chat |
| Session, one workbench | `projects.session_instructions` | that workbench's briefs only |
| Procedure, global | `owner_instructions` scope `procedure` | `update_target`'s result |
| Procedure, one workbench | `projects.target_procedure` | `update_target`'s result there |
| Chat | `owner_instructions` scope `chat` | every AI chat |

- Each text has at most `MaxRunes` = 1000 runes, surrounding space not counted.
- The agent has no tool to read or change them, and nothing lands in the workbench folder.
- They are injected as instructions on purpose, not fenced as data: they are the owner's words.

`internal/instructions` validates and renders them (`BriefSlot`, `Procedure`, `ChatSlot`), so the brief, `update_target`, the chats and Preview share one code path. DB access: `internal/db/instructions.go`.

## Delivery

- **Brief** (`cmd/workbench_brief.go`). The slot comes after the board rules and folder rules, for Claude Code, Codex (its hook prints the brief) and OpenCode (a file of its session, `sessions/<row>/opencode/workbench-brief.md`).
- The brief's cap is `briefMaxCharsFor(slot)`: 4000 plus the slot. So the board, comments and asks keep their room, and the slot is never cut to a pointer.
- An edit applies from the next new session. An OpenCode session also gets it on a resume, because every start and resume writes its file again.
- **Taking a target** (`internal/tools/workbench_targets.go`). `update_target` returns `procedure` on every call whose `status` is `in_progress`, also for a target already there, for a group, and for a move into an `in_progress` column. Never for another status, and not when both texts are empty. It is read at call time, so an edit reaches running sessions.
- `create_targets` never returns it. A drag on the board or a phone's status change delivers nothing by itself.
- **Chats.** The main chat gets `ChatSlot` in `chat.BuildSystemPrompt`, after the app rules. Embedded chats run `ai query --owner-instructions` (a bare flag; Go reads the text). Setup assistants get nothing. Workbench texts and procedures never reach a chat. A warm session keeps its prompt, so an edit applies from the next conversation.

## Remember

A chat message that starts with `remember:`, `remember this:` or `запомни:` is stored word for word in the chat text. No model is involved. The Swift and Go parsers share the fixture `internal/instructions/testdata/remember_cases.json`.

- `watchtower instructions remember --conversation --message --stdin` writes it, and the ledger `instruction_chat_lines` keeps the line, its conversation and its message.
- The chat shows "Remembered for all chats" with **Undo** (`forget <id>`) and **Open in Settings**. When Settings has changed the line since, `forget` answers `removed: false` and the mark says so.
- Over `MaxRunes` nothing is written.

Code: `RememberCenter`, `RememberMarkView`.

## CLI

Every write goes through `watchtower instructions` (`cmd/instructions.go`), except that `watchtower coach accept <id>` writes an accepted proposal, only on the owner's Accept ([agent-coach.md](agent-coach.md), PROJ-22). Text comes on stdin, never in argv.

- `show [--workbench N] --json`: `ok`, `limit`, `global{session,procedure,chat}`, `workbench{…}` (null without the flag), `chat_lines`, `suggestions[]`.
- `set --field session|procedure|chat [--workbench N] --stdin`; an empty text clears it.
- `preview [--workbench N] --json`: `brief_slot`, `procedure`, `chat_slot`. The Preview sheet shows these, so Swift holds no copy of the format.
- `remember` (`outcome`, `line_id`), `forget` (`removed`).
- `suggestion add|dismiss <id>` for old suggestions (below).
- A failure with `--json` prints `{"ok":false,"error":…}`, with a `code` for the chat verbs, and exits non-zero.

## Desktop

- **Settings → Profile → Instructions** (`InstructionsSettingsSection`): "For chats and agents", "Only in chats" with the lines added from chats and **Open chat**, "Target procedure", and the preview (`InstructionsPreviewSheet`).
- **Workbench ⋯ → Project Setup…** (`ProjectSetupScreen`): **Your instructions — this workbench**, the global text above each field. They load apart from the methodology state, so a failure there never hides them. The folder's `.watchtower/workflow.md` is the team's rules, a different thing.
- Each field is an `InstructionFieldBlock`: counter, its own **Save**, and a `CoachPointer` line that opens the coach's proposals in Analytics.

## Old suggestions

The coach proposes changes now. `instruction_suggestions` keeps the rows of an earlier daily miner:

- `coach.ImportSuggestions` folds the open ones into the coach once, in `coach run`. `moved_to` is NULL, a coach proposal id, or `-1` (retired at the fold).
- A moved row is decided only in the coach: `suggestion add|dismiss` refuses it (`db.ErrSuggestionMoved`). Nothing in the app shows these rows.
- The miner (`internal/instructions/suggest.go`) is run by its tests only.

## Limits

- No per-target texts, variables, structured rule list or phone sync.
- Remember works in chats only.

## Tests

`cmd/workbench_brief_instructions_test.go`, `internal/tools/workbench_targets_procedure_test.go`, `internal/instructions/*_test.go`; `TestProj22_RememberWritesOwnerWordsVerbatim`, `TestProj22_WorkbenchTextsNeverInChatSlot`; Desktop `OwnerInstructionsStateTests`, `WorkbenchCLIInstructionsTests`, `WorkbenchInstructionsViewModelTests`.
