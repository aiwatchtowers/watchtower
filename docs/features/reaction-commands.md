# Reaction commands

The owner drives Watchtower by reacting to Slack messages: an emoji from the owner's dictionary becomes one agent action (a target, a track, an idea, a reminder, a brief, a Jira or Linear issue). Watchtower only reads Slack; the result shows in the Inbox.

Specs: `docs/superpowers/specs/2026-09-06-reaction-commands-wave2-inbox-action-strip-design.md`, `docs/superpowers/specs/2026-10-22-inbox-built-in-automations-design.md` §5.3. Contracts REACT-01..05, STRIP-01..03, REMIND-01..02, with the ledger's status machine: [inventory](../inventory/reaction-commands.md).

## From a reaction to an action

Code: `internal/reactioncmd`, `phaseReactionCommands` in `internal/daemon/daemon.go`.

1. The daemon polls `reactions.list` under each connected owner token, every cycle right after the Slack sync (`reaction_commands.interval_hours` > 0 throttles it). It skips an install with no enabled Slack account.
2. A new reaction whose emoji is in `reaction_command_map(emoji, kind, tool, handler_id, enabled)` takes a budget slot (`maxDispatchPerRun`, 25 per run).
3. Its row in the ledger `reaction_commands` (key `account_id, channel_id, message_ts, emoji`) is claimed as `pending` **before** anything is composed. A failed ledger write can then strand a row, but never run a command twice. A row whose result is not known stays `pending` and is never retried; it becomes `failed` "outcome unknown" after 1 hour (REACT-03).
4. One AI call (prompt `reactioncmd.command`, owner-editable) composes the tool's arguments. It runs as a `sync` run of the **Reactions** built-in automation (`reaction.compose`, slot `reactions`).
5. `Registry.Propose` runs the action by the tool's trust; an External tool stays a pending proposal. The row is finalized.
6. A transient failure that provably proposed nothing (the provider is down) deletes the claim, and the next poll tries again. Exception: a command that the local model fails for the third time is finalized `failed`; a local model that is not available only waits and does not count.

- **First poll of an account** seeds the ledger with the reactions that are already there and dispatches nothing (`slack_accounts.reaction_commands_seeded_at`).
- **One reaction fires once** (REACT-05). Removing an emoji and placing it again on the same message does nothing, whether its row was seeded, dispatched or failed. To act on that message, use another emoji of the dictionary.
- **Turned off** (`reaction_commands.enabled`, on by default; the switch is on the built-in's card): no API call at all.
- **The built-in's copy is unconfirmed or stopped by AUTO-08**: only claiming pauses (`SetDispatchPaused`). Seeding and `slack.reaction_added` go on.
- `builtin.ReactionDispatch` is shared by the daemon and `watchtower reaction-commands poll`. See [built-in-automations.md](built-in-automations.md).

## The dictionary

| Emoji | Tool | Default trust |
|---|---|---|
| `:white_check_mark:` | `create_target` | `ask` (no stored row) |
| `:ticket:` | `create_jira_issue` | External: always a proposal |
| `:eyes:` | `create_track` | `ask` |
| `:bulb:` | `create_idea` | `execute` |
| `:alarm_clock:` | `remind_me` | `execute` |
| `:pushpin:` | `brief_context` | `execute`; the summary goes into the action's `result_json`, no other effect |

- Trust is stored per tool **and** surface in `tool_trust`. The dictionary only shows it.
- The owner edits the dictionary on the Reactions built-in's card in Automations, under **When** (`ReactionDictionaryViewModel`, `ReactionDictionaryQueries`).
- **Issue tools are routed.** An emoji on `create_jira_issue` or `create_linear_issue` files in the tracker that the channel's issue keys belong to: only Jira keys → Jira, only Linear keys → Linear, both → the dictionary's tool, none → the one connected tracker, else the dictionary's tool. It costs no AI call, runs after the claim and never skips a command: a read error keeps the dictionary's tool. See [linear.md](linear.md).

## Reaction events for automations

The same poll publishes a content-free `slack.reaction_added` event when a runnable recipe subscribes. It has its own ledger, `reaction_events`, and its own seed stamp, `slack_accounts.reaction_events_seeded_at`, so REACT-01..05 do not depend on it. An emoji that is both in the dictionary and subscribed does both. Loss window and gates: [automations.md](automations.md).

## Reminders

`remind_me` writes `reminders` (`status` `pending`, `done` or `dismissed`). "Due" is not stored: it is read as `status = 'pending' AND remind_at <= now`. No daemon phase touches reminders (REMIND-01).

## In the Inbox

- Proposals and due reminders are part of the Inbox feed; how the Inbox builds and shows them is in [inbox-core.md](inbox-core.md) and [inbox-folders.md](inbox-folders.md). No card is made from passive activity (STRIP-01), the Inbox stores nothing of its own (STRIP-02), and every decision goes through the registry (STRIP-03).
- **Cheat sheet** (`ReactionCheatSheetView`, rows from `ReactionDictionaryViewModel.cheatSheetRows`, disabled mappings left out): a page of the Inbox's reading pane. It is help, never a card. It opens from "Which reactions are commands?" in the menu's **?** card ([in-app-help-question.md](in-app-help-question.md)), and is inline in an empty Inbox. With the feature off it offers to turn it on; with it on it shows the last check. **Edit reaction commands in Automations…** opens the built-in's card.
- Tool ids get their human names in one place, `ReactionToolCatalog` (WatchtowerCore).
- **Links:** an applied action opens what it made (`AgentAction.destination`, applied rows only, from `result_json`); a reaction's card and a reminder link to the Slack message (`SlackMessageRef` splits `<channel_id>@<ts>` on the last `@`). Code: `WatchtowerChat/Sources/ChatWire/Actions/AgentActionDestination.swift`.

## Tests

`internal/reactioncmd/*_test.go` (REACT), `internal/inboxfeed/strip_test.go`, `strip02_test.go` and `strip03_rows_test.go` (STRIP).
