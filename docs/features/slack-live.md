# Slack Live: the owner's own Claude or ChatGPT Slack connector

Live reads Slack through the connector of the owner's own Claude or ChatGPT account. Watchtower ships no Slack app for it and keeps nothing it returns beyond the chat transcript. It is a layer over the local copy, never a replacement: the chat and the automations use local data first and the connector for the gaps.

Contracts: LIVE-01 (`docs/inventory/chat.md`), SLACKMODE-01 (`docs/inventory/slack-accounts.md`), AUTO-01/02. Specs: `docs/superpowers/specs/2026-11-14-slack-full-and-live-design.md` and, for the screens, `docs/superpowers/specs/2026-11-15-slack-full-live-screens-design.md`. The way into Full is in [slack-full.md](slack-full.md).

## The mode and the status table

- `slack_live_status` has one row per team and provider (`claude`, `codex`): `ok`, `not_connected`, `needs_admin`, `no_plan` or `unavailable`, with an error class, the Codex connector id and `checked_at` (fixed-width UTC, so string order is time order).
- `db.UpsertSlackLiveStatus` is the only way to write it: the newest check wins, and an empty connector id never erases a known one.
- The mode (Full, Live, Off) is derived, never stored: `internal/slackmode` in Go and `SlackMode.swift` over the same JSON cases (SLACKMODE-01). Both reduce the table to each provider's newest probe batch first.
- `internal/slackconnector` is the one list of the connector's tools (14 read, 6 write) and of their step-name prefixes. The connector policy, the probe, the chat and the automations read it.

## The probe

`watchtower slack live probe --provider claude|codex [--if-older D] [--json]` (`cmd/slack_live.go`, `internal/slacklive`) makes one real read call. Listing the tools proves nothing: Codex lists the Slack tools before the sign-in and then fails.

