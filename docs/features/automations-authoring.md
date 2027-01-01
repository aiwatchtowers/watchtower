# Automations: writing and saving a recipe

How a recipe is drafted, checked and saved by an assistant, and the CLI calls the Mac app uses to do the same. Overview: [automations.md](automations.md). The editor panel itself: [automations-desktop.md](automations-desktop.md).

Specs: `docs/superpowers/specs/2026-10-14-automations-design.md` §11, `docs/superpowers/specs/2026-10-20-automation-editor-fidelity-design.md`. Contracts: AUTO-03, AUTO-06, AUTO-12 ([inventory](../inventory/automations.md)), AGENT-04, AGENT-06, AGENT-07 ([inventory](../inventory/agent-actions.md)).

## The assistant's procedure

- The shipped skill `create-automation` (`internal/skills/shipped/create-automation.md`) holds the interview, the recipe format, the permission grammar, the SDK, the start form, living cards, "Reliable recipes" and example recipes, then the steps draft, dry run, save. `TestCreateAutomationSkill_ExamplesParse` parses every example, so a grammar change that breaks one fails there.
- "Reliable recipes" keeps the rules that are easy to get wrong: keep done items by key over a lookback window, never a "since the last run" time cursor over synced data; mark an item done only after success; cap the work of a run; an empty dry run proves only the empty path; a run commits only when it ends.
- "Wrapping the owner's procedure": name the owner's own skill or command and repeat their requirements in their words. Read it with `workbench_skills` first; never paste or guess it.
- On the editor surface the skill tells the assistant never to call `save_automation`: a save there is the owner's press on the panel, which confirms exactly the draft column.

## `draft_automation`

`internal/automations/authoring/draft.go`. A read tool on every chat surface except the narrow Watchman goal chat (`tools.AllChatSurfaces`; "every chat surface" below means the same), not in `tools.ReadTools()` (DEV-01). It writes no automation row (`TestDraftAutomation_WritesNothing`).

- Args: `recipe_text`, optional `slug` (the parse uses the placeholder `draft` without one), optional `workbench_id`.
- A parse error returns `{ok:false, errors, …}` with no model call.
- **Widening** is the new permissions that the confirmed ones do not cover (`Covers`). The confirmed text comes from `automations.ConfirmedRecipe`: the row's own text when it is confirmed, else the newest run snapshot at `confirmed_hash`, else the text of the newest applied `save_automation` that pinned that hash. A candidate counts only when its `approval_hash` computed now equals `confirmed_hash`. With no candidate every permission is widening.
- **Dry run** in memory (`DryRunInMemory`) is bounded by the recipe's budget, at most 50 000 tokens and 5 minutes. It uses the same backends as a real run, so the draft sees exactly the tools a run sees. The model child runs isolated, without the AGENT-07 markers.
- `agent()` and `mcp()` are not executed in a draft. `agent()` closes its step as `dry_run` with a note (`TestDryRunInMemory_AgentIsNotRun`); the first `mcp()` ends the draft as `stopped`, because a draft written by a chat could otherwise send synced text to the server as arguments. Dry-run the saved recipe from its card to see both.
- The step journal goes back to the chat model as it is, clipped mail included (`TestDraftAutomation_EmailStepsReachTheChatClipped`).
- **Refused dry run.** When the draft's `approval_hash` equals that of an indexed, unconfirmed automation in the same scope, the result is `ok:true` with `dry_run.status="refused"` and nothing runs (`TestDraftAutomation_RefusesDryRunOfUnconfirmedRecipe`). A file from a repository must not get a run because an agent pasted it into a draft. The comparison is per scope and per text: a one-line edit is a different recipe and dry-runs.

## `save_automation`

`internal/automations/authoring/save.go`. A write tool on every chat surface, `AlwaysAsk`: never trusted, never auto. Every call is a proposal card for the owner.

- **Refused before a card exists:** empty text, an invalid slug, a blank reason, an unknown workbench, any `builtin_id` ("a built-in is saved from its panel"), a parse error, a symlink in the recipe folder's path, a symlink or special file at the target.
- **Pinned in the proposal:** every hashed field, `approval_hash`, `widening`, the canonical `path`, `existing_content_hash` ("" = no file), the file's current text for the card's diff, and the model's own `dry_run_summary` (clipped to 2 KiB and labelled as the assistant's words).
- **Execute** (after Approve) parses the text again and refuses when the hash or the path differs, when the file's content hash changed since the proposal (a hand edit, a file that appeared or vanished), or when the organization's policy no longer allows the recipe. Then `Indexer.WriteRecipe` writes the file and `ConfirmAutomation` confirms the pinned hash.
- It never changes the on/off switch. A new recipe is saved off; an enabled automation runs the new version on its next trigger.
- It never carries an auto grant over: a changed `approval_hash` pauses every grant (`TestSaveAutomation_GrantsNotCarriedOver`).
- The checks and the write are not one atomic step. A hand edit, or a symlink swapped in, between them is overwritten or followed. `automations save` has the same window.

