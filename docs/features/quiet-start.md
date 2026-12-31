# Quiet start: modules, the first screens, new targets and help (2026-12-31)

Board #1451. Specs: `docs/superpowers/specs/2026-12-27-quiet-start-design.md` (the whole), `2026-12-30-module-surfaces-design.md` (modules on Home, in the menu and in Settings), `2026-12-30-short-brief-design.md`. Plan: `docs/superpowers/plans/2026-12-27-quiet-start.md`. Mockups: `docs/design/mockups/{quiet-start,quiet-start-modules,short-brief}/`.

The problem it closes: a new install turned everything on and filled the Inbox before the owner had chosen anything. Now nothing is chosen for them, every part says what it does before it starts, and what they never used can be put away.

This note owns the modules. The other parts are described where their code lives:

| Part | Note | Contract |
|---|---|---|
| Inbox rules: top and fold, the feed, `inbox.setup.get`/`save`, the draft, the setup on the Mac | [inbox-core.md](inbox-core.md) | INBOX-10 |
| The one-time clearing of the old Inbox (`freshstart.Run`, `Daemon.FreshStart`) and what was stored before it (`inbox_fresh_seen`) | [attention-detection.md](attention-detection.md), [history-backfill.md](history-backfill.md), [revoke-purge.md](revoke-purge.md) | INBOX-11, PURGE-02 |
| "Older · N" in Track my threads and Idea finder | [inbox-core.md](inbox-core.md) ("Older") | |
| No second brief on the day of the clearing; a cleared install is not a new one | [first-run.md](first-run.md) | |
| The Set Up Inbox button in a chat answer | [in-app-help.md](in-app-help.md) | |
| The rules on both hosts of an always-on pair | [always-on-hub.md](always-on-hub.md) | AOH-03 |
| Onboarding goals start unchosen | [onboarding-v2.md](onboarding-v2.md) | |
| The first workbench is explained | [workbench.md](workbench.md) | |
| New target: Create, Brainstorm, Split into several | [target-brief-chat.md](target-brief-chat.md) | TGT-BRIEF-02, 03 |
| The "?" on every tab and the help chat | [in-app-help.md](in-app-help.md) | |
| The short brief on the Morning brief card | [mobile-companion.md](mobile-companion.md) (the phone), the short brief's design (rules and limits) | INBOX-10 |

Migration `00290_quiet_start.sql` holds all of its schema: `inbox_rules`, `inbox_setup`, `inbox_fresh_seen`, `module_state`, and columns on `inbox_items` (`rule_action`, `rule_key`, `unlisted_messages`), `track_events` (`source_permalink`) and `chat_conversations` (`brainstorm`). Only new tables and `ADD COLUMN`, in goose's one transaction.

## Modules

A module is a part of the app the owner sets up, removes and brings back. `ModuleTable` (WatchtowerCore, `Services/ModuleTable.swift`) has one row for each of the twelve, in the order every list uses: Workbench, Watchman, Meetings, Catch Up, Digests, People, Memory, Statistics, Tracks, Morning brief, Idea finder, Track my threads. A row holds the name, one sentence, the parts (switch id and need), whether it needs background AI, and its tab. Inbox, Home, Targets, Connections and Automations have no row and cannot be removed.

**A module is not a feature.** The switch stays the Feature Manager's ([feature-manager.md](feature-manager.md)); a module has none (Workbench, Watchman, Meetings, Catch Up, Statistics), one, or two (Digests: `slack-digests`, `stream-digests`; Morning brief: `briefing`, `day-plan`). Tracks and Track my threads share `tracks`.

### State

`module_state` (`module_id`, `set_up_at`, `removed_at`, Unix seconds) is written by the migration and after that only by the Desktop's `ModuleStateStore` (`AppState.modules`), which every window reads. It is `HostLocal` for the always-on hub. `presence(_:)`:

| Presence | When |
|---|---|
| `unknown` | the features list, the connected sources, readiness and `module_state` with the first outputs have not each been read once. Nothing about modules is drawn; tabs keep the ordinary empty state |
| `setUp` | `set_up_at` is set. Never goes back (MODULE-01) |
| `removed` | `removed_at` is set and `set_up_at` is not |
| `closedByOrganization` | the policy forbids every source that would do, or background AI for a module that needs it |
| `notSetUp` | `ModuleNeeds.evaluate` finds a missing step |
| `gettingReady` | nothing is missing and there is no output yet |

**Output** is a real result, not a trace of an attempt. The conditions are written once in the migration's SQL and once in Swift (`ModuleStateQueries.withOutput`); `internal/db/testdata/module_output_cases.json` holds both. Readiness ticks bring new outputs to `outputsChanged`, which marks them set up, removed or not.

`isRemoved` reads the marks alone. They are read when the database opens, before the main screen, so a removed tab does not flash.

### Try

