# Inbox cards with a layout

An automation's Inbox card can carry a layout made of blocks (headings, lists, tables, buttons) instead of Markdown. A card can also be **living**: one card that each run rewrites. This note covers the block document, the script calls, living cards, the press address, the Task button and the editor's **Look** step. Design: [2026-11-03-inbox-builder-a-blocks-look-design.md](../superpowers/specs/2026-11-03-inbox-builder-a-blocks-look-design.md). User guide: [automations-card-look.md](../guide/features/automations-card-look.md) and [automations-inbox-buttons.md](../guide/features/automations-inbox-buttons.md). Folders and the Needs approval and Waiting for me cards are in [inbox-folders.md](inbox-folders.md); the feed that serves cards is in [inbox-core.md](inbox-core.md).

## The block document

- The Go package `internal/automations/blocks` validates a document and gives its canonical form, plain text, content hash and flattened action list. It never imports `automations`: permission checks come in through `Options.AllowKind`. `ValidateAction` is the one grammar for card actions and block actions.
- Stored form: `{"v": 1, "blocks": [...]}` in Go's canonical bytes (defaults written out, fixed key order, no unknown key). Go writes only version 1. A reader that meets a higher version shows the plain text and "This card needs a newer Watchtower".
- Blocks: `heading`, `text`, `list`, `table`, `person`, `metrics`, `link`, `actions`. They do not nest.
- `tone` is one of `neutral`, `info`, `success`, `warning`, `danger`, `accent`. The script computes it per row; there is no condition language.
- **Caps** (`limits.go`): 40 blocks; 500 list and table rows in all, 200 per list, 100 per table; 50 actions in the flattened list, the card's own included; 128 KB canonical (`MaxBlocksBytes`); 16 KB per `text` block. A refusal is a `ValidationError` that names the path, for example `output.inbox(): blocks[2].rows[0] has 4 cells; the table has 3 columns`.
- A list row may have a `ref {kind, id}`: `inbox_item`, `track`, `idea`, and, only from a built-in automation, `reminder` and `action`. `plan_item` exists only in the hub's own projection, never in a script. This package checks the shape only; what a ref does is in [inbox-folders.md](inbox-folders.md).

**Dual path.** `internal/automations/blocks/testdata/blocks_cases.json` pins Go and Swift to the same canonical form, plain text, action order, hash and messages. Go alone writes it (`go test ./internal/automations/blocks -update`). `ArtifactBlocksTests` (Kit) and `ArtifactFixtureParityTests` (Desktop) read it. Samples for Swift only are in `WatchtowerKit/Tests/Fixtures/artifact_samples.json`.

## Script calls and the recipe

- `output.inbox({title, body? | blocks?, key?, folder?, priority?, link?, actions?})`. `body` and `blocks` exclude each other. With blocks, `body` is filled with their plain text (up to 64 KB), so search, Home, notifications and copy work without knowing blocks.
- Another module adds a field through `RegisterInboxField`; `folder` comes that way from `DefaultModules`. A field with no hook is refused.
- `artifacts: feed | living` in the frontmatter, `feed` by default. Only `living` enters `approval_hash`, so the hash of every other recipe does not change.
- `living` needs `outputs: [inbox]` and `concurrency: 1` (`serialRunReasons`, AUTO-05). Each `output.inbox` then needs a `key` of 1 to 200 characters without control characters. In a feed recipe `key` is refused.
- `output.remove({key})` works for living cards only. Like every output it is buffered and lands only when the run succeeds (AUTO-04). The later write of a key in a run wins; removing a missing key does nothing; a dry run only journals it.
- A run makes at most 50 outputs (`MaxOutputsPerRun`), so a run writes at most 50 living cards.
- The shipped `create-automation` skill teaches this to the authoring chat: it never names blocks to the owner and calls `draft_automation` after every change of the look.

## Living cards

`automation_outputs` holds `blocks_json` (`''` means Markdown), `output_key` (NULL means a feed card), `content_hash`, `written_at` and `changed_at`. A partial unique index covers the key.