## `workbench_skills`

`{workbench_id, name?}`, a read tool on every chat surface, not in `tools.ReadTools()`. It lists a workbench's `.claude/commands/*.md` (as `/<stem>`), `.claude/skills/*/SKILL.md` and `.agents/skills/*/SKILL.md`. With `name` it reads one, at most 64 KiB, with `truncated`. Symlinked roots, folders and files are skipped. A frontmatter name that looks like a path falls back to the folder name.

## The editor surface

- `automation_editor` (`tools.AutomationEditorSurface`) has everything `main` has, plus the reads that only automations have and `list_inbox_folders`. `TestAutomationEditorSurface_MountsMainSetPlusDraftSave` pins the set. The tools are listed in [automations-tools.md](automations-tools.md); the shared chat rules are in [chat-workbench-parity.md](chat-workbench-parity.md).
- Run history and recipes (`list_automation_runs`, `get_automation_run`, `list_automations`, `get_automation`) are on every chat surface, for any automation of the owner that is not removed. They are not on `automation`, `inbox` or `project`.
- The editor reads mail and meeting recaps, which are untrusted text. Nothing it reads can write: a save always asks and the owner sees the diff.
- Quick Connections are merged in as on every chat surface (`TestNewQueryClientMountsExternalConnectionsOnEveryChatSurface`).

## Draft cache

- An embedded chat streams text only, so the app cannot see a read tool's result. On `automation_editor` with a conversation id, `draft_automation` also writes `{recipe_text, result, at, folder?}` to `automation_draft_cache` (`draftcache.go`). When the evaluation fails it writes `result: null` and `error`, so the panel never shows an older draft as the current one.
- `folder` is the chat's Inbox folder suggestion. The app routes the saved automation there ([inbox-folders.md](inbox-folders.md)).
- The newest five entries of a conversation are kept; they go with the conversation by cascade. It is a UI cache, not a store of record: a failed write is logged and never changes the tool's result.
- Writers: the Go tool inserts; the app deletes the rows of a saved or discarded draft. The daemon imports an old `automation-drafts/<id>.jsonl` once ([files-outside-db.md](files-outside-db.md)).

## CLI calls behind the panel

- `validate <file> --against <id>` takes the scope and the confirmed permissions from that automation and returns `widening` (never null). It is refused together with a non-zero `--workbench`. A hand-added permission stays widening after a rename in the form (`TestAutomationsCLI_ValidateAgainstWidensFromConfirmedPermissions`).
- `validate --json` also returns `changes`, `changes_known` and `fields`: the hashed fields outside the manifest (trigger, missed, budget, concurrency, artifacts, inputs). Permissions, outputs and scope are keys of their own, and the script is in the text. Without `fields` the app refuses to save, because it cannot list what it would confirm.
- `save --expect-content-hash <sha>` is checked after `--confirm-hash` and before any write. A different current hash exits 1 with "not saved: the recipe changed on disk since you opened it". An empty value means the file must not exist.
- `show --json` returns `changes` (`{field, old, new}`, in `ApprovalFields` order, values always strings, `script` without text), `changes_known`, `changed_by` (`"assistant"` only when an applied `save_automation` pinned the current hash), `changed_at`, `inputs` and `auto_tools` (`{tool, always_asks}`, the write tools the manifest admits). `changes_known` is false when no confirmed text can be proved, also after a change of the hash format (`TestAutomationsCLI_ShowChangesUnknownAfterRehash`, `TestAutomationsCLI_ShowAutoTools`).
- `install-template --render --json` writes nothing and returns each file's `slug`, `text` and `validate`. Its hash equals the installed copy's (`TestInstallTemplate_RenderHashMatchesInstall`).

## Where the code is

`internal/automations/authoring/` (tools and cache), `cmd/automations_registry.go` and `cmd/actions_registry.go` (registration), `internal/chat/actions_contract.go` (what the chat is told), `cmd/automations_*.go` (CLI).
