# Command line

The `watchtower` binary does everything the app does and a bit more. Add `--help` to any command for its subcommands and flags. The Desktop app shows the same data; use the CLI for scripts, headless boxes and quick checks. Commands that mutate data from an agent session usually need your approval, as they do in the app.

## Sync and status

| Command | What it does |
|---|---|
| `watchtower sync` | One sync pass. `--daemon --detach` runs the background daemon; `--now` asks a running daemon to sync at once; `--stop` stops it (`sync stop --force` escalates); `--full`, `--days N`, `--no-pipelines`, `--skip-dms` shape a run |
| `watchtower status` | Sync status and statistics |
| `watchtower logs` | Sync log output |
| `watchtower version` | Version |
| `watchtower diagnostics` | The privacy-safe summary **Help → Report a Problem…** puts in a bug report: kinds, counts, states and error types, never names or text. Three things are printed as given: `--app-version`, the Go function name of a crash, and stored pipeline names (only when they match the step-name pattern, otherwise `unknown`). Does not change the database contents or the config; `--json` for scripts. See [Report a problem](../troubleshooting/README.md#report-a-problem) |
| `watchtower guide learn` | The Learn cards Home shows, read from this guide and checked; `--json` for scripts |
| `watchtower workspace init` | Create the local workspace (data directory and database) |
| `watchtower db migrate` | Apply database migrations |
| `watchtower db compact` | Shrink the database file after an update freed space, first finishing a pending search index rebuild (the app does this at launch). `--check` only reports; `--if-due` compacts only when due; refuses while the daemon runs or disk is short (twice the file's size for compacting, 64 MiB for the rebuild) unless `--force` |
| `watchtower db lockstats` | Slow waits for the database and who held it, for a bug report |
| `watchtower backfill status` | Progress of the [history backfill](../concepts/history-backfill.md) per source |
| `watchtower features list\|enable\|disable <id>` | [Feature switches](../concepts/features-on-and-off.md) |
| `watchtower config` | Read and change configuration |
| `watchtower profile` | Your [profile](settings.md); `profile style-sample` distills your writing style from your own Slack messages |
| `watchtower watch add\|list\|remove` | The watch list: its Slack channels sync first |

## Database and its key
<!-- learn
id: cli-db-shell
title: Look inside the database
text: Run `watchtower db shell` to query the encrypted database read-only; `sqlite3` can't open it.
area: development
level: power
kind: tip
since: 0.35.0
-->

The database is encrypted, on a Mac with a key bound to that Mac ([Privacy](../concepts/privacy.md#your-database-is-locked-to-this-mac)) and on Linux with the key in the file `dbkey.dev`, so `sqlite3` cannot read it. These commands work on it.

| Command | What it does |
|---|---|
| `watchtower db shell [-c SQL] [--json\|--tsv] [--file PATH] [--write]` | Run SQL on the workspace database, read-only unless `--write`. Statements end with `;`; dot-commands `.tables`, `.schema [table]`, `.mode table\|tsv\|json`, `.timer on\|off`, `.quit`. It never changes the key or writes an unencrypted copy, and `ATTACH` and `VACUUM` need `--write`. `--file` opens another Watchtower database that has its `dbkey.json` beside it |
| `watchtower db key status [--json]` | Whether the database is encrypted and with which kind of key, the key's id and date, whether this Mac's Keychain gives it now, the recovery phrase's state, and **Other Watchtower keys in this Mac's Keychain**: keys of databases set aside or of other workspaces. Watchtower doesn't delete them, and no command does. Never shows key bytes |
| `watchtower db key recovery create [--json]` | Make a recovery phrase for moving to a new Mac and show it once. Creating again replaces it: the old phrase stops working with this file |
| `watchtower db key recovery unlock [--phrase-stdin] [--json]` | On the new Mac, unlock the database with the phrase, typed without echo or read from one line of stdin, never taken as an argument. The recovery file stays: make a new phrase or forget it afterwards |
| `watchtower db key recovery forget [--json]` | Delete the recovery file. Copies of the folder made earlier keep theirs and still open with the old phrase |
| `watchtower db encrypt [--check \| --if-due] [--force] [--json]` | Encrypt a database an earlier version made, once. The app does it at its first launch after the update, and on Linux the background sync does it at its next start; run it yourself on a Mac without the app. It refuses when a database and its `.encrypting` file are [both unencrypted](../troubleshooting/database-cannot-be-unlocked.md#fix). Stop the background sync first (`watchtower sync stop`): it refuses while the sync runs. `--check` only says whether it is due, `--if-due` runs only then, `--force` runs anyway (while the sync runs, or after 3 failed attempts under this version). Exit codes: 0 done or nothing to do, 1 error, 2 not enough disk space, 3 the background sync is running, 4 interrupted, 5 another process has the database open, 6 another encryption is running, 7 the disk can't swap files safely |
| `watchtower db encrypt --restore-plaintext [--json]` | Go back to the unencrypted copy when an encryption stopped half-way and its key is gone for good. The encrypted file is kept as `<name>.unreadable-<time>`, and encryption is not tried again until the next update. Refused while the background sync runs and while the key may still come back |
| `watchtower db plaintext-copies [--json]` | List older unencrypted copies of the database in its folder, such as a `watchtower.db.bak-…`, with their sizes |
| `watchtower db plaintext-copies --delete <name>… [--json]` | Delete the named copies with their `-wal`, `-shm` and `-journal` files. If any name is not a plaintext copy, nothing is deleted |
| `watchtower db start-fresh [--json]` | Set aside a database this Mac can't unlock: its files are renamed `<name>.unreadable-<time>`, nothing is deleted, and Watchtower starts empty. Refused while the background sync runs, and for a database whose key isn't lost (one that opens, or waits for your login after a restart) |

`db shell --write`, `db key recovery create|unlock|forget`, `db start-fresh`, `db encrypt --restore-plaintext` and `db plaintext-copies --delete` are yours alone: a coding agent's shell is refused. `db shell` without `--write`, `db key status`, `db encrypt` and the `db plaintext-copies` list work there.

## Accounts and sources

| Command | What it does |
|---|---|
| `watchtower slack`, `auth` | Slack workspaces (`slack add` connects another; `auth login` connects the first; `slack backfill --account N --from D --to D` fetches up to 31 past days of one account again, with digests for channel days that had none; on a day that already has a digest for a channel, the fetched messages are saved and searchable but not digested; `slack live probe [--provider claude\|codex] [--json]` checks that your Claude or ChatGPT Slack connector can read, for [Live Slack](../concepts/sources-and-accounts.md#live-slack-through-your-claude-or-chatgpt-account); `slack connect --code T…:1234.5678` connects through your workspace's app while the app is not running; `slack app create\|adopt\|link\|pending\|status` runs [the company setup](../features/slack-full.md#set-up-slack-for-your-company), the configuration token read from standard input) |
| `watchtower google`, `gmail` | Google accounts and Gmail |
| `watchtower imap`, `outlook` | Other mailboxes |
| `watchtower calendar`, `caldav` | Calendar events and CalDAV/ICS feeds |
| `watchtower jira`, `linear`, `confluence` | Trackers and Confluence spaces |
| `watchtower accounts purges` | Scheduled and finished deletions of a revoked or unreached account's data, newest first; `--json` for scripts. See [Revoked access](../concepts/revoked-access.md) |
| `watchtower policy show` | The organization policy forced on this Mac; `--json` for scripts. See [Organization policy](organization-policy.md) |
| `watchtower policy keys` | Every key an organization can force, with type, default and effect; `--json` for scripts |
| `watchtower connections` | [Quick Connections](../features/quick-connections.md); `connections import` brings in your codex and Claude Code MCP servers |
| `watchtower jira add --api-token-stdin --email <email> --site <site>` | Connects a Jira Cloud site with your own Atlassian API token instead of signing in through an app. Pipe the token in on stdin; it is never an argument. Add `--with-confluence` for Confluence. When the token expires or is revoked, the site shows an error and keeps its data: paste a new one with `jira login --account <id> --api-token-stdin` |
| `watchtower company list`, `inspect`, `confirm` | Your stored [company setups](../start/company-setup.md) (`list`; one set by your organization is marked). `inspect` shows what a link or code on standard input, or a stored company (`--slug`), would connect without storing it; `confirm` stores one (`--source link\|code\|mdm`, `--replace` to accept changed apps) |
| `watchtower company connect --slug <slug> [--vendors slack,google,…]` | Signs in to a stored company's services one after another, by default those without a working account. While the app runs it holds Slack's port, so connect from **Connections** instead |
| `watchtower company check`, `discover`, `draft`, `publish`, `profile --slug <slug>`, `share --slug <slug>` | What **Set up for my company** runs: a check of one company app, the company apps this Mac knows (`discover`), the wizard's draft (`show`, `save`, `discard`), publishing the link to the Slack app, and a `.mobileconfig` for IT. `share` prints a stored company's invitation, connect link and code, what **Invite colleagues** shows (`--json` for scripts) |
| `watchtower google add`, `jira add`, `linear add`, `outlook login` with `--company <slug>` | Signs in through that stored company's app and ties the account to the company |
| `watchtower google add --gmail --calendar --client-id <id> --client-secret-stdin` | Connects Gmail and Calendar through your own Google project; the secret comes on standard input. Add `--account <id>` to move that existing account onto it; without it, the account of the same Google login moves, a Calendar-only one included |

Account groups differ: Slack, Google, Jira and Linear list with `accounts`, the others with `list` (`imap list` shows Outlook mailboxes too); `rename <id> <name>` exists on Slack, Jira, Google, IMAP, Outlook and CalDAV; `remove` exists on most (Outlook uses `logout`); `enable` / `disable` exist on Slack, Jira and Linear but not on Google, IMAP or CalDAV. Run `--help` on the group. See [Sources and accounts](../concepts/sources-and-accounts.md).

## Reading what Watchtower made

| Command | What it does |
|---|---|
| `watchtower catchup` | Run, list, show and acknowledge [Catch Up](../features/catch-up.md) recaps |
| `watchtower briefing` | Today's [briefing](../features/briefings.md); `briefing generate` makes today's now, if there is none yet, through the Morning brief's current recipe, even with the feature off |
| `watchtower day-plan` | The [day plan](../features/day-plan.md); `day-plan generate [--feedback <text>]` makes or redoes it the same way |
| `watchtower inbox`, `remind <text>` | [Inbox](../features/inbox.md) and reminders |
| `watchtower inbox folders` | The Inbox menu: `list`, and `create`, `update`, `move`, `delete`, `route <automation-id>`, each with `--expect-revision` from `list`; a stale one changes nothing ("the Inbox menu changed"). Refused in a coding agent's shell |
| `watchtower digest`, `decisions`, `ideas` | [Digests](../features/digests.md), decisions, [ideas](../features/ideas-and-decisions.md) |
| `watchtower targets`, `tracks` | [Targets](../features/targets.md) and [tracks](../features/tracks.md); `tracks start <id>` makes a track's watch, `tracks instruction <id> --text <t>` edits it |
| `watchtower people` (`people exclude --user <id>` and `people include --user <id>` stop and restore a person's card, as in the app), `trends`, `users`, `channels` | [People](../features/people.md), trends (no weekly digest is generated today), synced users and channels |
| `watchtower channels exclude <name>`, `channels include <name>` | **Stop syncing** and **Sync again** on a Slack channel from the terminal, as in [Statistics](../features/statistics.md); a name (`#` optional) or `--id <id>`, `--json` for scripts |
| `watchtower meeting-prep [event-id\|next]` | Meeting preparation |
| `watchtower ask "<question>"` | Ask the assistant a question from the terminal. Refused while a source is ticked in [On This Mac Only](../concepts/ai-providers-and-cost.md#keep-slack-mail-or-meetings-on-this-mac); ask in the app's chat instead |
| `watchtower kb search <query>`, `kb status`, `kb reindex` | The [knowledge index](../features/search-and-knowledge.md) |
| `watchtower memory` | The [assistant memory](../features/memory.md) vault |
| `watchtower feedback <good\|bad> <type> <id>` | Rate generated content |

## Automations and actions

| Command | What it does |
|---|---|
| `watchtower automations` | [Automations](../features/automations.md): list, validate, run, enable, templates |
| `watchtower automations run morning-brief` | A [built-in automation](../features/automations-built-in.md) runs at the next sync, which starts at once; on a watch, `--since <date>` sets where the scan starts; `enable`, `disable`, `delete` and `auto` refuse a built-in and say what to use instead |
| `watchtower automations push` | Sends the waiting recipes of [In Git folders](../features/automations-in-git.md) to main; yours to run (asks you to confirm). `--retry-now` skips the wait, `--path <file>` takes one recipe |
| `watchtower automations git-status` | Where each workbench recipe is; `--compare <file>` shows main's text beside yours. Reads only |
| `watchtower automations push-resolve <file>` | Settles a recipe main refused: `--keep mine\|main` with `--main-blob` and `--generation` from `--compare`, or `--restore` for a deleted one (only while the removal's state is `refused_hook` or `idle`, and it needs the network); yours to run |
| `watchtower automations reset <id>` | Put a built-in back on its shipped version, deleting your edited copy (asks you to confirm) |
| `watchtower automations upgrade-builtins` | Retry moving your old settings and prompt edits into the built-ins and watches (the Inbox's **Retry**); refused in a coding agent's shell. Restart the daemon after "moved" |
| `watchtower automations run <id> --input <json>` | Runs with [start form](../features/automations-start-form.md) values, a JSON object such as `{"project":"OPS"}`; omitted fields take their defaults. `dry-run` takes it too |
| `watchtower automations reply --output <id> --action <n>` | An Inbox card's Reply press: records it and queues one run; [Buttons on automation cards](../features/automations-inbox-buttons.md) |
| `watchtower actions` | Proposed assistant actions: list, approve, reject, tool trust; `propose --approve` is the Inbox's own Apply press on a track's change; a row's **Reply…** proposes without it, into Needs approval |
| `watchtower reaction-commands` | Slack emoji reactions that drive the assistant |

### Why the app asks you to confirm a command

Some commands are yours alone: `actions approve`, `dismiss`, `apply`, `settle-draft` and `propose --approve`, `actions trust … execute`, `tracks start`, `tracks watch`, `tracks instruction` and `tracks enable` of a watch, `automations confirm`, `enable`, `delete`, `reset`, `reply`, `push`, `push-resolve`, `preview`, `auto … on` and `dry-run` of a recipe not confirmed yet, `coach accept`, `decline`, `rollback` and `run` (without `--dry-run`), some answers to Watchman (`watchman block`, `watchman guard`), review Undo, lessons, send and approve, and the ask guard and finish check of `workbench methodology`. Run one from a terminal and Watchtower shows a **Confirm in Watchtower** window with the whole command and what it changes (the action's args, the recipe, the hunk). The command waits up to 100 seconds; **Confirm** turns on after a second, and **Deny**, Return and Escape refuse it.

- The buttons in the app never ask: the app confirms its own commands.
- With the app closed, the command is refused with **open Watchtower to confirm this**.
- A coding agent's shell (Claude Code, Codex, GitHub Copilot, OpenCode, a workbench terminal) is refused outright, without a window.
- One window at a time: a second command is refused with **another confirmation is already open**.
- Only a properly signed Watchtower app is trusted to confirm. An unsigned or self-built app is refused, its own buttons included, unless both it and the CLI are development builds started with `WATCHTOWER_DEV_TRUST_UNSIGNED_DESKTOP=1`; even then the app must carry the identifier `com.watchtower.desktop`.

This keeps an agent that was talked into running such a command from going ahead on its own. It does not stop a malicious program running as you, which could change Watchtower's data directly.

## Workbench and coding agents

| Command | What it does |
|---|---|
| `watchtower workbench` | [Workbenches](../features/workbench/README.md): board, comments, sessions, asks, review, cleanup |
| `watchtower workbench folder automations --workbench <id> --folder <name> [--set git\|local] [--untrack] [--push <file>]` | Whether a folder's recipes go to git or stay [only on this Mac](../features/workbench/folders.md#keep-automations-out-of-git); `--untrack` stages their removal from git and commits nothing; `--push`, once per recipe and with `--set git`, queues it for main; `<file>` is the absolute path as the command's answer lists it. A coding agent's shell can only read it |
| `watchtower instructions show\|set\|preview\|…` | [Your instructions](../features/workbench/instructions.md) for the agents |
| `watchtower watchman …` | [Watchman](../features/watchman.md): status, arming, goals, limits, settings |
| `watchtower integrate claude-code\|codex\|status\|remove` | Wire Watchtower into [Claude Code or Codex](../features/claude-code-integration.md) |
| `watchtower mcp` | Run the MCP server over stdio |
| `watchtower mcp --targets` | The MCP server for an agent that [manages your targets](../features/claude-code-integration.md#let-your-agent-organise-your-targets): read tools plus target changes that wait for your **Approve**; runs alone (no other mode flag) |
| `watchtower mcp --connect <service>` | The [connect assistant](../features/connect-with-an-agent.md)'s tools for one service; runs only inside a connect run the app started, and alone (no other `mcp` flag) |
| `watchtower tools` | Call the read-only data tools from the console |
| `watchtower agents enable\|disable\|scan\|stats\|history\|report` | [Agent analytics](../features/agent-analytics.md) |
| `watchtower coach status\|proposals\|accept\|decline\|rollback\|run` | [Agent coach](../features/agent-coach.md) |
| `watchtower code index\|search` | Symbol index and text search for a workbench folder |
| `watchtower browser enable\|disable --workbench <id>` or `--chats` | The [agent browser](../features/workbench/agent-browser.md) switch of one workbench, or of the main chat. Yours alone: a coding agent's shell is refused |
| `watchtower browser status [--workbench <id>] [--json]` | The switches, whether Watchtower runs, and the live grants |
| `watchtower browser log --session <id>` or `--chat <id>` | The browser calls of one terminal session or chat: time, site, bytes, result. Never page text |
| `watchtower browser open <url>`, `read`, `act <ref> click\|type\|press\|select [text]`, `eval <js>`, `screenshot`, `login <host>` | The agent's own steps, run inside a workbench session or the main chat on the sites you allowed; each takes `--json`. `read` takes `--mode outline\|aria\|text\|tables\|links`, `--find`, `--offset` and `--max-chars`. Exit codes: 1 error, 2 the agent can fix it (for example ask for the site), 3 Watchtower is not running |

## Headless host

Commands for a [headless host](../features/headless-host.md): a Linux box or a Mac without the app. On a Mac with the Watchtower app the `hub` commands work on the app's hub too; while an older version's iPhone sync still waits to be moved over, the ones that change something refuse with **Mobile on this Mac is run by the Watchtower app.** Add `--json` for scripts.

| Command | What it does |
|---|---|
| `watchtower workspace init --headless` | Create the workspace with every non-core feature off, so only the workbenches run. An existing config keeps its features (**Kept your feature settings.**) |
| `watchtower service install` | Create the workspace (as `--headless`), turn the hub on and install and start the daemon as a systemd user unit (`watchtower.service`) or a LaunchAgent; prints the linger hint when needed. Safe to run again: on Linux it restarts a running service, so a replaced binary runs |
| `watchtower service uninstall` | Stop and remove the service; your data and running sessions stay |
| `watchtower service status` | Whether the service is installed and running, and on Linux whether linger is on |
| `watchtower hub status` | The hub's state and reason, its host kind and mode, and the number of phones |
| `watchtower hub pair` | Link a phone from this terminal: a QR code, a link, then **Confirm code 1234 on your phone? [y/N]**. Scripts use `--json --stream` |
| `watchtower hub phones` | Linked phones with their device ids and grants |
| `watchtower hub diagnostics [--days N]` | How long the hub took to apply phone actions and save what they changed, p50 and p90 per step and transport (and per kind of action) over the last 1–7 days (7 by default), and how many alerts were dropped because too many were waiting. `nudge_saved`: apply until the hub next handled what shows the change, written or not; `applied_saved` (from apply) and `read_saved` (from reading the action) are written only when the hub saved or deleted a record. Rows recorded before this update disappear within 7 days. Timings only, kept on this machine; works without a running hub |
| `watchtower hub allow <device> typing\|permissions\|start_sessions\|chat` | Let a phone type into sessions, answer permission prompts, start sessions or use AI chat; `--revoke` takes it back |
| `watchtower hub unlink <device>` | Unlink a phone |
| `watchtower hub name <name>` | The name phones show for this host (the hostname by default) |
| `watchtower hub enable\|disable` | Turn the hub on or off |
| `watchtower hub recordings on\|off` | Phone recordings for this hub; `on` is refused with **this host has no transcriber** where no Watchtower app ever ran, so a Linux host stays off |
| `watchtower config set hub.relay_origin <origin>` | Point the hub at another relay (`https://host[:port]`); empty goes back to the build's own |

`service install|uninstall` and the `hub` commands that change something are yours alone: a coding agent's shell is refused, and the terminal is the confirmation. The Desktop's **Confirm in Watchtower** commands above stay refused on Linux, where there is no app to confirm them.

## Always-on host

Commands for an [always-on host](../start/always-on-host.md). Add `--json` to `status`, `accounts`, `accept`, `signin` and `unlink` for scripts.

| Command | What it does |
|---|---|
| `watchtower aoh link` | On the Pi: install the service, pair a phone and print the link code; `--no-pair` skips the phone |
| `watchtower aoh accept` | On the Mac: link the host whose code you type; `--resume` finishes an interrupted link |
| `watchtower aoh status` | Who holds the work and why the host is stuck; works with the hub off |
| `watchtower aoh accounts` | Each account and Quick Connection with its id and its state on the host |
| `watchtower aoh signin --provider google --account <id>` | Sign a Google account in on the host from the Mac; `--connection <id>` for a Quick Connection, `--ics [--label <name>]` for a calendar feed, `--no-open` to open the URL yourself |
| `watchtower aoh llm set-key --provider claude\|codex` | On the host: store an API key for its AI runs |
| `watchtower aoh unlink` | Remove the host; `--gone-for-good` deletes its copy on the relay at once |

## AI and usage

| Command | What it does |
|---|---|
| `watchtower ai models` | Models per provider and tier |
| `watchtower chat-rules list [--json]`, `chat-rules remove <id>` | The **Allow always** rules of [Commands and files in Chats](../features/ai-chat-permissions.md); after `remove`, a chat asks again from its next call |
| `watchtower ai background status [--json]` | Whether [background AI](../concepts/features-on-and-off.md#paused-is-not-off-background-ai) may run and who decided: you, nobody yet, or your organization (`effective`, `reason`, `answer`, `policy`) |
| `watchtower ai background allow [--yes]` | Let Watchtower run AI on its own. On a terminal it shows what runs and asks **Allow background AI? [y/N]**; without a terminal it needs `--yes`. Refused when your organization turned background AI off. Wakes the running daemon |
| `watchtower ai background pause` | Pause it; sync and everything you start yourself keep running |
| `watchtower ai local status [--json]` | The state of [On This Mac Only](../concepts/ai-providers-and-cost.md#keep-slack-mail-or-meetings-on-this-mac): what is ticked, whether the local model can work, what waits, a running download, and from when work goes to Claude or Codex, or since when it can |
| `watchtower ai local test [--model <name>] [--json]` | One short prompt on the local model, with its context size. `--model` tests another model without saving it |
| `watchtower ai local set` | Change it: `--enabled`, `--add-source`, `--remove-source` (`slack`, `email`, `meetings`), `--model`, `--server`, `--on-battery`, `--when-unavailable wait\|cloud` ([what happens while the local model is missing](../concepts/ai-providers-and-cost.md#when-the-local-model-is-unavailable)). When turning it off or removing a source lets waiting work go to Claude or Codex, it changes nothing and names the number to pass with `--confirm-waiting`. `--when-unavailable cloud` is saved without that question and covers work that already waits. Refused in a coding agent's shell. On an [always-on host](../start/always-on-host.md) only `--server` and `--on-battery` work; change the rest on your Mac |
| `watchtower ai local models [--json]` | The local models that passed our tests, and whether this Mac has the memory, the disk space and the Ollama version for each |
| `watchtower ai local pull <model>`, `pull --cancel` | Download one of those models into Ollama and show the progress, or cancel the download. A stopped download goes on where it was. Refused in a coding agent's shell |
| `watchtower ai local sent [--json]` | What went to Claude or Codex in the last 30 days because the local model was missing: time, kind of work, sources and provider, never the text |
| `watchtower ai which --provider claude\|codex\|opencode\|agy\|copilot` | The executable of that tool Watchtower would run, as JSON (`provider`, `path`, `found`); the Desktop app asks it, and offers **Connect with Claude** or **Codex** only for one it finds |
| `watchtower ai query --tools connect --connect-service <service> --connect-mode browser\|words\|probe` | One turn of the [connect assistant](../features/connect-with-an-agent.md), run by the app: only that service's connect tools (and Claude in Chrome in `browser` mode, limited to the playbook's sites); refused for a provider that can't guide a connection or that your organization blocks |
| `watchtower usage plan` | Claude plan limits (5-hour, weekly) |
| `watchtower usage plans --json [--now] [--provider all\|claude\|codex\|agy]` | Separate subscription snapshots; `--now` refreshes selected sources, with partial results on failure |
| `watchtower usage llm [--since today\|week\|7d\|30d] [--json]` | AI calls, tokens and cost: Watchtower, your automations, chats, workbenches ([AI providers, models and cost](../concepts/ai-providers-and-cost.md)) |
| `watchtower prompts`, `tune` | Prompt templates and feedback-based tuning |
| `--provider claude\|codex\|ollama\|opencode\|copilot\|agy` | Per-command provider override |

`terminal` and `chat` are helpers the Desktop app calls; `ai` is too, apart from `ai models`, `ai background` and `ai local`.

While a source is ticked in On This Mac Only, a coding agent's shell does not get its raw text. `inbox`, `inbox show`, `inbox task`, `meeting-prep transcript show` and `export`, `automations outputs` and `db shell` are refused there; `kb search`, `tracks show`, `actions list` and a few others leave the text out and say so. Your own terminal works as before.

A daemon started without the app (a [headless host](../features/headless-host.md) included) keeps background AI paused until you run `watchtower ai background allow`; `watchtower status` prints a **Background AI:** line. `config set ai.background_runs` is refused: use `ai background`.

For `usage plans`, `--provider` selects subscriptions, independently of the AI backend. Read-only calls return saved data without creating or migrating a database. Refresh exits 3 when **Subscription plan limits** is off; source/read failures exit 1 with partial JSON (without `--provider`, Antigravity is no failure until its limits have been read once), and SIGINT/SIGTERM use 130/143 when a partial response can be written.