`tryModule` is the first missing step (`ModuleStep`), in this order: the module's switch, a source, the Jira boards, Slack Digests, background AI. For parts with one need (Morning brief) both switches go on; for Digests the first one the policy allows. `openModuleStep` (`AppState+Modules.swift`) leads to Connections, the Jira boards, the consent screen or an explanation; no step opens a macOS panel. Slack Live alone is no source: Try then opens Slack in Connections. Jira counts only with a board chosen.

### Remove and Bring Back

- Offered only while the module is not set up or is closed by the organization. The own switches are turned off first through `FeatureManagerService.disableNow`, dependants the owner agreed to before them, then `removed_at` is written, and only where `set_up_at` is NULL. After any failure one own switch is still on, nothing is marked, and Remove can be pressed again.
- The dialog (`ModuleRemovalQuestion`) names the dependants of all own switches, without the always-on features, and the loss of Jira comment mentions when Stream Digests goes off with Jira connected. With nothing to say there is no dialog. If more would be affected by the time of the answer, nothing changes: "What this turns off has changed. Press Remove again."
- Of Tracks and Track my threads the first one removed only gets the mark; the second also turns the switch off.
- Workbench is refused while its tab lists a terminal ("Delete the terminals in this tab first. They have no other place.").
- **Bring Back** clears the mark only: a switch that Remove turned off stays off, so the module usually returns with Try.
- A removed module also returns when its switch is found on (`bringBackTurnedOn`; of a shared switch only when both modules were removed) and with its first output. So Try on People, Tracks or Track my threads may bring a removed Digests back; the row says so before the press ("Try also brings back Digests.").

### Where it shows

- **Home:** the "Not set up" card ([first-run.md](first-run.md), "The Not set up card").
- **The tab:** `TabEmptyState` draws `ModuleNotSetUpView` in full size; a tab that already holds something (Memory's first pages, short People cards, a recording or a decision in Digests) keeps it, with `TabModuleRow` above. Workbench draws `FirstWorkbenchView` instead (Choose Folder…, Remove).
- **The Inbox:** `InboxNotSetUpLine`, the last line of the Mac's list, "Not set up: Idea finder, Track my threads" with **Show** / **Show less**: Morning brief, Idea finder and Track my threads only, which have no tab. Only under **All**, and only after the Inbox was set up or its setup skipped (`FeedSetup.isNew` is false; a tower that does not say gets no line). It scrolls with the list and stands at the panel's bottom while the list is short; the rows are `ModuleNotSetUpView`, `stacked` when the panel is under 340 pt. It is not a part of the feed, so the iPhone has none.
- **The menu:** `SidebarDestination.isVisible` asks `AppState.moduleTabs` first. Not set up, closed or getting ready: shown. Removed: hidden. Set up or unknown: the feature and source rules of [onboarding-v2.md](onboarding-v2.md). Two removed tabs may stay: Workbench while something needs it (a workbench, a terminal, Watchman's explanation), Digests while it holds a decision. Links, the welcome tour, the icons and the way back to Home use the same function.
- **HIDDEN · N:** one list under the sections (`HiddenItems.merged`) for removed tabs and tabs hidden by hand, each once. Closed at first; absent in the icon rail.
- **Settings → Features → Removed modules:** every removed module, with or without a tab.
- The iPhone has no module rows.

### Limits

- `ConnectedSources` does not tell Gmail from IMAP or Google Calendar from CalDAV. While the policy allows one of the two, a connected account of the other still counts as a source.
- The two losses of a new Slack message around the clearing (D148, the limits in [attention-detection.md](attention-detection.md)) need an always-on host that syncs Slack itself. The ordinary setup cannot make one: Slack has no sign-in for the host ([always-on-hub.md](always-on-hub.md)). So the guide does not describe them.
- "Getting ready" may name Slack as what Ideas waits for, although Idea finder needs no source (#1493).

### Tests

`ModuleTableTests` (Core: steps, needs, policy), `ModuleStateStoreTests` (state, Remove, Bring Back, races), `ModuleTabsTests` (menu, links, tour), `ModuleSurfacesTests` (tabs and Settings), `HomeModuleRowsTests` and `HomeViewTests+Modules` (Home, the 15% limit), `InboxNotSetUpLineTests` (the Inbox's line), `SidebarSectionTests` (the Hidden list). Contracts: MODULE-01 and FEAT-02 in `docs/inventory/features.md`.

## Release notes

The notes of the version that ships the quiet start begin with these lines (plan, Task 20). The first one is fixed:

> This version clears your Inbox once, folders included. Targets, chats, automations and synced messages stay.
>
> - There is no undo. Messages you had not answered are not listed again: look through Slack, your mail and your tracker once.
> - Briefs go too. If today's was already made, the next one comes tomorrow; **Make today's brief** on the Morning brief card makes one now.
> - Tracks and ideas stay. Those with nothing new wait under **Older · N**.
> - Update the always-on host first, then the Mac. Leave the Mac open and online for the first few minutes after the update.