- **The rule** (`commitRunTx`, in the run's one finish transaction): a new key inserts a row. An existing key keeps its `id` and `created_at` and takes the new content, `run_id` and `written_at`.
- **Only a different `content_hash` is news.** It moves `changed_at` and clears the read, done, dismissed and pressed state. A rewrite with the same hash moves only `written_at`: no unread count, no Home entry, no notice.
- Readers order by `changed_at`. The line "Updated … ago" comes from `written_at`.
- **Owner marks apply to the version on screen.** Go is the only writer (`db.MarkOutputReadTx`, `MarkOutputDoneTx`, `DismissOutputTx`, behind `inbox.act` for the Mac and the phone). Each has `content_hash = ?` in its `WHERE`. `inbox.act` answers `already` for a repeat on the same version, `changed` for another version or a card closed in another way, and `not_found` for a removed card. The client then reads again and never clears the card on its own. `internal/inboxfeed/testdata/inbox_writes.json` pins the rows.

## Pressing a button on a card that may change

- A button's address is its index in the **flattened action list**: the card's own actions first, then block actions in document order. Go (`blocks.FlattenActions`, `db.FlattenStoredInboxActions`) and Swift (`ArtifactDocument.flattenedActions(cardActions:)`) must keep the same order; the fixture pins it.
- A card takes one press (`pressed_at`), until its content changes.
- `automations reply --output <id> --action <index> --content-hash <hash>` refuses an old version with `ErrOutputChanged` ("This card changed — look again") and queues nothing. Without the flag the version is not checked.
- The reply run carries the checked hash. If the card changed or was removed before the script starts, the executor ends the run `cancelled` and runs nothing.

## The Task button

A `target` action proposes a task, which the owner approves in the approval card.

- Recipe: `{label, target: {title, intent?, parent?}}` with a title up to 200 and an intent up to 1000 characters. It needs `outputs: [target]`; `data` is refused.
- **The press** of both apps goes through `inbox.act` in the hub; `pressTarget` (`internal/inboxfeed`) records one pending `create_target` proposal and never approves it. `actions propose --tool create_target --surface inbox` does the same from the CLI; the Desktop uses it only in tests, through `InboxTargetPress`, which must build the same arguments and context id as `pressTarget`.
- The context id is `<output id>:<flattened index>:<action hash>` (`blocks.ActionHash`). When a rewrite changes the button or moves another one to its index, the new button finds no proposal and is idle.
- `create_target` on the `inbox` surface is never trusted and never runs by itself. `parent_id` is accepted only there (`Tool.ValidateBinding`). The parent must exist, be personal and be open, both at the proposal and at the apply.
- **One task per proposal** (AGENT-05): the partial unique index `idx_targets_action_source` with `db.CreateTargetForAction` (insert or return), and one open proposal per button (`idx_agent_actions_open_context`). While the button's task exists, a new proposal is refused.
- A refusal because the button already has a proposal or a task is not an error: `inbox.act` answers `already` and the client reads again. The CLI ends with code **3** for the same cases.
- **States** (`ArtifactTargetButtonState`): idle, waiting for approval, creating, stuck, created, failed, propose error. A proposal is stuck when it is still `approved` or `executing` 2 minutes after `decided_at` and nothing works on it. Nothing sweeps such rows; **Try again** runs `actions apply` (with `--force` when needed) on the same row.

## Drawing

- The model is Foundation-only, in the Kit's `WatchtowerDesign` (`ArtifactBlocks.swift`, `ArtifactActionHash.swift`), so the Mac and the phone decode the same JSON. `ArtifactDocument.decode` gives no document, a document, an unsupported version or an unreadable one.
- **Mac:** `ArtifactView` in `WatchtowerDesktop/Sources/DesignKit/Artifacts/`. `ArtifactEnvironment` injects Markdown, avatars, presses, button states and the ref hooks. `InboxArtifactCard` draws the blocks, else the Markdown body, else the plain text with the unsupported or unreadable line.
- **Phone:** `PhoneArtifactView` in `WatchtowerMobile/Sources/DesignSystem/Artifacts/` draws the same document from phone parts.
- **No image URL anywhere in a card.** Avatars come from the local `users` table, else initials, with no network call.
- In preview mode every button is disabled ("Buttons work in the Inbox").

## The Look step in the editor

- The draft column has the steps **What it collects**, **Look** and **When it runs** (`AutomationEditorStep`, kept per editor in `AutomationEditorCenter`). `AppState.openAutomationEditor(_:step:)` opens one directly.
- `AutomationLookPreviewModel` shows the newest result for the exact text on screen: the chat's cached `draft_automation` result or the owner's own **Dry run**.
- The owner's Dry run is `watchtower automations preview --stdin --json`. It runs the same evaluation as `draft_automation`, writes nothing, and is refused under every agent marker (AUTO-06, AUTO-12). **Stop** ends the process.
- **Warning about an AI step:** `validate --json` returns `adds_llm` when the text has more `llm(` call sites than the confirmed text, or a new `llm:` permission. A new recipe counts any of them. The footer then shows `AutomationDraftFooter.aiStepLine` on every step.

## Limits

- No nesting, chart block, template language or editing by hand in the preview.
- A living card keeps no earlier versions.
- A primitive that calls the model (`brief.compose`, `plan.compose`) does nothing in a dry run, so its part is missing in the preview. Read primitives do run.

## Contracts

AUTO-02, AUTO-04, AUTO-05, AUTO-06 and AUTO-12 in `docs/inventory/automations.md`, AGENT-05 in `docs/inventory/agent-actions.md`, STRIP-01 in `docs/inventory/reaction-commands.md` (the action strip shows a Task button's proposal), and `docs/inventory/targets.md`.