- **Claude.** A stream-json child waits up to 15 s for the Slack connector and calls one read tool. The write tools are disallowed, and any other control request gets a control error. The child runs in the chat's file sandbox (CHAT-05); without a sandbox the verdict is `unavailable/sandbox` and nothing starts.
- **Codex.** A read-only `codex exec` with apps on and the owner's MCP servers off. The connector id comes from the apps cache. A missing entry costs one warm-up run with no callable tool (`codex.WarmUpAppOverrides`); if it is still missing, the class is `connector_id_unknown` and nothing more runs. The Codex dialect lives in `internal/harness/codex/slack_live.go`; without that module the verdict is `unavailable/module_missing`.
- **Fixed verdicts, no child started** (`claudeSlackLiveOff`, `codexSlackLiveProbe`): `policy` (the organization forbids the provider or claude.ai tools), `connectors_off` or `disabled` (the owner's switches, Claude only), `local_only` (Slack is kept on this Mac, also with `--if-older`). A `local_only` verdict tells about the setting, not the connector, so it is never reused once Slack is unticked (`probedSlackLive`).
- **Rows** (`slacklive.Check`). An `ok` writes the teams it saw and team `''`; a connected account it did not see gets `not_connected/workspace_not_connected`. Any other verdict writes `''` and every account's team, so an old `ok` cannot survive. A cancelled probe writes nothing. A missing CLI is `not_connected/cli_missing`.
- Each child is counted under the purpose `slack.live_probe`.
- **When.** Connections → Slack opens (`SlackLiveStatusCenter`), or a main chat touches a local Slack tool and the provider has no verdict of the last 24 h (one background probe a session). Never on a timer.
- **Use counts too.** A connector read in a chat or an automation writes the status, but only a verdict about the connection (`slacklive.ConnectionVerdict`). An ordinary tool error, such as a missing channel, leaves it alone. A write tool never writes a status.

A provider takes part only with a `slackLive` row in `cmd/transport_wiring.go`, looked up by exact id (`slackLiveFor`).

## The main chat

- **Claude.** `connectorpolicy` allows the read tools and asks for the write tools (the normal approval card). `claudeSlackLive` puts the prompt block in when connectors are on, Slack is not switched off, and the newest verdict is `ok` or absent.
- **Codex.** Apps are on only in the main chat, only with a ChatGPT sign-in and an `ok` verdict with a connector id (`codexSlackConnector`). `codex.ReadOnlyAppOverrides` builds the allow-list from the owner's `config.toml`: the Slack app with its tools off by default and the read tools on, every other configured app off. A missing config adds nothing. An invalid one turns apps and the prompt block off.
- **Codex app and tool names** take only letters, digits, `_` and `-` (`keyPattern`). Any other name in the owner's `config.toml` could rewrite another key of a `-c` flag, so it is refused and apps stay off.
- **Prompt.** `slackLiveBlock`: local tools first, the connector only where `coverage` shows a gap, say which part came from Live, never write without approval.
- **`coverage`.** On the main chat only, `list_messages` returns `{"messages": […], "coverage": {scope, synced_through, backfill_from, channel_in_scope}}`; every other surface keeps the bare array, and readers accept both shapes. `channel_in_scope` is false for a channel with **Stop syncing** ([slack-adaptive-sync.md](slack-adaptive-sync.md)), so the chat goes to Live for it.

## Live answers stay out of lasting stores

LIVE-01 has the whole contract and its guards. In short:

- The Go turn store (`internal/chatstore`) is the only writer of `chat_conversations.live_slack_since`. It sets the mark when a Slack step starts, and again when the turn ends as a backstop. The mark is set once and never moves. Any connector tool counts, write tools included.
- Every reader that makes chat text lasting applies `db.ChatNotLiveSlack`, and the knowledge source skips a marked conversation. A new reader must do the same.
- The step names are pinned by `TestLIVE01_StepNamesFixture` in `internal/slacklive/testdata/slack_step_names.json`, which the Swift guard `LiveSlack01GuardTests` reads too. Its list of readers is by file, not by function.

## Automations: `slack:live`

- **Manifest.** An unscoped verb of `slack`; `slack:live@T1` is refused. It counts as a source that feeds the model. Connector writes are not granted: a recipe proposes them with `send_slack_message` (AUTO-02). Permissions that cannot be parsed count as `slack:live`, so the hourly limit fails closed.
- **Refused at save.** In a built-in recipe (an owner's copy included); with `trigger.sync`, because such a run is inline in every cycle; and with a `slack.*` event or reaction trigger while the mode is not Full, because nothing would fire it. The last check is made only at save (`CheckRecipePolicy`), since plain validation has no database.
- **At most once an hour, twice.** `checkLiveCadence` refuses a schedule whose firings can come closer, checking the time-of-day fields and the clock changes of a fixed reference year, so the verdict does not depend on today. `liveSlackLimited` enforces it at run time for every trigger and dry run. Two scheduled runs are compared by `scheduled_for`; any other pair by start times, with a 2-minute tolerance. A limited run ends `cancelled`/`not_runnable` with "Live Slack: at most once an hour" and does not count as a run.
- **Claude child.** Launched with stream-json input and without `--strict-mcp-config`, in the chat's file sandbox; no sandbox fails the run. It gets no Slack connector when the newest check for Claude failed, when that status cannot be read, or when a policy or an owner switch turns Slack off (`claudeAgentSlackLive`). It waits up to 15 s for the connector and then goes on without Slack. The gate allows the connector's read tools, denies its other tools ("use send_slack_message") and everything outside the grant. After the result the drain is bounded to 5 s.
- **Codex child.** The same decision and overrides as in the chat, against the run's own `CODEX_HOME`. Any error means no apps.
- An agent that ran without the connector says why in its step summary (`slack_live_unavailable`); denied connector writes are in `slack_live_denied`. Runs without `slack:live` keep their argv byte for byte (`TestAgentRun_NoSlackLiveKeepsArgv`).
- **Outputs.** `automation_runs.live_slack` is set when the agent used Live, even if the call then failed. Its outputs stay in the Inbox, and the briefing leaves them out (`ListAutomationOutputsSince`).

## The screens

- **Connections → Slack** (`SlackConnectionDetail`): **Slack mode** with the chip, and one row per provider from its newest probe batch. `SlackModePresentation` owns every string. `SlackLiveStatusCenter` keeps a failed read and a failed probe apart: the first offers **Try again**, the second **Check again**.
- **`Readiness.needsFullSlack`**: a Slack feature, or an any-source feature with nothing else connected, while Slack is Live only. Home → Getting ready shows one grouped row for them, and that row keeps the zone open.
- **Sidebar.** `ConnectedSources.slackLive` keeps Catch-Up and Statistics visible with Live only. It does not count as messages.
- **Phone.** The hub's `DBAccounts` (`internal/hub/slices/heartbeat.go`) adds one Slack row with status `live` when no Slack account is listed and Live is on; the phone's `AccountStatusStyle` words it. The phone has no Live control of its own.
- `SlackModePresentation.knowledgeNote` is text with no screen yet: the Desktop has no Knowledge search screen.

## Limits

- With Live only, a Codex chat cannot send to Slack: sending is `send_slack_message`, which needs Full.
- Whether the connector exists on Claude Free is unknown. Codex apps in an automation's own `CODEX_HOME` were never checked against a real CLI, and an open Codex bug (`openai/codex#47839`) can stop its apps in some runs.
- The hourly check runs before the claim, not inside it, so a recipe with concurrency above 1 could start two runs in one poll.
- Denied connector writes are not recorded when the agent call itself fails.
- A Live run on Claude also starts the owner's user-scoped MCP servers; the gate denies their tools.
- Agents that run in process (Ollama and the like) ignore `slack:live`.
