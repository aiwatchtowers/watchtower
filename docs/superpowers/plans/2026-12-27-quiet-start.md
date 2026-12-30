# Quiet Start Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Status:** approved by the owner (ask #3274, screen 13 with it; the changes of 2026-12-28 to the migration rules and Tasks 1, 11 and 20, ask #1575; the changes of 2026-12-29 to Task 2 follow asks #1600 and #1588 and the spec approved in ask #1604; its §1.1 and §1.2 say how unknown messages are kept since this plan's review; Task 17 as rewritten for the new §4.1, ask #1594; Task 3 and decisions 18–20 and 25 follow asks #1624 and #1631 and the spec approved in ask #1638; Task 5 with decisions 50–51, and what Task 7 takes from it, follow asks #1662 and #1667 and the spec approved in ask #1674; this plan's Task 5 itself, ask #1680; decisions 30–32 and the changes to Tasks 11, 12, 19 and 20 after Task 11's brainstorm follow the spec approved in ask #1654, ask #1660; Task 14 as rewritten for the spec approved in ask #1651, with screen 15).

**Goal:** A new user sees only what is theirs: the Inbox is set up from their own words, unused modules look the same everywhere, a target is created as written, and help is one press away.

**Architecture:** Go owns the Inbox rules: one matching function, its result stored on each item, and every reader takes it from there. The one-time deletion is a daemon step in one transaction, not a migration. The Desktop owns module state and draws the setup, the module rows, the target sheet and the "?"; the short brief is computed in Go, so the Mac and the phone match.

**Tech Stack:** Go 1.26, SQLite (goose, SQLCipher), SwiftUI macOS 14+ with GRDB (`WatchtowerDesktop/`), the generated `WatchtowerInterface/` package, `WatchtowerKit/`, SwiftUI iOS 17+ (`WatchtowerMobile/`).

**Spec:** [docs/superpowers/specs/2026-12-27-quiet-start-design.md](../specs/2026-12-27-quiet-start-design.md) (approved, ask #3271; the changes after Task 1's brainstorm, ask #1565; part 3 revised, ask #1570; §4.1 as rewritten for Task 17, ask #1585; §1.4 and §1.8 with D23, D24, C19–C23, C28, C29, ask #1638; §2.6 as rewritten for Task 14, ask #1651; §1.7 with D70, C70–C74, ask #1683; its `backfill-mentions` row and P12 corrected with Task 9's plan review, ask #1685 and its later rounds). Design and mockups, screens 1–15: [quiet-start](../../design/mockups/quiet-start/design.md). Section numbers (§), P, C and D numbers below are the spec's.

## Global Constraints

- UI words are copied verbatim from the spec and the mockup. Repo text and UI strings are in English.
- One migration file, Task 1. No other task adds one. Its number is one above the highest in `origin/main`, in the umbrella and in every open PR: 00274 is in `main` (PR #1359, merged 2026-12-28), so it was 00275; 00275 and 00276 went to `main` first, so since the merge of 2026-12-29 it was 00277; `main` then took 00277 (`00277_folder_protection_accepted.sql`), so since the merge of 2026-12-30 it is 00278. Task 1 merges `origin/main` into its branch before it writes the file, so 00274 is there first. It is checked before Task 1 merges into the umbrella and again before the umbrella's PR.
- **Lower numbers go into `main` first.** goose refuses a database where a lower number appears after a higher one was applied, and the app then does not open. So while an open PR holds a number below the umbrella's, the umbrella does not merge: that PR merges first or is renumbered above. A gap in the numbers is harmless. The same holds for test databases: when a lower number reaches the umbrella from `main`, they are made again.
- A column found missing later goes into that same file, with `schema.sql`, the snapshots and the AOH declarations, in the task that needs it, and only until the umbrella is in `main`. goose does not replay a file, so every test database that already ran it is made again. Others learn it from git: the merge commit into the umbrella is then named `quiet start TNN: <title> (migration changed)`, and whoever merges the umbrella into a task branch and sees that name deletes their test databases. Go and Swift unit tests make theirs on every run and need nothing.
- At most 20 rules: "Up to 20 rules. Remove 2 to go on" (the number is how many are too many). Nothing is dropped silently.
- Only triggers in `db.InboxFeedTriggers` are matched. No rule ever touches an approval, a reminder or an agent question.
- `inbox_last_processed_ts` is never written by the fresh start.
- The fresh start is one transaction: whole, or not at all. No model call, network or rendering inside a write transaction.
- The setup draft: cheap tier, one call, 90 seconds, words on standard input, writes nothing.
- The Desktop is the only writer of `module_state` after the migration.
- No guard test is relaxed, renamed or split. A guard the spec's table marks "no", or one outside the table, that turns red: stop and ask the owner.
- Tests use a fake clock and a temporary database and never wait on real time. A test that starts a process kills its group in `t.Cleanup`.
- Public repo: neutral samples (`acme`, `example.com`, "Colleague A"), no live data. A repo-built binary never opens the live database.

## Decisions this plan adds to the spec

1. **Folded items are one card**, id `legacy:folded`, group `folded`, title "Folded by your rules", of the existing legacy kind `messages`. Each `LegacyItem` carries the new optional `rule`. An older phone does not know the group and draws the card as an ordinary Messages entry that waits for nothing; it needs no new kind.
2. **Folded rows inside a card written earlier are removed in Go**, from the card's body, while the feed is built. Every client gets this at once.
3. **"Open item" for re-matching** is `status IN ('pending', 'snoozed') AND archived_at IS NULL`: a snoozed item comes back later and must follow the current rules then. **Removing one message** of a channel item matches it again too. A closed item cannot be reopened today; a task that adds reopening must match the item in the same transaction.
4. **The brainstorm mark** is `chat_conversations.brainstorm` (`''`, `open`, `accepted`), in Task 1's migration. So Task 16 waits for Task 1; the rest of part 3 does not.
5. **`inbox.setup.save` refuses a call that came through the hub** with `CodeUnsupported`: `tower.Spec` has no Mac-only flag, so the handler reads `Origin.Transport`.
6. **The draft's standard input is JSON**, `{"words": "...", "important": [{"kind": "person", "id": "..."}]}`: the marked guesses must reach the prompt too.
7. **The fresh start is tried once per daemon process.** After a failure the daemon goes on with the old Inbox and the next start tries again (§1.7). The re-match runs at start and each time the lease comes back.
8. **In a chat whose brainstorm is `open`, a standing trust does not apply.** `Registry.resolveTrust` answers `ask` for such a conversation, so a write tool waits for Approve like a `watchtower-action` block does. The stored trust is not changed and works again once the brainstorm has ended.
9. **The folded card sends 200 rows and more on request** (`FeedRequest.FoldedLimit`), so every folded item can be opened.
10. **The clearing is announced in every state** (spec §1.5): before it, that it will come and why it failed; after it, that it was done, until the owner closes the line.
11. **Between Task 15 and Task 16** a brainstorm chat behaves like today's Enter: it may apply changes by itself and does not ask first. Accepted inside the umbrella only; the umbrella's PR carries both tasks.
12. **Only the accepted text of the chat's own target ends a brainstorm** (or End Brainstorm; spec D22): an applied `update_intent`. No other card does, a write tool's included: the target's text is still being worked out.
13. **The brainstorm mark is written by a Go command**, `chat.set_brainstorm`. No Swift code writes a chat table (`ChatTablesWriteGuardTests`, `docs/inventory/chat.md`).
14. **The help panel has no right panel, so what opens there today opens elsewhere.** The *sources* of an answer are listed in the help panel itself, over the feed; Esc or Close goes back to the feed. Looking at a source therefore leaves no chat. An *artifact*, and **Open the panel** on a browser sign-in card, need the room: they do what **Open in Chats** does and then show the artifact or the browser there. The price is that of **Open in Chats** (§4.1): the work chat is left, so messages queued in it go back to its box and are not sent by themselves; nothing is lost. The help chat's answer goes on, so an agent waiting for the sign-in gets it. The ⌘/ panel is not changed.
15. **What opens the ⌘/ chat today still opens the ⌘/ chat**: Ask AI in the recordings search and a Learn card's prompt put their text into the work chat's box. When the help panel is up, the ⌘/ panel takes its place, also when Ask AI has no text to put. A Learn prompt is a thing to try in the owner's own chat, not a question about the screen, so it does not go to help; what was typed in help stays in its box.
16. **A mark that cannot be read counts as `open`**, in Go and in Swift. A conversation with no row is not a failed read: it is not open, so every other chat keeps its order of trust.
17. **"Allow always" rules of the built-in tools stay in force during a brainstorm** (`connectorpolicy`, `chat_tool_rules`). They cover files, commands and sites and do not change a target directly. `docs/features/target-brief-chat.md` names this limit.
18. **An unfolded item is shown by building the card's document in Go** (spec C19): when the shipped "Waiting for me" document has no row for an item of `OpenInboxItemsTx` (limit 200), its list is built anew from those items for this feed, by one Go function over the same budgeted fields `attention.waiting` returns (`waitingItems`), pinned against the shipped recipe's output by a test. The output is read even when done or dismissed; nothing missing keeps it closed. A card built this way, stored open or closed, has no `done` and `dismiss` actions. It reads everything, the senders' names too, through the feed's own transaction: the database has one connection, so `DB.InboxMentionSenderNames` as it is would wait for the feed for ever. It gets a variant that takes the transaction, and `waitingItems` takes its reader as a parameter. An overridden copy is not rebuilt; its folded rows still leave it (C21). The stored card is not changed, so its content hash and the run's fingerprint stay as they are.
19. **Two clauses instead of one.** `openInboxClause` is what waits (no folded items). A second one without the rule says what is open; `reffacts.go` reads `Open` from it and `Waits` from the first (spec C20).
20. **`Feed.Setup` and `Feed.Folded` reach the phone on the root `inbox_folder` record**, as optional fields. The hub publishes folders and cards only, and the phone builds its feed from the fields `HubTransport.assemble` names, so Task 3 changes both ends; Task 6 only draws.
21. **`inbox.setup.save` runs only for the signed Mac app** (spec C24), checked with `Origin.Desktop` before the write transaction, as `notifications.set_route` does. The hub gets `CodeUnsupported` (decision 5), another socket caller `CodeNotPermitted`.
22. **A stale save answers `CodeChanged`.** T7 tells it from every other refusal by that code, reads `inbox.setup.get` again and keeps the words.
23. **The save is one transaction with the request ledger.** `db.SaveInboxSetupTx` does the work inside the command's `Ctx.Write`; `SaveInboxSetup` calls it in a transaction of its own. Otherwise a retry after a lost answer would be refused as stale although it was saved.
24. **An unreadable rule is kept by its key** (spec C25). `SaveInboxSetupTx` reads the stored rules in its transaction; a rule sent with the key of an unreadable one and no lists keeps its row, only `position` may change. Any other rule with no lists is `ErrEmptyRule`, as before.
25. **`RefFacts.Top`** (optional, `omitempty`, `swift:"zero"`) tells the apps that a row is raised. `InboxListEntry` carries it, and Home's New list reorders only the places held by messages (spec C29). The present `HomeWaitingModelTests` stay as they are.
30. **A module row names its own switches and its needs as sets**, evaluated by a pure function over `ReadinessInputs`, not by one readiness feature (spec C34): Digests and Morning brief have two switches, five modules have none (spec §2.2, C30).
31. **Remove is two calls**: `removalDependents` for the dialog, then `remove` with the owner's answer. One call could not ask. The second answer passes the named ids to `disableNow` one by one, never `--with-dependents`, which would also turn off Attention detection (spec C33).
32. **Remove judges by the switches, not by the error slot.** After the calls the features list is read again, and the mark is written only if every switch that had to go off is off. Another change in flight: nothing happens and the reason is the present "busy" text. A switch or a dependant that stayed on: no mark, and the reason names what is already off and what is still on. The dependants go off first and the module's own switches last, so after any failure one of its own switches is still on: Remove again asks the same question about what is still on, also after the app was restarted, and nothing has to be remembered. All off but the daemon did not restart: the module is removed, and the app-wide banner with **Retry** says that the restart failed. Today only turning a built-in **on** sets that banner (`setBuiltinEnabled`); Remove passes `disableNow` a restart that sets `daemonStartFailure` in the same way. Until Retry works the old process may still run with the old switches; the banner is what says so.

50. **`Draft.Wishes` holds finished lines, not only the owner's words** (spec C51). T7's `wishes: [String]` stays as it is.
51. **One label builder, two wordings.** `InboxRuleLabel` and the wipe's `inboxRuleLabel` share their code. The draft says "Messages to you …" and "Tickets assigned to you", as screen 2 does; the wipe's texts and their guard (`TestPurge02_RunCleansTheInboxRulesTwice`) do not change.

Numbers 26–29, 33–49 and 52–69 are not used; Task 9 was given 70 and up.

70. **`Snapshot` asks the database, it does not hold the table.** `Load` reads `T` only; `Seen` is one read bound on every column of the primary key. The table has a row for every stored mail, event, issue and comment, and a pass has few candidates. For a Google event the account is `account_id IN (SELECT 0 UNION ALL SELECT id FROM google_accounts)`: one point read per connected account, never a walk over the account's mail. `Load` runs after the detector's own read, so a fresh start committed in between is noticed. One committed after `Load`, while a pass of another process (`watchtower inbox` by hand) is still writing, is not: that pass can add an old item to the cleared Inbox. This is the spec's rule for races, what commits after the deletion is kept, and nothing new is lost.
71. **`freshstart` owns the refs.** Task 10 writes rows with the same helpers and SQL expressions the detectors look them up with: mail `<id>` (Gmail) and `<uidvalidity>:<folder>:<uid>` (IMAP); event `calendar_events.id`; issue the Jira key and the Linear issue id; comment the comment id.
72. **The Slack rule is one function** (spec C71), `Snapshot.MessageSeen(syncedAt, tsUnix)`, for the detectors and `BackfillMentions`. Candidates carry the raw `synced_at`. `internal/sync` is not changed.
73. **A kept event's row moves to account 0** by an `UPDATE` of its `account_id`, before the account's other rows are deleted. In the Google purge it is a chunked step after the events' own delete, so only kept events still have a row in `calendar_events`. The step matches rows still under the account and with no row under 0 yet, so every chunk moves new rows, a resumed purge goes on, and its count form ends at 0. `DeleteGoogleAccount` runs one statement in its transaction. The always-on host's journal logs the move as a delete of the old key and an upsert of the new one.
74. **The daemon's own mention backfill** (`onSlackBackfillDone`) leaves out each Slack account whose `history_backfill` row stopped before `T`: `done_at` of a `done` row, `updated_at` of an `off` one. An account with no row goes by the common rule. The accounts to leave out are an argument of `BackfillMentions`; the CLI passes none, so a run by hand covers every account. When `T` or the rows cannot be read, the step returns the error, no stamp is written, and the next Step tries again. With every account left out the step counts as done.

Task 13 was given 90 and up.

90. **The entries of Task 13 are two, not five.** With no workbench, Home has no workbench block and no menu has an item for adding one; the tab, Home's Try and Watchman only open the Workbench tab. What could open the panel was the empty state's button and the folder button over the list. So `WorkbenchEntry` is `openFolder` and `chooseFolderButton`, and `Views/Home` is not touched.
91. **The Workbench tab has its own view, `FirstWorkbenchView`**, not `TabEmptyState`: it follows the list of workbenches, not the module's state, which never goes back after the last workbench is deleted. `ModuleRemoveButton`, taken out of `ModuleNotSetUpView`, is shared by both.

Task 12 was given 120 and up.

120. **Tabs are decided by one value, `ModuleTabs`**, built in `AppState+Modules`. The menu, the icons, the links and the way back to Home take it as a parameter, so none of them can forget a removed module.
121. **The marks are read when the database opens**, apart from `presence`, which stays unknown until all four reads (spec C32). Otherwise a removed tab would flash at every launch.
122. **A switch that is on brings a removed module back only after the features list was read again.** A list that was on its way while Remove ran still says "on". Of a shared switch it counts only when every module that has it is removed.
123. **The unfolded state of Home's card lives in the view**, which goes away with the tab.

## Review Focus

- **An item is snoozed, the rules change, then the snooze ends:** it follows the rules of now, not of then (T2 `TestSnoozeEnds_FollowsCurrentRules`).
- **Boris asks in a thread, then a folded person answers there:** the thread stays visible (T2 `TestRules_ThreadKeepsEarlierSenders`).
- **A person named in a rule wrote from two Slack accounts, or by mail in another letter case:** the mail address matches in any case; the other Slack account is another sender, and its messages stay visible (T2 `TestMatch_EmailCaseAndSecondAccount`).
- **The words are empty and one guess is Important:** Set Up Inbox works and gives a rule; with no words and no marked guess it is disabled (T7 `testSetUpNeedsWordsOrAGuess`).
- **The owner removes the last rule in Learned Rules:** every folded item comes back into the list, and setup does not open again (T4 `TestSetupSave_NoRulesUnfoldsAndStaysSetUp`).
- **The app is open on a card when the fresh start deletes it:** the pane closes with "no longer in the Inbox", and nothing else is pressed by mistake (T10 `testOpenCardGoneAfterFreshStart`).

## Branches, lanes and gates

`feature/quiet-start` is the umbrella. Each task has its own branch `feature/quiet-start-tNN` and its own worktree, and is merged into the umbrella with `git merge --no-ff` after its review.

| Lane | Tasks | Can start |
|---|---|---|
| A, Inbox | T1 → T2 → T3, T4 → T5, T6 → T7 → T8; T9 → T10 | at once |
| B, modules | T11 → T12, T13, T14; then T19 | after T1 |
| C, new target | T15 → T16 | T15 at once, T16 after T1 |
| D, help and brief | T17, T18 | at once |
| last | T20 | after everything |

T3 and T4 may run side by side after T2. T7 does not wait for T17: T17 only removes the reaction "?" from the Inbox header, and whoever merges second keeps both changes. T9 waits for T3. T10 waits for T4, T7, T8 and T9 and is the last task of part 1 to merge. T19 (lane B) also waits for T7 (lane A). T18 and T3 both edit `internal/inboxfeed` and the tower API: whoever merges second runs `make gen-interface` again and never merges generated files by hand.

**On another computer.** Clone, `git fetch`, `git switch feature/quiet-start`, `make hooks` once, then `git worktree add ../qs-tNN -b feature/quiet-start-tNN`. Read this plan, the spec, the design and the `docs/features/` note the task names. The Watchtower board is local to one Mac, so progress is kept in git: **the merge commit into the umbrella is named `quiet start TNN: <title>`**, and `git log --merges feature/quiet-start` shows what is done. Before starting a task, push its empty branch: a branch on the remote means the task is taken. Before merging, fetch and merge the umbrella into the task branch; after merging, push the umbrella. If the push is refused, fetch, merge, run the task's tests again, push. Never force.

**Checks.** An implementer runs only the commands its task names, plus `make lint-diff` (Go) or `make lint-swift` (Swift). The implementer is the `implementer` agent; the reviewer's list is `docs/review/review-rules.md`, and `codex-review` runs beside it on the same range.

**Gate before a task merges into the umbrella, and once more on the umbrella before its PR.** Save every output to a file and read the exit code. If a command fails, find the cause before running it again.

```bash
gofmt -l cmd internal && go build ./... && go vet ./...
make test && make lint-all && make test-scripts && make hub-smoke
make test-race SHARD=1/3   # then 2/3 and 3/3
make test-codeindex-full && make deck-test && make chattext-test
go test ./docs/guide/ ./internal/kb/ ./internal/chat/ ./internal/learn/ ./internal/connectplay/
make test-swift && make test-swift-strict-pool
scripts/fetch-monaco.sh && make editor-bridge-check
make mobile-build && make mobile-test   # StoreKit suites need an iOS 26.4 simulator
scripts/leak-check.sh origin/main..HEAD
```

Compare the list with `.github/workflows/*.yml` before the first gate: the workflow files win. The Linux jobs cannot run on a Mac; name them in the report.

**Guard suites a filtered run misses.** The spec's table "Guard tests that read the touched code" says for each guard whether it should turn red and how to mend it; the task that changes the code mends it in the same commit. Every brief names those that apply: `go test ./cmd/ -run 'LocalOnly|ModelCommands|ReplySchema|LIVE01' -timeout 20m`, `go test ./internal/db/ -run 'LIVE01|Schema|AllTables|Purge02'`, `go test ./internal/aoh/...`, `go test ./internal/tower/...`, `go test ./internal/prompts/ ./internal/chat/`, `make kit-test`, `make interface-test`.

---

### Task 1: The migration

**Depends on:** none. **Weight:** hard. **Covers:** §1.1, §2.2 (first two bullets), P16, P18 (first half), P18a (migration).

**Files:**
- Create: `internal/db/testdata/module_output_cases.json`, `internal/db/migrations/00278_quiet_start.sql` (the number by the rule in Global Constraints), `internal/db/quiet_start_migration_test.go`
- Modify: `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), `internal/aoh/journal/tables.go`, `account.go`, `internal/aoh/config/{publish,apply}.go`, `internal/db/account_purge_steps.go`, `calendar_accounts.go` (`DeleteCalendarAccount`), `email_accounts.go` (`DeleteEmailAccount`)
- Regenerate: schema golden, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`, AOH golden rows
- Test: also `internal/aoh/journal/tables_test.go`, `account_purge_steps_test.go`

**Interfaces — Produces:** the tables and columns of §1.1 with those exact names, plus `chat_conversations.brainstorm TEXT NOT NULL DEFAULT '' CHECK (brainstorm IN ('', 'open', 'accepted'))`. Module ids in `module_state`: `workbench`, `watchman`, `meetings`, `catch-up`, `digests`, `people`, `memory`, `statistics`, `tracks`, `morning-brief`, `idea-finder`, `track-my-threads`.

Follow the `add-migration` skill. Only new tables and `ADD COLUMN`, so no table rebuild. CHECKs on `action`, `origin`, `state`, `fresh_start` and `id = 1`. `set_up_at` and `removed_at` are Unix seconds. A module has output when one of these holds a row; one `INSERT … SELECT` each:

| Module | Output |
|---|---|
| `workbench` | `projects` |
| `watchman` | `watchman_arming` or `watchman_workbenches` |
| `meetings` | `calendar_events` or `meeting_transcripts` |
| `catch-up` | `catchup_recaps` with `status = 'ready'` and a non-empty `topics`, `decisions`, `meetings` or `needs_you` in `body_json` (JSON that is not valid counts as empty, here and in `topics_json`) |
| `digests` | `digests` with a non-empty `summary`, or `stream_digests` with a non-empty array in `topics_json` |
| `people` | `people_cards` with `status = 'active'` |
| `memory` | `memory_nodes` with `type != 'entity'` |
| `statistics` | `messages` |
| `tracks` | `tracks` |
| `morning-brief`, `idea-finder`, `track-my-threads` | `automation_outputs` of that built-in; Morning brief also `briefings` or a `day_plan_items` row with `source_type NOT IN ('manual', 'calendar')`, Idea finder also `ideas` with `source = 'mined'`, Track my threads also `tracks` with `origin = 'auto'`. A succeeded run alone does not count |

Task 11 reads the same table to set the mark later. The conditions are written once in SQL here and once in Swift there, so both are tested on one file, `module_output_cases.json`: each case has a name, the rows to insert and the full list of modules they set up. A JSON column is read only behind `json_valid`, because SQLite's JSON functions fail on broken text and would fail the whole migration.

- [ ] **Step 1: Write the failing tests**

```go
func TestQuietStart_EmptyDatabase(t *testing.T)
// state "new", fresh_start "none", fresh_start_at 0; module_state has no row with set_up_at
func TestQuietStart_UsedDatabase(t *testing.T)
// one subtest per trigger, each alone gives fresh_start "pending":
//   inbox_items row; briefings row; automation_outputs kind inbox; owner folder.
// An automation_outputs row of kind report alone gives "none"
func TestQuietStart_ModulesWithOutputAreSetUp(t *testing.T)
// the positive cases of module_output_cases.json, one for EACH source in the table above, not one per module
// (watchman_arming and watchman_workbenches, calendar_events and meeting_transcripts, each of the four recap lists,
// digests and stream_digests, automation_outputs of each built-in, briefings, day_plan_items, ideas, auto tracks).
// The set of modules is compared whole: usually one; an auto track gives tracks and track-my-threads,
// a watchman_workbenches row gives watchman and workbench, because it needs a projects row
func TestQuietStart_AttemptsAreNotOutput(t *testing.T)
// the negative cases of the same file; the listed module is not set up: a building, a failed and a ready but empty recap (catch-up);
// an insufficient_data card (people); an owner idea and a chat-born one (idea-finder); a custom track
// (track-my-threads; the tracks module is set up by it); a day plan with no items and one with only manual and calendar items
// (morning-brief); entity nodes only (memory); a digest with no summary and a stream digest with no topics (digests); a succeeded run with no output (each of the three built-ins).
// Broken JSON in body_json and in topics_json: the migration succeeds, catch-up and digests are not set up,
// and a good row beside the broken one still counts
func TestPurge02_FreshSeenGoesWithItsAccount(t *testing.T)
// two google accounts, a caldav and an imap account: deleting one removes only its rows
func TestAOH_FreshSeenAndRulesAreRemapped(t *testing.T)
// a caldav event's ref and account_id, and a rule's senders and channels, map to the host's account ids
```

Rows are inserted at the version before this file and then migrated, as the existing migration tests do. The tests hold the file's number in one constant and take the version before it from the embedded list, so renumbering changes the file name and that constant only.

- [ ] **Step 2:** Run `go test ./internal/db/ ./internal/aoh/... -run 'QuietStart|Purge02|AOH'`. Expected: FAIL, no such table.
- [ ] **Step 3:** Write the migration and declare every table: `inbox_rules`, `inbox_setup` class Config; `inbox_fresh_seen` class Journal with its account by `@source` and `ref` by `@calendar_id`; `module_state` HostLocal. The JSON arrays of `inbox_rules` need a remap of each element: add a rule beside `@learned_rule_scope` in `account.go`, reusing its Slack id mapping; mail addresses and `kinds` pass unchanged.
- [ ] **Step 4:** Regenerate: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`. Then run `go test ./internal/db/ ./internal/aoh/... ./internal/inboxfeed/`. Expected: PASS. If `internal/aoh/journal/automation_runs_rebuild_test.go` fails, let it replay the new file; its assertions stay.
- [ ] **Step 5:** Commit `feat(db): quiet start tables`.

**When it fails:** goose runs the file in one transaction, so a failure or a killed process leaves the version before it and the next open starts over. A waiter gets `db.ErrMigrationInProgress`. Test `TestQuietStart_FailedMigrationLeavesOldSchema`: with a table named `inbox_rules` already present the migration fails and `inbox_items` has no `rule_action`.

---

### Task 2: Rules: matching and every writer

**Depends on:** T1. **Weight:** hard. **Covers:** §1.1 (the rules when an account's data is wiped), §1.2, §1.3, P1, P2, P2a, P2b, P3, P3a, `INBOX-10` (matching part).

**Files:**
- Create: `internal/inboxrules/match.go`, `internal/inboxrules/match_test.go`, `internal/db/inbox_rules.go`, `internal/db/inbox_rules_test.go`
- Modify: `internal/db/inbox.go:64` (`CreateInboxItem`), `:115` (`UpdateInboxItemSnippet`), `:331` (`DeduplicateThreadInboxItems`), `internal/db/inbox_mentions.go:246,253`, `internal/db/slack_deletions.go:90`, `internal/db/models.go` (`InboxItem.UnlistedMessages`), `internal/inbox/pipeline.go` (`surfaceGroup`, `foldInto`), `internal/daemon/aoh_gate.go`, `cmd/sync.go` (before `wireBuiltins`, :1419)
- The column `inbox_items.unlisted_messages TEXT NOT NULL DEFAULT ''`: `internal/db/migrations/00278_quiet_start.sql`, `schema.sql`, both snapshots, `internal/aoh/journal/tables.go` (the column, and the account mapping of `unlisted_messages:$[*].sender` and `mentions:$[*].sender`) with its golden rows. The merge into the umbrella is named `quiet start T02: … (migration changed)`
- Modify, for the wipe: `internal/purge/run.go`, `internal/db/google_accounts.go` (`DeleteGoogleAccount`), `internal/db/email_accounts.go` (`DeleteEmailAccount`), `docs/features/revoke-purge.md`, `docs/inventory/account-purge.md` (a changelog line; `PURGE-02` is extended)
- Test: `internal/daemon/aoh_gate_test.go`, `internal/purge/run_test.go`

**Interfaces — Produces:**

```go
package inboxrules // imports no internal/db, so db can import it

type Rule struct {
	Key, Action, Label, Origin           string
	Senders, Channels, Projects, Kinds   []string // projects are "jira:KEY" or "linear:KEY"
	Position                             int
}
type Item struct {
	Trigger, Channel, Project string // Project "" when not a ticket
	Messages []Message               // one per message the item holds; at least one
}
type Message struct{ Sender, Kind string } // Sender "" for Jira and Linear; both "" = not known

const MaxRules = 20
var ErrTooManyRules, ErrEmptyRule error
func Validate(rules []Rule) error
func Match(rules []Rule, item Item) (action, ruleKey string)

package db

type InboxSetup struct {
	State, Words                string
	Revision, FreshStartAt      int64
	FreshStart, FreshStartError string
}
func (db *DB) InboxSetup(ctx context.Context) (InboxSetup, []inboxrules.Rule, error)
func (db *DB) SaveInboxSetup(ctx context.Context, state, words string, revision int64, rules []inboxrules.Rule) (int64, error)
// ErrInboxRevisionConflict when revision is not the stored one
func (db *DB) RematchOpenInboxItems(ctx context.Context) (changed int, err error)
// PurgeInboxRules takes one account's people and channels out of the rules
// (source: slack | google | imap; another source changes nothing).
func (db *DB) PurgeInboxRules(ctx context.Context, source string, accountID int64) (changed int, err error)
```

`kinds` from triggers: `mention`, `dm`, `thread_reply`, `reaction` as they are; `jira_assigned`, `linear_assigned` → `assigned`; `jira_comment_mention`, `linear_comment_mention` → `comment`; `email_received` → `email`. `Item.Messages` is the entries of `mentions` plus the pairs of `unlisted_messages`; when both are empty, `sender_user_id` and the trigger. An entry of `mentions` with an empty text is a deleted message (the detectors never store an empty one) and is left out, unless all are empty.

`CreateInboxItem` fills `unlisted_messages` from the item's sender and trigger when a Slack thread item comes without it (`backfill-mentions`). `UpdateInboxItemSnippet` takes the messages of the new group as one more argument and adds their pairs. The pairs come from every message of the group, not only the last one. `AppendInboxMentions` and the creation of a channel item add the pairs of the messages that `PackInboxMentions` drops, so it returns them too. `DeduplicateThreadInboxItems` becomes one transaction that adds the messages of the closed items to the one that stays.

**A message nobody knows** is the empty pair, `Message{}`: a rule that names senders or kinds does not match it, one that names only channels does. So `fold` needs no special case, and `top` works by the known messages beside it. One function, `itemMessages`, gives an item its messages, and it adds the empty pair in these cases:

- `unlisted_messages` is `''`, and the item is a Slack thread or has `mentions_earlier > 0`;
- `unlisted_messages` is not valid JSON;
- `mentions` is not valid JSON.

In the first and the third case, and for a thread in the second, the item's own sender and trigger are added too. A writer that adds a message to an item, or merges two, starts from what `itemMessages` gives and stores in `unlisted_messages` all of it that `mentions` does not list, so the empty pair and every known sender stay. That is the only way `''` or a broken value is replaced.

Every writer in the Modify list reads the rules and writes `rule_action` and `rule_key` in the transaction of its own write, through one helper `applyInboxRules(tx, itemID)`. `CreateInboxItem` keeps its signature and becomes one `WithTx`. A match writes only when the result differs and never touches `updated_at` or `read_at`: `updated_at` is the clock of the 14-day archiving.

`internal/purge` calls `PurgeInboxRules` before the steps of `PurgeSteps` and again after them, on every run of a purge, so an interrupted one repeats it. `DeleteGoogleAccount` and `DeleteEmailAccount` do the same inside their own transaction.

The other places that write `inbox_items` need no matching. They change the status, priority, read mark, target link, snooze or `waiting_user_ids` (`inbox.go`, `inbox_writes.go`, `catchup_store.go`, `internal/inbox/pipeline.go`), clear the text of a deleted mail or ticket (`email_accounts.go`, `gmail.go`, `jira_deletions.go`), delete whole rows (`gmail.go`, `slack_purge.go`, `account_purge_steps.go`, `wipe_llm.go`), or write only `target_due` (`targets.go`, `targets_remind.go`). Rows that arrive from the other host bring their result with them and are repaired by the step below. The Desktop writes no `inbox_items` row itself.

- [ ] **Step 1: Write the failing tests**

```go
func TestMatch(t *testing.T) // table; name → want action
// empty rules → ""
// sender+kind both must match; one of two senders is enough
// project "jira:DEMO" does not match Linear DEMO, nor Jira DEMO2-1
// person-only rule never matches a Jira item
// channel item by A and B: top A → top; fold A → ""; fold A,B → fold
// dm: fold kinds [dm] → ""; fold senders [A] → fold; top kinds [dm] → top
// top position 5 beats fold position 1; two tops → lower position's key
// target_due with a rule that would match everything → ""
// an unknown message beside A's: fold senders [A] → ""; fold kinds [mention] → ""; fold channels [C] → fold; top senders [A] → top
// thread by A and B: top B → top; fold A → ""; fold A,B → fold; fold kinds [thread_reply] with a mention in it → ""
func TestMatch_EmailCaseAndSecondAccount(t *testing.T)
func TestValidate(t *testing.T) // 20 ok; 21 → ErrTooManyRules; four empty arrays → ErrEmptyRule

func TestRules_SaveThenDetector(t *testing.T)     // P2: new item gets the new rule
func TestRules_DetectorThenSave(t *testing.T)     // P2: stored item is re-matched
func TestRules_MergeChangesResult(t *testing.T)   // fold A; B writes in the same channel item → ""
func TestRules_DeletedMessageRematches(t *testing.T) // B's message is deleted → folded again
func TestRules_ThreadKeepsEarlierSenders(t *testing.T) // B mentions, folded A replies, in one cycle and in two → ""; top B stays top
func TestRules_ThreadDuplicatesKeepTheirSenders(t *testing.T) // two pending items of one thread, by B then by folded A → the one left is ""; the same when B's item is from before the update ('') and comes back from a snooze;
// with top B the one left is top in both cases
func TestRules_BrokenLists(t *testing.T)
// mentions, then unlisted_messages, not valid JSON: top by a known sender → top; fold by sender → ""; both the same after the next message and after a merge
func TestRules_OldThreadItemIsNotFolded(t *testing.T) // unlisted_messages '', and still after a new reply by folded A
func TestRules_BusyChannelIsFolded(t *testing.T) // 25 messages by A → fold; one by B among those that fell off → ""
func TestRules_UnreadableRuleMatchesNothing(t *testing.T)
func BenchmarkRematchOpenInboxItems(b *testing.B) // 5,000 open items, 20 rules, every result changes: under 200 ms; if not, stop and ask the owner
func TestSnoozeEnds_FollowsCurrentRules(t *testing.T)
func TestPurge02_InboxRulesLoseTheAccount(t *testing.T)
// accounts 1 and 11; a rule only of account 1 is deleted, a shared one keeps the rest and gets a new label, one with no names and one with broken JSON stay;
// the revision goes up each time, so a save from an older screen is refused, also with no saved rules; items are matched again; a second run changes no rule;
// Google and mail channels; an address no other mailbox has goes, one another mailbox has stays, in any letter case;
// a rule with the address saved between the two passes, and with the messages already deleted, goes too
func TestInboxWriters_AreAllDecided(t *testing.T)
// reads the Go sources and WatchtowerDesktop/Sources, WatchtowerKit/Sources: every INSERT or UPDATE of inbox_items is in a list that says "matches" or why it need not; a new writer fails it
func TestAOH_InboxMessageSendersAreRemapped(t *testing.T) // mentions and unlisted_messages; '', the empty pair and a broken value pass as they are
func TestRules_StaleSaveWritesNothing(t *testing.T) // P3: ErrInboxRevisionConflict; rules, state, items as before
func TestRules_FaultRollsBack(t *testing.T) // fault("…") as in wipe_llm.go, at each statement of the save
func TestRematch_RepairsAndIsQuiet(t *testing.T) // a stale row is fixed, its updated_at and read_at stay; a second call changes 0 rows

func TestLeaseBack_RematchesOnce(t *testing.T) // fake LeaseSource: held at start → 1; lost → 0; back → 1 before the first gated phase
func TestLeaseHeld_RematchesWhenTheRulesChange(t *testing.T)
// held all along: other rules → 1 more at the next gated phase; the same rules → none; not held → none; a failed step runs again
```

- [ ] **Step 2:** Run `go test ./internal/inboxrules/ ./internal/db/ ./internal/purge/ ./internal/daemon/ ./internal/aoh/journal/ -run 'Purge02_Inbox|InboxMessageSenders|Match|Validate|Rules_|Snooze|Rematch|Writers_|LeaseBack|LeaseHeld'`. Expected: FAIL.
- [ ] **Step 3:** Implement. In the daemon add

```go
// SetOnLeaseHeld sets the step that runs before any gated work each time
// this process begins to hold the writer lease; an unlinked daemon holds it
// from the start.
func (d *Daemon) SetOnLeaseHeld(step func(context.Context))
// RunLeaseHeldStep runs it now if the lease is held. cmd/sync.go calls it
// before wireBuiltins.
func (d *Daemon) RunLeaseHeldStep(ctx context.Context)
```

Call it also in the held branch of `leaseAllows` and in `AutomationsWriter`, serialised by a mutex as `ensureBuiltinsSwept` is; ask the lease again after it. A failed step is logged, leaves the phase to run and is tried again at the next gated phase. The step's phase name must not enter the phase order: `TestAOHGatedPhasesWrapped` and the `topLevelCallOrder` tests stay green unchanged. Here the step calls `RematchOpenInboxItems`; T10 puts the fresh start before it. While the lease stays held, the re-match runs again when the rules differ from the ones it last ran with: this is how the always-on host follows rules that reach it later. That check is one read of `inbox_rules` per gated phase, outside a write transaction; the fresh start is not run again by it.
- [ ] **Step 4:** Run the same command, then `go test ./internal/db/ ./internal/inbox/ ./internal/purge/ ./internal/daemon/ ./internal/aoh/...`. Expected: PASS, `TestInbox04`, `TestInbox09_*` unchanged. Then run the benchmark, which no test run starts: `go test ./internal/db/ -run '^$' -bench RematchOpenInboxItems -benchtime 10x`. Write its time per run into the task's report and the board; 200 ms or more: stop and ask the owner.
- [ ] **Step 5:** Commit `feat(inbox): rules decide top and fold`.

**Writers and races:** detectors (any process), the save, the wipe of an account, the repair step. `BEGIN IMMEDIATE` puts them in a row; the last one always read the current rules. **Failures:** a failed match write rolls the item back and the detector's watermark stays, so the item is found again; a failed repair is logged and runs again at the next gated phase; a failed clean-up of the rules fails that run of the wipe, as any step of it, and the next run repeats it.

---

### Task 3: Readers: feed, Waiting for me, counts

**Depends on:** T2. **Weight:** hard. **Covers:** §1.4, D23, D24, C19–C23, C28, C29, P4, P4a–P4f, P5. P4g is checked in Task 6 (`testOldClientDrawsFoldedCardAsMessages`).

**Files:**
- Modify: `internal/db/inbox_open.go`, `internal/tower/api/inbox.go`, `internal/inboxfeed/{build,cards,counts,legacy,reffacts,groups,limit,changetables}.go`, `internal/automations/builtin/waiting.go:82-108`, `internal/tools/automation_reads.go` (`list_inbox`), `internal/hub/slices/sources/inbox.go`, `WatchtowerMobile/Sources/Features/Inbox/HubTransport.swift` (`assemble`), `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/InboxQueries.swift` (`unreadOpenMessageCount`), `internal/db/inbox_mentions.go`, `internal/db/inbox.go` (`GetInboxItemsForBriefing`), `cmd/inbox.go` (the `folded` mark), `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/HomeFeedQueries.swift:84,106`, `WatchtowerDesktop/Sources/Views/Home/HomeWaitingZoneView.swift`, `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/{InboxListEntry,InboxListModel}.swift` (carry `top`), the Mac's reading pane, which reads the stored row and not the feed (`InboxRecords.shown`, `AutomationOutputCard.showing`, `ActionStripViewModel.readFeed`; found while coding), the places that draw a card's Done and Dismiss (`InboxReadingPane`, `InboxRowContextMenu`, the phone's `InboxCardDetailView.hasDone`), `docs/inventory/inbox-pulse.md` (`INBOX-10`), `docs/features/inbox-core.md`
- Fixtures: `internal/inbox/testdata/open_items.json`, `internal/inboxfeed/testdata/inbox_feed_cases.json`
- Test: `internal/db/{inbox,inbox_open}_test.go`, `internal/inboxfeed/{build,counts,limit,changetables,cases}_test.go`, `internal/automations/builtin/waiting_test.go`, `internal/hub/slices/sources/inbox_test.go`, `internal/tools/automation_reads_test.go`, `cmd/inbox_test.go`, `WatchtowerDesktop/Tests/Core/HomeFeedQueriesTests.swift`, `WatchtowerDesktop/Tests/HomeWaitingModelTests.swift`

**Interfaces — Produces:**

```go
// api/inbox.go, all optional (omitempty, swift:"zero"); FeedVersion stays 1
GroupFolded CardGroup = "folded"
type FeedSetup struct {
	State           string `json:"state"`
	FreshStart      string `json:"fresh_start"`
	FreshStartAt    int64  `json:"fresh_start_at,omitempty" swift:"zero"`
	FreshStartError string `json:"fresh_start_error,omitempty" swift:"zero"`
	Waiting         int    `json:"waiting"`
}
// Feed:       Setup *FeedSetup `json:"setup,omitempty"`; Folded int `json:"folded,omitempty"`
// LegacyItem: Rule string `json:"rule,omitempty"` — the rule's label
// FeedRequest: FoldedLimit int `json:"folded_limit,omitempty"` — 0 = 200
// Card:       Unwritten bool `json:"unwritten,omitempty"` — built for this feed (C19): no Done or Dismiss
// RefFacts:   Top bool `json:"top,omitempty"`

// internal/db
func FoldedInboxItemsTx(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]OpenInboxItem, error)
```

`openInboxClause` gains `AND rule_action != 'fold'`, so its callers follow; ordering becomes `rule_action = 'top'` first, then as today. The order is one constant beside the clause, and the unread counts of the Messages entry (`counts.go`, `InboxQueries.unreadOpenMessageCount`) pick their 200 by it, so they never count a message the list leaves out. `internal/inboxfeed/groups.go` puts `folded` after Earlier. The folded card has `Waiting` 0, `Unread` false, no facts that wait, newest first; `Feed.Folded` is the full count. It holds the newest `FeedRequest.FoldedLimit` rows, 200 when the field is 0 or absent. `Setup.Waiting` counts everything that waits, without the limit of 200, approvals left out. A folder's own list shows the folded card only under the root folder, and not while "Waiting for me" is turned off (C22). `Limit` and `FoldEarlier` never cut it. Its rows have `Open` true and `Waits` false (decision 19). Removing folded rows from the card of "Waiting for me" also rebuilds its `Body` and `Preview`; `ContentHash` stays the stored one. Rows of a `top` item come first in that card and in the Messages entry, also in a card stored before the rule.

- [ ] **Step 1: Write the failing tests**

```go
func TestOpenInboxItems_LeavesFoldedOutBeforeTheLimit(t *testing.T)
// 200 folded newer items and one older open one: the open one is returned
func TestOpenInboxItems_TopFirst(t *testing.T)
func TestFeed_FoldedCard(t *testing.T)
// 3 folded: group "folded", last in the feed, Waiting 0, Rule on each row, Folded == 3, folder counts and badge without them
func TestFeed_FoldedLimit(t *testing.T) // 450 folded: 200 rows by default, 400 with 400, 450 with 600; Folded is 450 each time
func TestFeed_OldCardHidesFoldedRows(t *testing.T) // body written before the rule: row gone, other rows byte-equal
func TestFeed_RulesNeverHideAnApproval(t *testing.T) // P5: every kind of rule present; same approvals as without rules
func TestFeed_SetupFields(t *testing.T) // new, rules, skipped; pending with an error, done with its moment; Waiting is the number of open items
func TestWaitingFingerprint_FoldedItemStartsNoRun(t *testing.T) // fingerprint unchanged
func TestListInbox_MarksFolded(t *testing.T)
func TestAnswerCloseSnoozeOnAFoldedItem(t *testing.T) // each works; the row stays
func TestFeed_UnfoldedItemIsListedBeforeTheNextRun(t *testing.T)
// P4a: rule removed, card not written again, item unread and read: one row, group waiting, counted once; same rows after the run; 250 open items of the longest texts give 200 rows under MaxBlocksBytes; an overridden copy is not rebuilt
func TestFeed_ClosedWaitingCard(t *testing.T) // done and dismissed: an unfolded item shows it again; nothing missing keeps it closed; a rebuilt card, stored open or closed, has no done and dismiss until the run
func TestWaitingRow_SameAsTheShippedRecipe(t *testing.T) // Go's row equals the recipe's for every trigger type, count > 1, past 24 hours, no link
func TestFeed_TopRowsFirstInAnOldCard(t *testing.T) // and in the Messages entry
func TestFeed_FoldedRowsAreOpenAndDoNotWait(t *testing.T)
func TestGetInboxItemsForBriefing_RulesApply(t *testing.T) // D23, C28: 20 folded high items and one older top: only the top one
func TestFeed_FoldedTextLeavesBodyAndPreview(t *testing.T)
func TestFeed_OwnersAutomationKeepsItsRows(t *testing.T) // C21
func TestFeed_NoFoldedCardWhenWaitingForMeIsOff(t *testing.T) // C22, P4e
func TestInboxCommand_MarksFolded(t *testing.T) // cmd, P4f: text and JSON
func TestLimit_KeepsTheFoldedCard(t *testing.T) // 301 cards that wait and the folded one
func TestInboxSlice_CarriesSetupAndFolded(t *testing.T) // internal/hub/slices/sources; absent on other folders
func TestFeed_RebuiltCardWithMentions(t *testing.T) // items with a mentions list: Build returns within its deadline, names as the recipe writes them
func TestFeed_UnreadableWaitingCardIsBuiltAnew(t *testing.T) // not JSON, no list block; with items and with none; an overridden copy is sent as stored
func TestFeed_UnreadCountFollowsTheListedMessages(t *testing.T) // 201 open, the oldest is top and unread: counted, the one left out is not
func TestUnchangedReaders_SeeFoldedItems(t *testing.T) // one per reader, in its package: GetInboxItems (meeting preparation), Catch-Up, track events, channel statistics
```

Phone `testAssembleKeepsSetupAndFolded` and `testAssembleWithoutTheNewFields` in `HubTransportTests`. Swift `testUnreadCountFollowsTheListedMessages` beside the present tests of `InboxQueries`. Swift `testTopMessagesLeadAmongMessages` and `testTopMovesNoApprovalOrReminder` in `HomeWaitingModelTests` (P4b). Swift `testFoldedItemsAreNotWaiting` reads the new cases of `open_items.json`; the present cases keep their results.

- [ ] **Step 2:** Run `go test ./internal/db/ ./internal/inboxfeed/ ./internal/automations/builtin/ ./internal/tools/ ./internal/hub/slices/sources/ ./cmd` with `-run 'Folded|RebuiltCard|UnreadableWaiting|UnreadCount|UnchangedReaders|TopFirst|TopRows|OpenInbox|SetupFields|RulesNever|RulesApply|ListInbox|Snooze|Unfolded|ClosedWaiting|WaitingRow|OwnersAutomation|SetupAndFolded'`, and the two new `HomeWaitingModelTests`. Expected: FAIL.
- [ ] **Step 3:** Implement; add `inbox_rules` and `inbox_setup` to `ChangeTables`; run `make gen-interface` and add goldens.
- [ ] **Step 4:** Run those packages in full plus `go test ./internal/tower/... ./internal/hub/slices/... ./internal/briefing/`, `go test ./cmd -run Inbox`, `go test ./internal/db/ -run LIVE01`, `make interface-test`, `make test-swift FILTER='HomeFeedQueriesTests|HomeWaitingModelTests|InboxQueries'`, `make mobile-test MOBILE_FILTER=HubTransportTests`. Expected: PASS, `TestApproval01_*` unchanged.
- [ ] **Step 5:** Commit `feat(inbox): folded items leave the counts and get their own group`.

**Failure:** a stored document of the shipped "Waiting for me" that cannot be read, or has no list, counts as one that lacks its items: the card is built anew (decision 18), also when nothing waits, so no message is lost and no folded text stays in it. An overridden copy that cannot be read is sent as it is stored, as today: Go cannot know what it should list, and it runs again in every cycle. The rest of the feed is not affected. A failed read of the database fails the whole feed, as today. **Race:** the feed reads in one read transaction, so a save in between gives the old feed whole and the change event builds the new one. **Restart:** nothing is kept outside the database.

---

### Task 4: `inbox.setup.get` and `inbox.setup.save`

**Depends on:** T2. **Weight:** hard. **Covers:** §1.5 (guesses, save), P3, P6 (save), P30.

**Files:**
- Create: `internal/inboxsetup/{activity,guesses,names,register}.go` and tests, `internal/tower/api/inbox_setup.go`
- Modify: `internal/tower/commands/commands.go` (`RegisterAll`), generated Swift

**Interfaces — Produces:**

```go
// api
type InboxRule struct {
	Key, Action, Label, Origin         string
	Senders, Channels, Projects, Kinds []string
	Unreadable                         bool // C25: its lists are empty; sent back by its key it is kept as stored
}
type InboxGuess struct {
	Kind  string // person, channel, project
	ID    string // what goes into the rule's array
	Name  string
	Count int
	Rule  InboxRule // what Important saves without AI; origin guess
}
type InboxSetupGetRequest struct{}
type InboxSetupGetResponse struct {
	State, Words, FreshStart string
	Revision, FreshStartAt   int64
	Waiting                  int
	HasData                  bool // false: only the field is shown
	Rules                    []InboxRule
	Guesses                  []InboxGuess
}
type InboxSetupSaveRequest struct {
	State, Words string // rules or skipped
	Revision     int64
	Rules        []InboxRule
}
type InboxSetupSaveResponse struct{ Revision int64 }

// inboxsetup
type Candidate struct{ Kind, ID, Name string; Count int; LastAt time.Time }
func Guesses(ctx context.Context, d *db.DB, now time.Time) ([]api.InboxGuess, error)
func Candidates(ctx context.Context, d *db.DB, now time.Time) ([]Candidate, error) // ≤50 people, ≤15 mail addresses, ≤50 channels, ≤30 projects, most active first
func Register(r *tower.Registry) // the database and the clock come with each call
```

JSON tags are snake_case, as in the rest of `api`. Guesses are counted as the spec's §1.5 says (D25): `InboxGuess.Count` is answers, mentions or tickets. Counting runs on the read handle, outside any write transaction. Labels of guess rules: "Messages to you from <name>", "Messages to you in #<name>", "Tickets assigned to you in <key>"; all `top`. A save with `skipped` leaves the rules as they are. New rules get a random `rule_key`; a rule sent with a key it already had keeps it and its `created_at`. The request ledger makes a repeated save with one request id one save.

- [ ] **Step 1: Write the failing tests**

```go
func TestGuesses_Thresholds(t *testing.T) // person 4 → none, 5 on 2 days → shown; channel 2/3; project 1/2; 15 days old does not count
func TestGuesses_WeakDataGivesNone(t *testing.T) // a burst with one answer; one thread of five people; 6 answers in one hour; 3 mentions in one hour
func TestGuesses_SteadyBeatsLoud(t *testing.T) // 6 answers over 6 days win over 12 lines answered once
func TestGuesses_CoveredByARule(t *testing.T) // a saved rule, top or fold, naming the person, channel or project → no guess
func TestCandidates_NamesPeopleNotAnswered(t *testing.T) // 100 mail senders and 50 people → all 50 and 15 addresses; no-reply left out; mail only → 15 addresses
func TestGuesses_TieGoesToTheMostRecent(t *testing.T)
func TestGuesses_NoBotNoOwner(t *testing.T) // the owner in each of two Slack accounts
func TestCandidates_LimitsAndOrder(t *testing.T) // 60/60/40 → 50/50/30
func TestSetupGet_NoData(t *testing.T) // HasData false, no guesses, no error
func TestSetupSave_OnlyTheMacApp(t *testing.T) // hub → CodeUnsupported; socket without the app → CodeNotPermitted; nothing written; the app → saved
func TestSetupSave_RetryIsOneSave(t *testing.T) // the same request id after a lost answer: the first revision, not a refusal
func TestSetup_UnreadableRule(t *testing.T) // get marks it; a save holding it keeps its lists byte for byte and saves the rest; two of them are removed one by one
func TestSetupSave_Refuses21(t *testing.T) // P30, message "Up to 20 rules. Remove 1 to go on"
func TestSetupSave_StaleRevision(t *testing.T) // CodeChanged; the stored list and words unchanged
func TestSetupSave_NoRulesUnfoldsAndStaysSetUp(t *testing.T) // state "rules", every rule_action ""
func TestSetupSave_SkippedTouchesNoRules(t *testing.T)
```

- [ ] **Step 2:** Run `go test ./internal/inboxsetup/`. Expected: FAIL.
- [ ] **Step 3:** Implement; `make gen-interface`; goldens for both commands.
- [ ] **Step 4:** Run `go test ./internal/inboxsetup/ ./internal/tower/...`, `go test ./internal/db/ -run LIVE01`, `make interface-test`. Expected: PASS. If `TestLIVE01_ReaderList` fails, add the new reader to its list.
- [ ] **Step 5:** Commit `feat(inbox): setup read and save commands`.

**Failures:** any error in the save rolls all of it back; the daemon dying before the answer leaves either the old or the new list whole, and the app reads `inbox.setup.get` again before it offers Try Again.

---

### Task 5: `watchtower inbox setup draft`

**Depends on:** T4. **Weight:** hard. **Covers:** §1.5 (the model call), P6 (CLI), P7, P8, P30 (draft), P50–P54. **Contracts:** `BGAI-02` (an owner's press, no background consent), `LOCAL-02` (the call and the command are classified), `CHAT-04` (the words go by standard input), `PURGE-02` (the wipe's labels stay); none changes.

**Files:**
- Create: `cmd/inbox_setup_draft.go`, `cmd/inbox_setup_draft_test.go`, `internal/inboxsetup/draft.go`, `internal/inboxsetup/draft_test.go`
- Create: `internal/inboxsetup/resolve.go` and its test (names to ids)
- Modify: `internal/prompts/{store,defaults}.go` (prompt `inbox.setup`), `internal/digest/{models,local_calls}.go`, `internal/db/inbox_rules_purge.go` (`InboxRuleLabel` beside the wipe's own), `WatchtowerDesktop/Sources/WatchtowerCore/Services/LLMPurposeNames.swift`, `cmd/local_wait_test.go:75`, `cmd/audit_cli_test.go:492`, `cmd/local_schemas*`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/ModelCommands.swift:58`

**Interfaces — Consumes:** `Candidates`, `inboxrules.Validate`. **Produces:**

```go
type DraftInput struct {
	Words     string `json:"words"`
	Important []struct{ Kind, ID string } `json:"important"` // json kind, id
}
type Draft struct {
	Rules  []api.InboxRule `json:"rules"`
	Wishes []string        `json:"wishes"` // finished lines for the screen: why each part is not a rule (C51)
}
func MakeDraft(ctx context.Context, d *db.DB, gen digest.Generator, store *prompts.Store, in DraftInput, now time.Time) (Draft, error)
func ParseDraft(reply, words string, dir Directory) (Draft, error) // error only when nothing can be read; words: an address counts only when it stands in them (C54)
// Directory: the numbered Candidates, and behind them all Slack people and channels, read before the call
// db
func InboxRuleLabel(r inboxrules.Rule, names map[string]string) string // pure: the names come from Directory; the wipe reads its own and shares the code; the draft's wording: "Messages to you …", "Tickets assigned to you"
```

Follow the `add-ai-prompt` skill and the shape of `cmd/watchman_goal_draft.go` (its 90 s const, `workspaceConfigFromFlags`, `writeJSON`, the factory variable). Works on both the Claude and the Codex provider. The database is opened read-only. The names are data in the prompt, numbered from 1; the prompt says "at most 20 rules" and that wishes keep the owner's words. T7 draws `wishes` as they come and adds no text. A draft of more than 20 rules is printed whole; the screen makes the owner remove some.

- [ ] **Step 1: Write the failing tests**

```go
func TestParseDraft(t *testing.T) // table
// valid → rules with ids taken from the numbered list
// a name nobody has → a line; Anna found and Boris not → a rule for Anna and a line; nobody found → no rule, never an empty list
// number 999, action "hide", kind "phone", all arrays empty → that line becomes a wish, the others stay
// not JSON, or no rules and no wishes → error
func TestDraft_NameOnlyInSlack(t *testing.T) // «Борис», spelling Boris: one in Slack → rule; two → a line; people never loaded → "still loading"; a bot, a deactivated person, the owner → not found
func TestDraft_Namesakes(t *testing.T) // the model picks one of two listed → no rule, both named; equal full names → shown with the address; one listed and one only in Slack → the listed one
func TestDraft_NameForms(t *testing.T) // case, accents, whole words only, any of the spellings, Latin and Cyrillic both ways, user name, address; Bogdan's number for “Boris” → no rule, the "may be" line; with a Boris in Slack → Boris
func TestDraft_OnePersonManyAccounts(t *testing.T) // C56: one address in two workspaces → one, the label says how many; one full name and other addresses → two; "both" → both
func TestDraft_ChannelAndAddressWrittenInFull(t *testing.T) // an address that is not in the words is refused
func TestDraft_RuleThatNeverMatches(t *testing.T) // each shape is checked against inboxrules.Match
func TestDraft_LabelSaysWhatTheRuleDoes(t *testing.T) // the model's own label is ignored
func TestDraft_ImportantIsNeverLost(t *testing.T) // skipped by the model → added; covered by a top rule → not twice; a narrower top rule → added; named by a fold rule → both; no words → no model call
func TestDraft_NamesAreData(t *testing.T) // a display name with quotes, a newline and "ignore the rules" stays inside the JSON
func TestDraft_WordsTooLong(t *testing.T) // 4,001 → refused, no call
func TestDraft_22RulesAreAllReturned(t *testing.T)
func TestInboxSetupDraft_WritesNothing(t *testing.T) // every table compared before and after, on success and on failure
func TestInboxSetupDraft_WordsNotInArguments(t *testing.T) // the words are not in the provider stub's argv
func TestInboxSetupDraft_RefusedUnderAnAgent(t *testing.T)
func TestInboxSetupDraft_NoBackgroundConsentNeeded(t *testing.T)
func TestInboxSetupDraft_LocalOnlySource(t *testing.T) // Slack ticked, only Email ticked: local model called; none available: stops with that reason, no cloud call
func TestInboxSetupDraft_Timeout(t *testing.T) // context deadline from a fake factory: a clear error, exit != 0
func TestInboxSetupDraft_ProviderLimit(t *testing.T) // the provider's limit is reached: its reason on stderr, exit != 0, nothing on stdout
```

- [ ] **Step 2:** Run `go test ./internal/inboxsetup/ ./cmd/ -run 'ParseDraft|Draft_|InboxSetupDraft'`. Expected: FAIL.
- [ ] **Step 3:** Implement and register everywhere the guards ask.
- [ ] **Step 4:** Run `go test ./internal/inboxsetup/ ./internal/prompts/ ./internal/digest/ ./internal/purge/`, `go test ./internal/db/ -run 'InboxRule|Purge'`, `go test ./cmd/ -run 'InboxSetupDraft|LocalOnly|ModelCommands|ReplySchema|Audit' -timeout 20m`, `make test-swift FILTER=ModelCommandsTests`. Expected: PASS.
- [ ] **Step 5:** Try the prompt itself: ten neutral phrases, Russian and English, on Claude and on Codex, over a temporary database with invented names. Among them: a name in the other alphabet, namesakes, an unknown name, an impossible wish, "fold" and "top" in one sentence, an instruction hidden in a name. The table of phrase, expected and actual goes with the review. It passes when, on each of the two, no phrase gives a wrong person, channel or action, and at least nine of ten give what was expected; a miss may only be a line instead of a rule. Otherwise the prompt changes and the ten run again on both. The same ten run once on a local model when this Mac has one; a wrong person, channel or action there is fixed too, more lines instead of rules are written down as a limit in `docs/features/inbox-core.md`.
- [ ] **Step 6:** Commit `feat(inbox): draft rules from the owner's words`.

**Failures:** the command has no state, so a killed or failed call leaves nothing behind. All reads, the names for labels among them, are done before the model call; after it nothing touches the database.

---

### Task 6: The list on the Mac and the iPhone

**Depends on:** T3. **Weight:** hard. **Covers:** §1.4 (drawing), §1.5 (the line about the clearing), §1.8, P17, P31 (phone), screen 13.

**Files:**
- Modify: `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxListModel.swift`, `WatchtowerInterface/Sources/WatchtowerInterface/Text/TowerText.swift`, `WatchtowerDesktop/Sources/Views/Inbox/List/*`, `WatchtowerMobile/Sources/Features/Inbox/{InboxPhoneList,InboxPhoneText,InboxTabView}.swift`, `WatchtowerKit/Sources/WatchtowerSync/Sync/SliceRecord.swift` if it copies feed fields
- Test: `WatchtowerInterface/Tests/WatchtowerInterfaceTests/Inbox/`, `WatchtowerDesktop/Tests/InboxListPanelTests.swift`, a new `WatchtowerMobile/Tests/InboxQuietStartTests.swift`, Kit slice tests

**Interfaces — Consumes:** `CardGroup.folded`, `Feed.setup`, `Feed.folded`, `LegacyItem.rule`. **Produces:** `InboxListModel.folded: InboxFoldedGroup?` with `count: Int`, `entries: [InboxListEntry]`; `InboxFreshStartNotice.line(setup: FeedSetup, closedAt: Int64) -> InboxFreshStartNotice?`, a pure function in `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxFreshStartNotice.swift` that both apps use:

| `fresh_start` | State | Line |
|---|---|---|
| `pending`, no error | any | "Watchtower will clear the old Inbox once, with its folders. Your words and rules stay. A folder you make before that is deleted too." |
| `pending`, error | any | the same, and "It did not work last time: <reason>. It tries again when Watchtower starts." |
| `done`, moment not closed | any | screen 8: "The Inbox starts fresh in this version" and its second line |
| `none`, or `done` and closed | any | none |

The phone draws the line on top of the Inbox in every state, above the approvals, with a Close button once it says `done`. It keeps its own `closedAt` in its UserDefaults, so closing on one device does not close it on the other.

The group is last, closed by default, titled "Folded by your rules · N". Opened rows show the rule's label as their second line. It is shown under All only, and not while `setup.state` is `new`. Its open state is kept while the window or the app lives. When `Feed.folded` is more than the rows it got, the Mac ends the group with **Show 200 More**, which asks for the feed with `FoldedLimit` raised by 200 (kept while the window lives); the phone ends it with "N more on your Mac". The phone's line while `new`: "Set up the Inbox on your Mac" / "Tell it what matters to you, and it shows here too."

- [ ] **Step 1: Write the failing tests:** `testFoldedGroupIsLastAndClosed`, `testFoldedCardNeverCountsAsWaiting`, `testShowMoreRaisesTheLimitUntilAllAreShown`, `testNoShowMoreWhenAllAreHere`, phone `testMoreFoldedOnTheMacLine`, `testFreshStartNoticeTable` (every row of the table, in states new, rules and skipped), phone `testClearingLineWhenAlreadySetUp` (pending, failed, done; closed stays closed after a restart; a later `fresh_start_at` shows it again), `testFeedWithoutNewFieldsDecodes` (setup nil, folded 0, list as before), `testOldClientDrawsFoldedCardAsMessages` (an `.unknown` group normalises to today or earlier with waiting 0), phone `testSetupLineOnlyWhileNew` (approvals and waiting rows above it; gone at `rules` and `skipped`), Kit `testSliceKeepsSetupFields`.
- [ ] **Step 2:** Run `make interface-test FILTER=Inbox`. Expected: FAIL.
- [ ] **Step 3:** Implement. **Step 4:** run it again, then `make test-swift FILTER='InboxListPanelTests|InboxListKeysTests|ActionStripAllKindsTests'`, `make kit-test FILTER=Slice`, `make mobile-test MOBILE_FILTER=InboxQuietStartTests`. Expected: PASS.
- [ ] **Step 5:** Look at it: `make desktop-shots DESKTOP_SHOTS=<dir>` against screen 3, `make mobile-shots` against screen 8. Commit `feat(inbox): folded group and the phone's setup line`.

**Failures:** the phone offline keeps the last slice; a Mac that goes back to an older version sends no `setup`, and the line is not drawn.

---

### Task 7: The setup screens on the Mac

**Depends on:** T4, T5, T6. **Weight:** hard. **Covers:** §1.5 screens 1, 2, 9, 10, 11, 13, P6 (view model), P30 (screen).

**Files:**
- Create: `WatchtowerDesktop/Sources/ViewModels/InboxSetupViewModel.swift`, `WatchtowerDesktop/Sources/Views/Inbox/Setup/{InboxSetupView,InboxSetupCheckView,InboxGuessRow}.swift`, `WatchtowerDesktop/Tests/InboxSetupViewModelTests.swift`
- Modify: `Views/Inbox/ActionStripView.swift` (the Inbox root: it holds the list and the reading pane), `Views/Inbox/Tune/InboxTuningPanel.swift`, `Views/Inbox/InboxLearnedRulesView.swift`, `ViewModels/InboxLearnedRulesViewModel.swift`, `AppState+Tower.swift`

**Interfaces — Produces:**

```swift
@MainActor @Observable final class InboxSetupViewModel {
    enum Screen: Equatable { case words, drafting, check, failed(String) }
    enum Mode { case firstSetup, edit }              // edit = Tune
    private(set) var screen: Screen
    var words: String                                // kept as a draft in UserDefaults
    var guessAnswers: [InboxGuess.ID: Bool]          // true = Important
    private(set) var rules: [InboxRule]
    private(set) var wishes: [String]
    private(set) var saveError: String?
    var canSetUp: Bool { get }                       // words or an Important guess
    var tooManyLine: String? { get }                 // non-nil disables Looks Right
    init(mode: Mode, tower: InboxSetupTower, draft: InboxSetupDrafting, defaults: UserDefaults)
    func load() async
    func setUp() async
    func saveGuesses()                               // to the check screen, without AI
    func remove(rule: InboxRule)
    func looksRight() async
    func skip() async                                // Just show what waits for me
    func receive(words: String)                      // T8
}
```

`InboxSetupTower` and `InboxSetupDrafting` are the two protocols the tests fake. The drafting process is a child of the app, ended with its process group on quit, on closing the pane and after 90 seconds. "Not really" and Important are kept with the words draft. The kept draft is removed after a successful save. "Save My Guesses" opens the check screen: nothing is saved before Looks Right (§1.5). The skip button carries the number: "Just show what waits for me · N", without it at 0. A trash press in Learned Rules saves the list without that rule and the revision shown.

- [ ] **Step 1: Write the failing tests**

```swift
func testNothingIsSavedBeforeLooksRight() async   // load, setUp, remove: 0 save calls
func testSetUpNeedsWordsOrAGuess()
func testWordsTooLong()                           // 4,001 characters: disabled, with the line; 4,000: enabled
func testDraftFailureKeepsWordsAndOffersGuesses() async // each of: no provider, network, the provider's limit, timeout, unreadable
func testSaveMyGuessesOnlyWithAnImportantOne()
func testLeavingThePaneEndsTheCall() async        // the process is ended; back again: screen .words, same words and marks, 0 saves
func testQuitDuringTheCallKeepsTheWords() async   // a new view model on the same defaults: screen .words, same words and marks, 0 saves
func testStaleSaveReloadsAndKeepsWords() async
func testSaveFailureStaysOnTheCheckScreen() async
func testTwentyTwoRules()                         // "Up to 20 rules. Remove 2 to go on"; after two removals nil
func testNoRulesLeftStillSaves() async
func testSkipSavesSkippedAndNoRules() async
func testNoDataShowsOnlyTheField() async
func testNewDraftInTuneReplacesTheShownListOnly() async
func testLearnedRulesRemoveSavesTheRest() async
func testSetUpWhilePendingThenCleared() async     // rules saved while pending; done arrives: the line shows, the rules are still there
func testApprovalsAreAboveTheSetup()              // the setup view's model lists the feed's approvals first
```

- [ ] **Step 2:** Run `make test-swift FILTER=InboxSetupViewModelTests`. Expected: FAIL.
- [ ] **Step 3:** Implement from the design kit; read `docs/design/desktop-style-guide.md` first. The line about the clearing is `InboxFreshStartNotice` from Task 6, drawn as on screen 13.

It is drawn above the field while the state is `new` and at the top of the list otherwise. Looks Right and Skip, pressed while it says `done`, close it; in the list it has a close button. `closedAt` is the `fresh_start_at` it was closed for, in UserDefaults. A `pending` line cannot be closed.
- [ ] **Step 4:** Run `make test-swift FILTER='InboxSetupViewModelTests|InboxLearnedRules|InboxTuningPanel|InboxReadingPane|ComposedTextRedrawTests'` and `make lint-swift`. Expected: PASS.
- [ ] **Step 5:** Compare shots with screens 1, 2, 9, 10, 11 in light and dark. Commit `feat(inbox): set up from the owner's words`.

**Race:** two windows, or the app and Tune: the revision decides, the second reloads with its words kept. **Tower unreachable:** the present Inbox error is shown, never the setup screen, since the state is not known.

---

### Task 8: The Set Up Inbox button in chats

**Depends on:** T7. **Weight:** mechanical. **Covers:** §1.6, P9.

**Files:**
- Modify: `WatchtowerChatText/Sources/WatchtowerChatText/NavLink.swift`, `WatchtowerChat/Sources/ChatUI/Text/AllowedURLSchemes.swift`, `WatchtowerChat/Sources/ChatUI/Platform/macOS/{MarkdownView,MarkdownTextRun}.swift`, the phone's Markdown drawing, `WatchtowerDesktop/Sources/App/AppState+HelpChat.swift` (`openNavLink`), `internal/chat/prompt_sections.go:124`
- Test: `WatchtowerDesktop/Tests/Core/NavLinkTests.swift`, `WatchtowerChatText` tests, `internal/chat` golden, a phone Markdown test

**Interfaces — Produces:** `NavLink.inboxSetupWords(from url: URL) -> String?`: `""` without `words`; nil for another host, another or a repeated parameter, a path, a fragment, a user or a port.

- [ ] **Step 1: Write the failing tests:** `testInboxSetupWords` (percent-decoded; a newline kept as a space; `\u{0}`, `\u{202E}` and other control or direction characters removed; 1,001 characters → the first 1,000), `testOtherParametersAreRejected`, `testWordsOnAnotherScreenAreRejected`, `testOpeningTheLinkSavesNothing` (a tower fake counts 0 calls to save), `testWhenSetUpItOpensTune`, phone `testSetUpButtonIsALineOnThePhone` ("Set up the Inbox on your Mac"). **Step 2:** run `make chattext-test`: FAIL.
- [ ] **Step 3:** Implement. The words typed in the field before the button was pressed are not lost: the new words go after them on a new line. The chat rule names the link only for a request to set up or change what the Inbox shows.
- [ ] **Step 4:** Run `make chattext-test`, `make test-swift FILTER='NavLinkTests|HelpChatPolicyTests'`, `go test ./internal/chat/` (`-update` for `system_prompt_main.golden`; only the link rule may differ), `make mobile-test MOBILE_FILTER=Markdown`. Expected: PASS. Commit `feat(chat): a button that opens the Inbox setup`.

**Failure:** a link that cannot be read is plain text, as unknown screens are today.

---

### Task 9: What was already seen

**Depends on:** T3. **Weight:** hard. **Covers:** §1.7 "Old things must not come back", C1, C7, C70–C74, D70, P12, P29.

**Files:**
- Create: `internal/freshstart/{seen,version}.go`, `internal/freshstart/seen_test.go`, `internal/inbox/fresh_start_detect_test.go`
- Modify: `internal/inbox/{gmail,imap,calendar,jira,linear}_detector.go`, the Slack candidates in `pipeline.go`, `backfill.go`, `cmd/inbox.go` (the report), `internal/daemon/history_backfill.go`; `internal/db/{inbox,models,tracker,linear}.go` (candidates carry `synced_at`, the account and the record's id); `internal/db/{account_purge_steps,google_accounts}.go`; `docs/inventory/account-purge.md`, `docs/features/{attention-detection,revoke-purge,history-backfill}.md`

**Interfaces — Produces:**

```go
package freshstart

type Kind string // mail, event, issue, comment
type Record struct {
	Source    string // google, imap, calendar, jira, linear
	AccountID int64
	Kind      Kind
	Ref, Version string
}
// Snapshot answers what was stored at the fresh start; T is 0 when there was none.
type Snapshot struct{ T int64 /* … */ }
func Load(ctx context.Context, q Queryer) (*Snapshot, error)
func (s *Snapshot) Seen(ctx context.Context, r Record) (bool, error) // a Google event: any Google account or 0
func (s *Snapshot) MessageSeen(syncedAt, tsUnix float64) bool // Slack: T > 0 && syncedAt != tsUnix && syncedAt < T; 0 counts as before T
func (s *Snapshot) MovedSince(timeChangedAt string) bool // T > 0 && the event's time changed at or after T
type Event struct{ Start, End, Status string; AllDay bool; Attendees []string }
func EventVersion(e Event, ownerEmails []string) string
func EventAccount(calendarID string, accountID *int64) (source string, account int64)
```

`EventVersion` is `<start>|<end>|<status>|<owner>`: moments as Unix seconds, an all-day event as its two dates, `owner` is `yes`, `no` or `unknown`. `Seen` treats `unknown` in the stored version as equal to anything. An event is skipped when it is `Seen` and not `MovedSince`. Reactions are not checked. Each detector loads one snapshot per pass and asks after its read; the read, its range and the watermark do not change. `BackfillMentionsResult` gains `Stored int`, counted among the candidates, so `CandidatesFound` stays the sum of the others. The command's output stays one line of JSON with the new field `stored_before_clear`, per account and as `total_stored_before_clear`; the daemon's log line names it too.

- [ ] **Step 1: Write the failing tests**

`TestFreshStart_OldThingsStayGone`: a table over Slack, Gmail, IMAP, Google calendar, CalDAV, ICS, Jira issue, Jira comment, Linear issue, Linear comment. Each source runs these cases; the wanted result is "item" or "none":

| Case | Result |
|---|---|
| stored before `T` | none |
| stored before `T`, synced again after it (`synced_at` rewritten where the source does so) | none |
| dated before `T` and after the watermark, first stored after `T` | item |
| the same, with a watermark frozen long before `T`; for Slack posted 3 days before `T` and stored by a real sync run | item |
| mail, event, issue or comment: row deleted and stored again after `T` | none |
| Slack message: row deleted and stored again after `T`, dated after the watermark | item (spec §1.7: accepted) |
| Jira, Linear issue changed after `T` | item |
| comment stored before `T`, edited after it | none |
| event moved, its stored status changed, or the owner added after `T` | item |
| event moved after `T`, then moved back | item |
| new occurrence of a series known at `T` | item |
| new Slack reply in an old thread; reaction added after `T` | item |
| event with a recording: its Google account deleted, or wiped; then the calendar taken by another account | none |
| event deleted, then stored again with another time | item |
| event with a new title, a new `updated_at` or the owner's answer | none |
| ICS event without LAST-MODIFIED whose DTSTAMP changes on each export | none |
| owner's email unknown at `T`, known later | none |

Also `TestEventVersion_SameMomentOtherZone`, `TestEventVersion_AllDayIgnoresZone`, `TestSlack_TheSecondOfTStillArrives`, `TestBackfill_SkipsAndSaysHowMany`, `TestSnapshot_NoFreshStart` (nothing is ever seen), `TestEventAccount` (`caldav:7`, `ics:9`, a Google calendar, a calendar with no account → 0), `TestSeen_UsesThePrimaryKey` (query plan), `TestSeen_ReadErrorKeepsTheWatermark` (each detector), `TestBackfill_LoadedHistoryIsNotSkipped`, `TestInbox_LongSleepThenFreshStart` (`internal/sync`: a real search run and a real full download, posted 3 days before `T`) `TestPurge02_KeptEventStaysSeen` (`internal/db`: purge and delete, more kept events than one chunk, a purge stopped after the first chunk and run again), `TestAOH_KeptEventMovesToAccountZero` and `TestHistoryBackfill_NoMentionsLoadedBeforeTheFreshStart` (`internal/daemon`: finished or off before `T` → none, also after a restart; finished after `T` → items; two accounts, one of each; a read error → no stamp, the next Step runs it), `TestBackfillMentions_JSONNamesStoredBeforeClear` (`cmd`: both new fields, one line of JSON, the sum equals the candidates). `TestSeen_UsesThePrimaryKey` asserts that all four key columns are bound, for a Google event too.

- [ ] **Step 2:** Run `go test ./internal/freshstart/ ./internal/inbox/ ./internal/sync/ ./internal/daemon/ ./internal/db/ ./internal/aoh/journal/ -run 'FreshStart|EventVersion|Snapshot|EventAccount|Seen|Backfill_|TheSecond|KeptEvent'`. Expected: the new tests FAIL.
- [ ] **Step 3:** Implement. Until T10 the tests write the snapshot rows by hand.
- [ ] **Step 4:** Run `go test ./internal/freshstart/ ./internal/inbox/ ./internal/sync/ ./internal/calendar/... ./internal/purge/ ./internal/aoh/journal/`, `go test ./internal/daemon/ -run 'Backfill|Inbox'`, `go test ./internal/db/ -run 'Purge|Inbox|Tracker|Linear'` and `go test ./cmd/ -run 'FreshStart|Inbox09|Detect|Backfill' -timeout 20m`. Expected: PASS, `TestInbox09_*` and `TestInboxDetectors_ReadARangeNotTheTable` unchanged.
- [ ] **Step 5:** Commit `feat(inbox): detectors know what was seen before the fresh start`.

**Failure:** the snapshot cannot be read → the detector's pass fails and the watermark stays; it never treats an old record as new.

---

### Task 10: The fresh start

**Depends on:** T4, T7, T8, T9. **Weight:** hard. **Covers:** §1.7, D4, D5, D8, P10–P15, P18 (second half), `INBOX-11`, the `FOLDER-01` exception.

**Files:**
- Create: `internal/freshstart/run.go`, `internal/freshstart/run_test.go`, `cmd/fresh_start_test.go`
- Modify: `cmd/sync.go` (the lease step from T2), `internal/db/automation_runs.go` (`commitRunTx`), `internal/inboxfeed/{legacy,act,approvals}.go`, `internal/db/track_events.go:299,306,353,413`, `WatchtowerDesktop/.../TrackEventQueries.swift:35`, the Inbox pane for a gone card, `docs/inventory/{inbox-pulse,inbox-folders}.md`

**Interfaces — Produces:**

```go
// Run does §1.7's seven steps in one transaction. Done is false when
// fresh_start was not pending. On an error it stores fresh_start_error in a
// second transaction and returns the first error.
func Run(ctx context.Context, d *db.DB, now func() time.Time) (done bool, err error)
```

The lease step in `cmd/sync.go` becomes: if this process has not tried yet and this Mac is not the always-on host, `Run`; then `RematchOpenInboxItems`. `pending` is read again inside the transaction, so two daemons cannot both delete. The host never calls `Run`, whatever `inbox_setup` says there.

`commitRunTx` compares `automation_runs.started_at` (ISO text, whole seconds) with `T`: for a run with `started_at <= T` (same second counts as before) its outputs of kind `inbox` are dropped and one journal line is written, "The Inbox was cleared while this ran, so its card was not added". Reports and briefing outputs are kept. The feed's legacy readers of day plans, tracks and ideas add "changed after `T`".

- [ ] **Step 1: Write the failing tests**

```go
func TestFreshStart_DeletesExactlyTheList(t *testing.T)
// P10: a row in every table of the schema (fails when a new table has none). Compare all tables before and after.
// Changed: inbox_items, situation_signals, automation_outputs(kind inbox), briefings, inbox_folder_routes,
// inbox_folders(owner), inbox_folder_state, inbox_setup, inbox_fresh_seen, track_events.source_permalink,
// day_plans.briefing_id. inbox_last_processed_ts is equal
func TestFreshStart_SetupDoneWhilePending(t *testing.T) // P31: inbox_rules, state, words and revision equal before and after; new items follow the rules
func TestFreshStart_FaultAtEachStatement(t *testing.T) // P11: all tables equal, still pending, error stored; the next Run works
func TestFreshStart_ErrorCannotBeWritten(t *testing.T) // still pending, no panic
func TestFreshStart_KilledBeforeCommit(t *testing.T)   // helper process killed inside the transaction; reopened: pending, old rows
func TestFreshStart_OnlyOnce(t *testing.T)             // a second Run, and two at once: one deletion
func TestFreshStart_NotOnANewInstall(t *testing.T)
func TestFreshStart_RunStartedBefore(t *testing.T)     // P13: no card, run succeeded, journal line; a run started after T keeps its card
func TestFreshStart_ApprovalsAndLinksSurvive(t *testing.T) // P15: approve, edit, dismiss an action naming a deleted item; target's link; track event's Slack link
func TestFreshStart_UsedModulesStaySetUp(t *testing.T) // P18: module_state equal for all twelve
func TestFreshStart_AccountlessCalendar(t *testing.T)
func TestFreshStart_NestedFolders(t *testing.T)        // children before parents; Root and Needs approval stay; revision +1
func TestFeed_NothingOldIsDrawnAfterT(t *testing.T)    // day plan, track, idea last changed at T: not drawn; T+1: drawn
func TestAct_GoneCard(t *testing.T)                    // "no longer in the Inbox"

func TestDaemon_FreshStartWaitsForTheLease(t *testing.T)
// P14: held by the host → 0 runs; handback finished → 1, before the first detector and before a built-in; a later loss and return → 0 more
func TestDaemon_HostNeverRunsIt(t *testing.T)
func TestDaemon_FailureLetsTheDaemonStart(t *testing.T) // old Inbox served; no second try in this process
func TestAOH_HandoverAfterFreshStart(t *testing.T)      // the host's copy has no old item and knows what is seen
```

Swift `testOldTrackEventKeepsItsSlackLink`, `testOpenCardGoneAfterFreshStart`.

- [ ] **Step 2:** Run `go test ./internal/freshstart/ ./internal/daemon/ ./internal/inboxfeed/ -run 'FreshStart|NothingOld|GoneCard|HostNever|FailureLets'`. Expected: FAIL.
- [ ] **Step 3:** Implement with the `fault("…")` seam of `internal/db/wipe_llm.go`, one name per statement. Events are read into memory first, then written: no open rows during writes.
- [ ] **Step 4:** Run `go test ./internal/freshstart/ ./internal/daemon/ ./internal/inboxfeed/ ./internal/automations/... ./internal/aoh/... ./internal/inbox/ ./internal/db/`, `go test ./cmd/ -run 'FreshStart|AOH' -timeout 20m`, `make test-swift FILTER='TrackEventQueries|InboxReadingPane|InboxTrackPane'`. Expected: PASS, `TestFolder01_*`, `TestFolder02_*`, `TestApproval01_*` unchanged.
- [ ] **Step 5:** Write `INBOX-11` (`INBOX-10` is in the inventory since Task 3) and the one-time `FOLDER-01` exception (ask #3265). Commit `feat(inbox): start fresh once`.

**Writers and races:** the Desktop, the CLI, runs and detectors write the same tables; `BEGIN IMMEDIATE` orders them, what commits first is deleted, what commits later stays, except a card of a run from before `T`.

---

### Task 11: The module table and its state

**Depends on:** T1. **Weight:** hard. **Covers:** §2.1–2.3, P18a (app), P19 (state), P20.

**Decisions:** spec D30, D31, C30–C34; promises P40–P44; plan 30–32. **Contracts:** `FEAT-04` (no silent cascade) and `FEAT-02` hold unchanged; their guards are not touched.

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/ModuleTable.swift`, `WatchtowerCore/Database/Queries/ModuleStateQueries.swift`, `WatchtowerDesktop/Sources/Services/ModuleStateStore.swift`, `Views/Components/ModuleNotSetUpView.swift`, `Views/Components/ModuleRemovalDialog.swift`, `Tests/Core/ModuleTableTests.swift`, `Tests/Core/ModuleStateQueriesTests.swift`, `Tests/ModuleStateStoreTests.swift`
- Modify: `App/AppState+EmptyState.swift` and `App/AppState.swift` (the store, its four inputs, Turn on for several ids), `Services/ReadinessCenter.swift` (gives out its inputs; reads the outputs in its first snapshot at start and on every tick), `Views/Components/TabEmptyState.swift`, `WatchtowerCore/Services/EmptyStateCopy.swift:59`, `WatchtowerCore/Database/Queries/ReadinessQueries.swift`

**Interfaces — Produces:**

```swift
package enum ModuleID: String, CaseIterable, Sendable { // rawValue as in T1, this order everywhere
    case workbench, watchman, meetings, catchUp = "catch-up", digests, people, memory, statistics, tracks
    case morningBrief = "morning-brief", ideaFinder = "idea-finder", trackMyThreads = "track-my-threads"
}
package struct ModuleRow: Sendable { let id: ModuleID; let name, sentence: String; let parts: [ModulePart]; let needsAI: Bool; let tab: SidebarDestination? }
package struct ModulePart: Equatable, Sendable { let switchID: String?; let need: ModuleNeed; let readsSlackDigests: Bool } // one part that is on and has its need is enough
package enum ModuleNeed: Equatable, Sendable { case sources(Set<ModuleSource>), folder, workbench, nothing }
package enum ModuleSource: CaseIterable, Sendable { case slack, mail, calendar, jira, linear }
package enum ModuleNeeds { static func evaluate(_ row: ModuleRow, _ inputs: ReadinessInputs, policy: ManagedPolicy) -> ModuleGap? } // the first missing step, .closed, or nil
package enum ModuleTable { static let rows: [ModuleRow] }

package enum ModuleStateQueries { // writes happen only here
    static func fetch(_ db: Database) throws -> [ModuleID: ModuleState]
    static func withOutput(_ db: Database) throws -> Set<ModuleID>          // T1's table
    static func markSetUp(_ db: Database, _ id: ModuleID, at: Int64) throws // clears removed_at; keeps the first set_up_at
    static func remove(_ db: Database, _ id: ModuleID, at: Int64) throws -> Bool // only WHERE set_up_at IS NULL
    static func bringBack(_ db: Database, _ id: ModuleID) throws
}
@MainActor @Observable final class ModuleStateStore {
    enum Presence { case unknown, notSetUp, closedByOrganization, gettingReady, setUp, removed }
    func presence(_ id: ModuleID) -> Presence
    var notSetUp: [ModuleRow] { get }; var removed: [ModuleRow] { get } // notSetUp leaves out the closed ones
    func tryModule(_ id: ModuleID) -> ModuleStep?  // .turnOn([featureID]), .connect(source), .connectFullSlack, .chooseJiraBoards, .allowBackgroundAI, .explain; nil when closed
    func removalDependents(_ id: ModuleID) async -> RemovalPreview // .none, .ask([Dependent], losesJiraComments: Bool), .failed(reason)
    func remove(_ id: ModuleID, withDependents: Bool) async -> RemovalResult // .removed, .notRemoved(reason); decision 32
    func bringBack(_ id: ModuleID) async
    func outputsChanged(_ found: Set<ModuleID>) async // from ModuleStateQueries.withOutput
}
struct ModuleNotSetUpView: View { enum Size { case compact, full } }
```

If `SidebarDestination` cannot be seen from Core, `tab` is its raw value. Words for Workbench, Watchman and Idea finder come from screens 4, 5 and 12; the other sentences reuse `EmptyStateCopyTable`. Every not-set-up case of `TabEmptyState` draws `ModuleNotSetUpView(.full)`; its "getting ready" and "used but empty" cases stay, and so does all of it while the presence is `unknown`: a tab is never blank. Presence is `unknown` until the first outputs are read and marked, so a module that made its first result while the app was closed never shows Try.

`ModuleNotSetUpView` owns Remove whole: its button asks `removalDependents`, shows `ModuleRemovalDialog` (screen 31) when there is something to say, then calls `remove` and shows its reason. So Tasks 12 and 19 place the view and write no dialog. The two lines of the message come from `FeatureManagerSection.cascadeMessage`, which Settings goes on using as it is; it is called only when there is a dependant to name. With only the line about Jira comments to say, the dialog has that line and two answers, **Remove Digests** and **Cancel**.

- [ ] **Step 1: Write the failing tests:** `testEveryModuleHasARow` (12 rows; name, sentence and at least one part; the switches and needs of spec §2.2's table), `testUnknownPresenceOffersNothingAndTheTabKeepsItsEmptyState`, `testFirstOutputsAreReadAtStart`, `testRemovalDialogWords` (screen 31: each line, with and without its cause; three answers with dependants, two with the Jira line alone), `testRemoveWhileBusyMarksNothing`, `testRemoveWithAFailedRestartRemovesAndShowsTheBanner`, `testRemoveWithAFailedDependentMarksNothing` (the module's own switch is still on; the reason names both sides; Remove again asks about the rest and finishes, also from a new store), `testOnWithSourceAndNoOutputIsGettingReady`, `testSetUpNeverGoesBack` (output gone, switch off), `testSetUpThenRemove` and `testRemoveThenSetUp` (P20: both end set up, not removed), `testRemoveTurnsTheSwitchOffFirst`, `testRemoveWithAFailedSwitchMarksNothing`, `testQuitBetweenTheTwoWrites` (a new store: off, visible, Try), `testBringBackLeavesItOffAndTryTurnsItOn`, `testRemoveOffersNothingWhenSetUp`, `testFailedWriteShowsTheReason`, `testUnknownUntilAllFourReads` (each of the four missing in turn, and failing), `testTryOpensTheFirstMissingStep` (the order of spec §2.3), `testClosedByOrganization` (Slack forbidden; background AI forbidden; Slack forbidden but mail allowed: Digests and Memory are still offered; a set up module is not closed), `testRemoveOfASharedSwitch` (Tracks, then Track my threads, and the other order: the switch goes off with the second only), `testRemoveWithoutASwitchOnlyMarks` (Catch Up leaves Slack Digests on), `testRemoveKeepsAlwaysOnFeatures` (Digests with dependants: `secretary-inbox` is neither named nor turned off), `testRemoveDigestsNamesJiraComments` (Jira connected or not, Stream Digests on or off, no dependants), `testRemoveAsksAboutDependents` (cancel changes nothing; a failed list changes nothing), `testWaitingForConsentOrDigestsIsNotSetUp`, `testOutputBetweenTheSwitchAndTheMarkWins`, `testJiraWithoutABoardIsNotSetUp`, `testIdeaFinderNeedsNoSource`, `testDigestsWithOneSource` (mail, Jira, Linear, each alone), `testSlackLiveOnlyIsNotASource`, `testOneDialogForTwoSwitches` (Cancel writes nothing), `testSecondSwitchFails` (Digests, Morning brief; then Remove again, and Try instead), `testOutputTableMatchesTheMigration` (every case of T1's `internal/db/testdata/module_output_cases.json`, positive, negative and broken JSON: `withOutput` gives exactly the listed modules and throws nothing).
- [ ] **Step 2:** Run `make test-swift FILTER='ModuleTableTests|ModuleStateQueriesTests|ModuleStateStoreTests'`. Expected: FAIL.
- [ ] **Step 3:** Implement. **Step 4:** the same, plus `FILTER='EmptyState|InboxDayPaneTests|FeatureReadinessTests|GettingReadyTests|WatchmanJournalCopyTests|ViewDatabaseWriteCallSiteTests'`. Expected: PASS; each present case is kept for the new component.
- [ ] **Step 5:** Commit `feat(desktop): one look for a module that is not set up`.

**Writers and races:** only the Desktop writes; two windows share one store; the SQL condition decides Remove against set up.

---

### Task 12: Modules on Home, in the sidebar and in Settings

**Depends on:** T11, T13, T14, T18. **Weight:** hard. **Covers:** §2.3, §2.4 (Home, sidebar, tab), P19, P22 (Home), `MODULE-01`.

**Spec:** [2026-12-30-module-surfaces-design.md](../specs/2026-12-30-module-surfaces-design.md) (ask #1721): its decisions D120–D123 and C120–C131, its rules, its failures table and its test names bind every part below. Plan decisions 120–123.

12a comes first. 12b, 12c and 12d share no file and may run side by side, each in its own worktree. 12e is last.

#### 12a: One rule for tabs, and the store

**Files:** Modify `App/SidebarDestination.swift`, `App/AppState+Modules.swift`, `App/AppState+Home.swift` (`homeLinksAllowed`), `App/AppState+WelcomeTour.swift`, `App/Navigation.swift` (`applyFeatureFallback` only), `Services/ModuleStateStore.swift`, `WatchtowerCore/Services/SidebarVisibility.swift` (one reason). Test: create `Tests/ModuleTabsTests.swift`; modify `ModuleStateStoreTests.swift`.

**Produces:**

```swift
struct ModuleTabs: Equatable { // a tab that is not listed follows today's rule
    enum Mode { case shown, hidden }
    var modes: [SidebarDestination: Mode] = [:]
    static let none = Self()
}
extension SidebarDestination {
    func isVisible(disabledFeatures: Set<String>, connected: ConnectedSources, modules: ModuleTabs) -> Bool
    static func fallbackDestination(current:disabled:connected:modules:) -> SidebarDestination?
}
extension AppState { var moduleTabs: ModuleTabs { get } } // C126, C128 included
extension ModuleStateStore {
    func isRemoved(_ id: ModuleID) -> Bool      // from the marks, known before `presence` is
    var holdsDecisions: Bool { get }
    func tryNote(_ id: ModuleID) -> String?     // "Try also brings back Digests."
}
// Environment gains `removalBlocker: (ModuleRow) -> String?` (C127)
// SidebarHiddenReason gains `.removed`: "You removed it. Bring it back in Settings → Features."
```

- [ ] Failing tests: `testOffTabIsShownOnlyWhileNeverUsed`, `testLinksToARemovedTabGoHome`, `testUnreadMarksKeepTodaysMenu`, `testRemovedAfterRelaunch`, `testFirstFolderKeepsTheRemovedWorkbenchOpen`, `testRemovedDigestsKeepsTheTabForDecisions`, `testWorkbenchWithATerminalIsNotRemoved`, `testTurningOnBringsBack`, `testSharedSwitchBringsBackOnlyBoth`, `testSwitchOnAfterRemoveBringsItBack`, `testAStaleFeaturesListDoesNotBringBack`, `testFailedReturnIsTriedAgain`, `testTryThatNeedsDigestsBringsItBack`, `testTourSaysAModuleWasRemoved`.
- [ ] Implement, `make test-swift FILTER='ModuleTabsTests|ModuleStateStoreTests|SidebarSectionTests|HomeLinkTests|WelcomeTour'` passes, commit `feat(desktop): one rule for the tabs of modules`.

#### 12b: The menu

**Files:** Modify `Views/Sidebar/SidebarView.swift`, `App/SidebarSection.swift`. Test `SidebarSectionTests.swift`.

**Consumes:** `appState.moduleTabs`, `ModuleStateStore.{removed, isRemoved, bringBack}`. **Produces:** `HiddenItems.merged(userHidden: Set<String>, removed: Set<SidebarDestination>, isShown: (SidebarDestination) -> Bool) -> [HiddenItem]`, each tab once, in the menu's order; `HiddenItem { destination, isRemoved }`.

- [ ] Failing tests: `testHiddenListHasEachItemOnce`, `testBringBackFromHiddenListKeepsTheUserHiding`, `testHiddenIsClosedAtFirstAndKeepsItsState`, `testIconsFollowTheMenuWithoutHidden`, `testSectionWithNoVisibleTabHasNoHeader`, `testFailedBringBackSaysWhy` (Hidden). Implement, the filter `SidebarSectionTests|SidebarAutomationsVisibilityTests` passes, commit `feat(desktop): one Hidden list in the menu`.

#### 12c: Home

**Files:** Create `Views/Home/HomeModuleRows.swift` (the pure rule), `Views/Home/HomeModulesCard.swift`. Modify `Views/Home/{HomeView,HomeGridLayout}.swift`. Test: create `Tests/HomeModuleRowsTests.swift`, `Tests/HomeViewTests+Modules.swift`; modify `HomeViewTests+Grid.swift`.

**Produces:** `HomeGridSlot.modules`, the whole width under row 2; `HomeGridHeights.watchman: CGFloat?`, nil closes the gap (with Learn hidden too, Numbers takes the width); `HomeModuleRows.make(...) -> HomeModuleRows?` with `connect`, `modules`, `shown(isUnfolded:)`, `more`.

- [ ] Failing tests: `testHomeRowsByState` (six states), `testHomeShowsTwoRowsThenMore`, `testRowsLeaveOutWhatGettingReadyNames`, `testRowsLeaveOutWhatTheConsentCardAsks`, `testConnectRow`, `testWatchmanWaitsForAWorkbench`, `testWatchmanIsOfferedAfterTheFirstWorkbench`, `testUnknownStateDrawsNoCard`, `testGridClosesTheGapWithoutWatchman`, `testHomeSuggestionsTakeAtMost15Percent` (1200 × 800). Implement, the filter `HomeViewTests|HomeModuleRowsTests|HomeLinkTests|WatchmanHomeRowTests` passes, commit `feat(home): what is not set up, in one card`.

#### 12d: Tabs that hold something, and Settings

**Files:** Modify `Views/Components/{ModuleNotSetUpView,TabEmptyState}.swift`, `Views/Memory/MemoryView.swift`, `Views/People/PeopleListView.swift`, `Views/Digests/DigestListView.swift`, `Views/Settings/{FeatureManagerSection,FeaturesSettings}.swift`. Test: create `Tests/ModuleSurfacesTests.swift`.

- [ ] Failing tests: `testTabWithLeftoversShowsTheRow`, `testRemovedDigestsOffersBringBackInItsTab`, `testTheRowSaysTryBringsDigestsBack`, `testClosedModuleIsNotOnHomeAndItsTabSaysWhy`, `testUsedModuleHasNoRemove`, `testRemovedModulesInSettings` (absent when none; name, sentence, Bring Back), `testFailedBringBackSaysWhy` (Settings). Implement, the filter `ModuleSurfacesTests|EmptyState|FeatureEmptyStateViewTests` passes, commit `feat(desktop): removed modules in Settings, Try over what a tab holds`.

#### 12e: Together

- [ ] `testRemovedModuleIsGoneEverywhere`, `testBringBackShowsItEverywhere`, `testOpenTabOfARemovedModuleGoesHome` in `ModuleSurfacesTests`.
- [ ] Shots of screens 1–9 in light and dark (`Tests/DesignShots/DesignShotFixtures+Modules.swift`), compared with the mockup.
- [ ] `MODULE-01` and the `FEAT-02` sentences in `docs/inventory/features.md`; Home's layout in `docs/design/desktop-style-guide.md`.
- [ ] `visibleHelpScreenIDs` in `App/AppState+HelpChat.swift`, a commit of its own, after #1478 is in the umbrella.

**Failure and restart:** every surface reads the store, which reads the table; nothing is kept in a view except whether Home's card is unfolded.

---

### Task 13: The first workbench is explained before a panel opens

**Depends on:** T11. **Weight:** mechanical. **Covers:** §2.5, P21.

**Files:** Modify `Views/Workbench/WorkbenchesView.swift:140,218,272,282`, `ViewModels/WorkbenchesViewModel.swift`, Home's workbench empty state. Test `Tests/WorkbenchFirstFolderTests.swift` (create).

**Interfaces — Produces:** `WorkbenchesViewModel.addWorkbench(from: WorkbenchEntry) -> WorkbenchStep` with `WorkbenchEntry: CaseIterable { tab, home, emptyState, menu, chooseFolderButton }` and `WorkbenchStep { explain, openPanel }`.

- [ ] **Step 1: Write the failing tests:** `testNoWorkbenchEveryEntryExplains` (over `allCases`; only `chooseFolderButton` gives `.openPanel`), `testWithAWorkbenchThePanelOpensAsToday`, `testCancelReturnsToTheExplanation`, `testFirstFolderMarksTheModuleSetUp`, `testFailedCreationStaysOnTheExplanationWithTheReason`. **Step 2:** `make test-swift FILTER=WorkbenchFirstFolderTests`: FAIL.
- [ ] **Step 3:** Implement with the words of screen 5; `NSOpenPanel` is opened in one place only. **Step 4:** the same plus `FILTER='WorkbenchesViewModel|EmptyStateTabWiringTests'`: PASS. **Step 5:** commit `feat(workbench): explain before the first folder`.

**Restart** in the middle: no workbench was written, so the explanation is shown again.

---

### Task 14: Onboarding goals start unchosen

**Depends on:** T1. **Weight:** mechanical. **Covers:** §2.6, D6, D40, C40, C41, P23.

**Files:** Modify `WatchtowerCore/Services/OnboardingGoalsModel.swift:106-309`, `WatchtowerCore/Services/OnboardingFeaturePlan.swift` (reading and writing the kept selection), `WatchtowerCore/Services/OnboardingStateMachineV2.swift:62`, `WatchtowerCore/Services/OnboardingConnectPlan.swift` (every source for no goal, and the line under the title, chosen from the goals and the cards), `Views/Onboarding/OnboardingConnectStepView.swift` (the line under the title), `App/AppState.swift` (`reconcileOnboarding`). Docs `docs/guide/start/setup.md`, `docs/features/onboarding-v2.md`, `docs/onboarding-flow.md`. Test `OnboardingGoalsModelTests`, `OnboardingFeaturePlanTests`, `OnboardingGoalsStepTests`, `Tests/Core/OnboardingStateMachineV2Tests.swift`, `Tests/Core/OnboardingConnectPlanTests.swift`, `OnboardingConnectStepTests`, `AppStateTests`, the Home view tests. Shots: create `Tests/DesignShots/DesignShotFixtures+OnboardingNoGoals.swift` with the three scenes of screen 15, modify `DesignShotCatalog.swift` (their entries) and `DesignShotFixtures+ConnectAssistantScreens.swift` (its Connect scene takes the line from the same place as the step).

**Interfaces:** `OnboardingGoalsModel` keeps its API; only a first run's starting set changes, to empty. One method is added, `adoptFinishedInstall()`: when `onboarding_v2_goals` is absent it sets all four, in memory only (C40): nothing is written, so a stand-in is never taken for the owner's choice, and the next launch does the same. A stored empty list is a choice and stays. `AppState.reconcileOnboarding` calls it once the profile is read and the step is `complete`, before the model download is asked for. Every change of `selection`, by a goal or by Customize, is written to `onboarding_v2_goals_draft` as the whole selection (goals and hand-set switches; on reading, unknown goals and ids outside `customizableFeatureIDs` are left out, and a value that cannot be read counts as absent); a Continue leaves it, because `onboarding_v2_goals` holds no switches and the owner may quit on Connect and come Back; only `seedForRerun` removes it (C41). It is never read for the route or the step dots, and a finished install does not use it.

- [ ] **Step 1: Write the failing tests:** `testFirstRunStartsEmpty`, `testContinueWithNothingChosenTurnsAllOffExceptAlwaysOn` (knowledge search and attention detection stay on), `testConnectIsStillShownWithNoGoals`, `testRerunShowsWhatIsOnNow`, `testQuitOnTheGoalsStepKeepsTheChoice` (ticks before the first Continue, and after Back, are there on the next launch; saved goals win over the empty default), `testFailedSubmitStaysOnTheStep`, `testExistingInstallKeepsItsSwitches`, `testQuitKeepsTheCustomizeSwitches` (a feature switched off by hand stays off after a relaunch and Continue), `testQuitAfterContinueThenBackKeepsTheSwitches` (Continue, quit on Connect, relaunch, Back, Continue: the feature is still off), `testUnreadableKeptChoiceFallsBackToSavedGoals` (empty when there are none), `testKeptTicksDoNotMoveTheRoute`, `testRerunDropsKeptTicks`, `testFinishedInstallWithoutSavedGoalsReadsAsBefore` (C40; the step says finished, and only the database says finished; nothing is written), `testSavedEmptyChoiceStaysEmptyAfterRelaunch`, `testNoGoalsOffersEverySource` (a forbidden one is left out), `testDevelopmentOnlyStillSkipsConnect`, `testConnectLineWithNoGoals`, `testConnectLineWhenEverySourceIsForbidden`, `testHomeIsNotEmptyWithNoGoals` (Waiting for you and Day; not Watchman, which Task 12 lets the owner remove). **Step 2:** `make test-swift FILTER='Onboarding|AppStateTests|HomeView'`: FAIL.
- [ ] **Step 3:** Implement. **Step 4:** the same: PASS. **Step 5:** Compare shots of the three states with screen 15 in light and dark (`make desktop-shots DESKTOP_SHOTS=<dir>`); the scenes take their cards and line from `OnboardingConnectPlan`, as the step does, not from copies: the goals unticked, Connect with no goal, Connect with every source forbidden. Commit `feat(onboarding): goals start unchosen`, naming decision #756 (2026-10-14), which it reverses, D6 of the spec and ask #1645 in the body.

---

### Task 15: New target: Create, Brainstorm, Split into several

**Depends on:** none. **Weight:** hard. **Covers:** part 3 (sheet, after Create, the page button, which chat), D2, D7, D10–D12, C11–C13, P24, P25 (creation), P32–P34.

**Files:** Modify `Views/Targets/CreateTargetSheet.swift`, `Views/Targets/TargetsListView.swift` (open and scroll), `Views/Targets/TargetDetailView.swift` (`intentSection`, Add sub-target), `Views/Digests/DigestDetailView.swift` (the "Target created" line), `ViewModels/TargetAssistantViewModel.swift`, `App/AppState.swift:716` (`makeChatVM`), `WatchtowerCore/Services/TargetComposerLogic.swift`, `docs/inventory/targets.md` (`TGT-BRIEF-02`), `docs/features/target-brief-chat.md`, `docs/guide/features/targets.md` (steps 2–3 and the learn cards `targets-new`, `targets-extract`), `WatchtowerCore/Models/KeyboardShortcutCatalog.swift:65-66` and `docs/guide/reference/keyboard-shortcuts.md:111-112`. Create `ViewModels/TargetCreationModel.swift`, `Tests/TargetCreationModelTests.swift`, `Tests/TargetCreationLandingTests.swift` (where Create and Brainstorm lead, the list, the page's button, the digest's line). Test also `TargetComposerLogicTests`, `TargetBriefCenterTests`, `TargetAssistantViewModelTests`, `ComposedTextRedrawTests`.

**Interfaces — Produces:**

```swift
package static func split(_ text: String) -> (title: String, intent: String) // TargetComposerLogic; the title is deriveTitle(from:), unchanged
@MainActor @Observable final class TargetCreationModel {
    private(set) var isCreating: Bool; private(set) var errorText: String?
    func create(_ text: String, prefill: TargetPrefill?) async -> Target?
    func brainstorm(_ text: String, prefill: TargetPrefill?) async -> Target? // create, then TargetBriefCenter.startBrief(target:text:)
}
func brainstormChat() async -> TargetChatViewModel? // TargetAssistantViewModel: the active chat if it has no messages, else a new tab "Brainstorm", "Brainstorm 2", …
```

`makeChatVM` calls `brainstormChat()` instead of `readyChat()`, so the sheet and the page share one path. The chat is chosen when the queued job starts, not when the button is pressed. On the page the button saves the Intent, switches `selectedTab` to Assistant and starts the brief; the tab is otherwise chosen only when the page appears. The page sends the title, a blank line and the Intent; with an empty Intent, the title only. A title that `split` cut is not sent when the Intent already opens with the full line.

- [ ] **Step 1: Write the failing tests:** `testSplitKeepsEveryCharacter` (one line → intent `""`; many lines → the rest, inner blank lines kept, blank lines at its start and end dropped; empty first lines skipped; a 300-character line → a title cut at a word with "…" and the whole line first in the intent; an unbroken 200-character word → 120 and "…"; 120 → not cut; 121 emoji of several code points → counted as characters), `testCreateCallsNoAI` (a brief centre that fails the test), `testCreateSetsNoDueDate`, `testCreateFailureKeepsTheTextAndTheReason`, `testTwoQuickEntersMakeOneTarget`, `testBrainstormCreatesFirst` (the row exists when the centre is called), `testBrainstormWithoutAProviderKeepsTheTarget` (the text is the chat's message, with Retry), `testBrainstormAgainAfterNoReplyRetriesInTheSameTab` (one tab, one copy; also after a restart), `testBrainstormAgainWithChangedTextOpensANewTab`, `testBrainstormAgainAfterAFailedSendLeavesNoCopy` (sent once, the box is empty; words the owner added stay), `testPrefillStillLinksItsSource`, `testBlankTextCannotBeCreated`, `testBrainstormFromTheTargetPage` (sends the title and the Intent just typed, and the page is on Assistant), `testPageBrainstormStopsWhenTheIntentCannotBeSaved` (stays on Details), `testBrainstormUsesTheEmptyChat` (its first title "Task: …" and "New chat" both become the brainstorm name; a name the owner gave stays), `testBrainstormOpensANewTabBesideAConversation` (the old chat's rows and its running reply are untouched), `testBrainstormTabFailureShowsTheReason`, `testBrainstormTabNames`, `testLandingAfterCreateAndBrainstorm` (a pure function over the spec's table: opened from, action → stay, open Details, open Assistant), `testCreateScrollsToTheNewRow`, `testCreateOpensATargetTheFilterHides` (the filter is unchanged), `testDigestShowsTargetCreatedAndOpens` (the line, its Open, gone for another digest), `testBrainstormButtonOnlyOnOpenTargets`, `testBrainstormButtonDisabledWhileOneRuns`. The present `deriveTitle` tests stay as they are. **Step 2:** `make test-swift FILTER='TargetCreationModelTests|TargetComposerLogicTests|TargetBriefCenterTests|TargetAssistantViewModelTests|TargetCreationLandingTests'`: FAIL.
- [ ] **Step 3:** Implement: Create is prominent on Enter, Brainstorm on ⌘Enter, Shift+Enter a new line, "Split into several…" runs `runExtract` unchanged; tooltips and the field's hint from the spec. Text still being composed or dictated is committed first (`ComposedText.commit()`). What opens after Create and Brainstorm follows the spec's table, through `appState`'s present target navigation. Rewrite `TGT-BRIEF-02` to the wording of D7 with asks #3264, #3265, #1556 and #1570. **Step 4:** the same plus `FILTER='ComposedTextRedrawTests|TargetBriefCenterTests|KeyboardShortcutCatalogTests'`, `go test ./docs/guide/ ./internal/kb/ ./internal/learn/`: PASS. **Step 5:** compare with screens 6 and 14 (`make desktop-shots`), commit `feat(targets): Enter only creates`.

**Restart** after creation and before the first message: the target has its full text, and Brainstorm on its page starts it again.

**Until Task 16** the chat may still apply changes by itself (decision 11).

---

### Task 16: The brainstorm chat never applies by itself

**Depends on:** T1, T15. **Weight:** hard. **Covers:** part 3 (instructions), P25.

**Files:** Modify `docs/inventory/targets.md` (`TGT-BRIEF-01` axis 3 and `TGT-BRIEF-03`, the spec's wording) and `internal/tools/registry.go` (`resolveTrust`), `internal/db` (a reader of the mark). Test `internal/tools/registry_brainstorm_test.go`. Modify `ViewModels/TargetChatViewModel.swift:422-470,540,561,1037`, `Services/TargetBriefCenter.swift:162`, `Views/Targets/TargetChatView.swift` (the line and End Brainstorm), `Services/TargetActionExecutor.swift` and `ViewModels/TargetsViewModel.swift` (the write that checks the Intent), `WatchtowerCore/Database/Queries/ChatConversationQueries.swift` (reads the mark). For the command: `internal/tower/api/chat.go`, `internal/chatstore/commands.go`, `internal/chatstore/testdata/chat_writes.json`, the command list in `internal/chatstore/commands_test.go`, the writer list in `internal/db/live01_test.go`, a golden in `internal/tower/api/testdata`, `make gen-interface`, `Tests/Support/FakeChatTower.swift`. Test `TargetChatViewModelTests`, `TargetBriefCenterTests`, `Tests/Core/ChatConversationQueriesTests.swift`. Docs: `docs/features/target-brief-chat.md` and the guide pages that name Brainstorm.

**Interfaces — Produces:** `enum BrainstormState: String { case none = "", open, accepted }`; `ChatConversationQueries.brainstorm(_ db: Database, conversationID: Int64) throws -> BrainstormState`; the tower command `chat.set_brainstorm` with `ChatSetBrainstormRequest{WriteParams, ConversationID int64, State string}`, answered with `ChatDone`; `startBrief(target:text:brainstorm: Bool)`; `buildSystemPrompt` gains `brainstorm: Bool`.

`chat.set_brainstorm` works only on a `target` chat and refuses an unknown state. `open` is refused for a chat that has messages. `accepted` and `''` change only a row that is still `open`; for any other row they answer done and write nothing. The Mac waits for the answer before it goes on.

The mark is written as `open` before the first message is sent, on the chat that Task 15's `brainstormChat()` returns; if that write fails, nothing is sent and the brief is not returned to the chat's box, unlike a send that fails after the mark was written: there the mark is `open`, so sending from the box goes on with the brainstorm. A message the owner types after a failed mark is an ordinary one. If the chosen chat got a message or a running reply before the mark was written (`open` is then refused, or `isStreaming`), `brainstormChat()` is asked once more and gives a new tab; a second miss fails like a failed mark. A message the owner sends while the mark is being written on a chat that had none runs as an ordinary turn: no `BRAINSTORM` block, and `execute` applies as today once the mark is taken back; if taking it back failed, the mark is `open` and the chat asks. If the command failed but the mark read again is really stored as `open`, and the chat is not taken, the brainstorm starts; a mark that cannot be read is still a failed mark. An existing empty chat gets the name "Brainstorm" (C13) only once its mark is written, queued right before the send; after a failed mark or in a taken chat it keeps its name and the next number does not count it. A new tab has the name from the start. So a brainstorm's text lies in a box only where the mark is `open`. `startBrief` with `brainstorm: false` keeps today's busy-chat behaviour and its test. A chat that already has messages never becomes a brainstorm (D12). The one reuse is D14: a chat that holds only the same unanswered brainstorm text is retried, and only while its mark is still `open`; the mark is then not written again. If it is `''` (the owner pressed End Brainstorm), a new tab opens. A turn takes the state when it starts: `surfaceActions` works by the state at the start of the turn or at its end, whichever is `open`. This covers the `watchtower-action` blocks; a trusted write tool runs in Go, which reads the mark at the moment of the call, so one called after End Brainstorm in the same reply runs by its trust. While it is `open`, no action applies by itself and the card is a proposal. Changes of the mark:

| From | Event | To |
|---|---|---|
| `''` (a chat with no messages), or a new chat | the owner presses Brainstorm, in the sheet or on the target | `open` |
| `open` | an `update_intent` card for the chat's own target is applied, by `approve` or `approveAll` | `accepted` |
| `open` | the owner presses End Brainstorm | `''` |
| `open` | any other card applied (also an `update_intent` for another target), a card that failed to apply, dismiss, Retry, restart, approving a write tool's card | `open` |

A card's state lives in memory only, so `accepted` is a write of its own: `approve` and `approveAll` call one helper, `brainstormAccepted()`, right after `applyLive` succeeds for such an `update_intent` (in a batch, once) and before the follow-up is sent. The auto-apply path in `surfaceActions` never calls it. If that write fails, or the app quits before it, the change stays applied and the mark stays `open`, in memory too: the chat goes on asking, and the next accepted text or End Brainstorm writes it again. The helper updates only a row that is still `open`.

While the mark is `open`, the chat shows a line above its input, as on screen 13: "Brainstorm: every change waits for your Approve" and **End Brainstorm**. It covers the owner who dismisses the proposal and writes the target by hand. A failed End shows its reason and the line stays. Only the Mac may change the mark: the command makes the present Mac-only check of `internal/chatstore/commands.go` (`Origin.Transport`, "Only the Mac can do this."), because `chat.*` commands carry the phone's chat grant and this one can lift the Approve.

In Go, `resolveTrust` reads the mark by `Binding.ConversationID` right after the `AskFirst` check, so before `DirectApply` and the stored trust: `open` answers `TrustAsk`, and so does a failed read. `func (db *DB) ChatBrainstormOpen(ctx context.Context, conversationID int64) (bool, error)`; conversation 0 and a conversation with no row are not open, without an error. The owner's Approve is not affected.

**The proposed text in the reply (D21).** While the state is `open`, `surfaceActions` adds the text of every `update_intent` action, and the `intent` of every `create_child_target` that has one, to `displayText`: after the prose, before a `watchtower-question` block if the reply has one, under the line "Proposed text:" ("Proposed text for #N:" for another target, "Proposed text of “<title>”:" for a sub-target). Every line is quoted with `> `, so a fenced block inside the text is never read as a card. A quoted line that is followed by another non-empty one ends with two spaces, a Markdown hard break, so the text's line breaks stay visible; not inside a fenced block of the text. A text the prose already holds, before or after the question block but not in its JSON, compared with whitespace collapsed, is not added. With no prose the quote stands alone, without "(proposed N action(s))". The engine stores `displayText`, so the text survives a restart and needs no column. In any other state `displayText` is as today.

**An Intent changed meanwhile.** A card made in a brainstorm turn keeps the Intent its reply was built on: the turn saves it when its prompt is built, for the chat's target and for every target of the tree the prompt shows, and `reloadTarget()` in the middle of the turn does not change the saved value. A target the prompt did not show with its Intent has the Intent of the moment the card was made. Its `update_intent` is applied through `TargetQueries.updateIntent(_:id:intent:ifUnchangedFrom:)`; a `TargetIntentConflictError` fails the card with "The Intent changed after this text was proposed" and the usual FAILED follow-up, and the mark stays `open`. `TargetActionExecutor.apply` and `TargetsViewModel.updateIntent` gain an optional expected Intent; without it, so in every other chat, they write as today.

**The follow-up after the accepted text** ends with "The brainstorm is over. Wait for the owner's next message; change nothing until then." in place of "Continue with the task.", from `approve` and `approveAll` alike. If the mark could not be written, it ends with "Wait for the owner's next message; change nothing until then." and does not say that the brainstorm is over. From that applied text until the owner's next message, whether the mark was saved or not, the view model holds the wait in memory: every other follow-up of `approve` and `approveAll`, a failed one too, ends with the wait sentence and never with "Continue with the task."; follow-ups that go out as one turn do not contradict each other (the earlier "Continue with the task." is dropped from the prompt); and a turn that carries no new message of the owner is read by `surfaceActions` as a brainstorm turn, without the `BRAINSTORM` block in its prompt. A turn with the owner's new message ends the wait, also when held follow-ups ride on it; a message that could not be sent does not. A Retry carries no new message. A trusted write tool in Go follows the stored mark, so this wait does not cover it. In a chat whose brainstorm was not open every follow-up is unchanged.

**The notice of a held change.** While the state is `open`, every `execute` action that was held is counted in one notice, "N change(s) were NOT applied — decide on their cards.", in place of the "aimed at another task" one. In any other state that notice is unchanged.

The new block goes directly before `ChatQuestionsContract.promptBlock`:

```text
BRAINSTORM: The owner wants to think this target through before it is worked on.
Ask at most three questions, one at a time, each about what would change the
target most. Offer ready answers where they fit. When the owner says "Enough,
write it down", or after the third answer, stop asking. Then propose the text
of the target with an update_intent action in propose mode. Never apply it
yourself. Set a due date only if the owner named one.
```

- [ ] **Step 1: Write the failing tests.** Go: `TestBrainstorm_StandingTrustWaitsForApprove` (trust `execute` on the target surface: pending while `open`, applied after `accepted`, applied after the mark goes from `open` to `''` between two calls of one turn, applied in another chat), `TestBrainstorm_MarkUnreadableAsks`, `TestBrainstorm_OtherSurfacesUnchanged` (a chat with no mark, a conversation with no row, the automation surface and an `AskOnly` binding decide as before), `TestBrainstorm_ApproveStillApplies`, `TestChatSetBrainstorm` (each allowed change; `open` on a chat with messages, a chat that is not a target's and an unknown state are refused; `accepted` on a row that is not `open` writes nothing; the same request twice; a call that did not come over the Mac's socket is refused, for every state). Swift: `testApprovingAToolCardKeepsItOpen` (decision 12), `testAcceptedDueDateKeepsItOpen`, `testAcceptedSubTargetKeepsItOpen`, `testAnotherTargetsTextKeepsItOpen`, `testSecondBrainstormOpensANewChat` (the first chat's mark does not change), `testExecuteBecomesAProposalWhileOpen`, `testAfterTheAcceptedTextExecuteAppliesAsToday`, `testDismissKeepsItOpen`, `testApproveAllWithTheTextEndsIt`, `testApproveAllWithoutTheTextKeepsItOpen`, `testApproveAllWithOnlyFailuresKeepsItOpen`, `testFailedAcceptedWriteKeepsAsking` (the change is applied, the next `execute` is still a proposal), `testEndBrainstormRestoresExecute`, `testFailedEndKeepsTheLine`, `testBrainstormRetryKeepsTheOpenMark` (and a new tab once the owner ended it), `testMarkSurvivesARestart` (a new view model on the same database: still a proposal), `testRetryAfterAPartialReplyKeepsTheMark`, `testBrainstormBlockIsBeforeTheQuestionsBlock`, `testOrdinaryChatPromptIsUnchanged` (byte-equal), `testChatTakenMeanwhileOpensANewTab` (the first chat's box, mark and reply are untouched), `testChatTakenTwiceSendsNothingAndFillsNoBox`, `testProposedTextIsInTheStoredReply` (also read back by a new view model), `testProposedTextIsNotRepeated`, `testProposedTextWithAFenceMakesNoCard`, `testProposedTextStandsBeforeTheQuestionCard`, `testOrdinaryChatReplyTextIsUnchanged`, `testHeldExecuteSaysNotApplied`, `testProposedSubTargetIntentIsShown`, `testEditedIntentIsNotOverwritten` (by `approve` and by `approveAll`), `testIntentEditedWhileTheReplyIsWrittenIsNotOverwritten` (with another card approved in the middle of the turn, which reloads the target), `testTurnStartedOpenStaysAProposal` (End Brainstorm, and the accepted text, while the reply is being written), `testAcceptedTextFollowUpWaitsForTheOwner` (also after a failed write of the mark: it does not say "over"), `testOrdinaryChatIntentCardOverwritesAsToday`, `testUnreadableMarkAsks`, `testChangeApprovedAfterTheTextStillWaits`, `testChangeFailedAfterTheTextStillWaits`, `testTextAndDueDateApprovedWhileATurnRuns` (both orders), `testReplyToTheFollowUpOnlyProposes`, `testOwnersMessageCarryingTheFollowUpIsOrdinary`, `testOrdinaryChatFollowUpsAreUnchanged`, `testSecondTextOfOneReplyIsNotWritten`, `testWordsOfTheQuestionBlockAreNotTheProposedText`, `testProposedTextKeepsItsLineBreaks`, `testAMarkThatLandedOnATakenChatIsTakenBack`, `testAnOpenMarkCountsWhateverTheAnswerSaid`, `testAChatIsNamedOnlyOnceItsMarkIsWritten`, `testFailedMarkSendsNothing` (the write fails: no message goes out, the box stays as it was, the reason is shown; Brainstorm again works). **Step 2:** `go test ./internal/tools/ -run Brainstorm` and `make test-swift FILTER=TargetChatViewModelTests`: FAIL.
- [ ] **Step 3:** Implement. **Step 4:** `go test ./internal/tools/ ./internal/db/ ./internal/chatstore/ ./internal/tower/...`, `make gen-interface-check`, `make interface-test` and `FILTER='TargetChatViewModelTests|TargetBriefCenterTests|ChatConversationQueriesTests|TargetActionExecutorTests|ChatTablesWriteGuardTests'`: PASS, `TGT-BRIEF-01` and `-03` guards unchanged. Render the chat (`make desktop-shots`) with the mark open, with a proposed text and with the refused card, light and dark, and compare with screen 13. **Step 5:** commit `feat(targets): brainstorm asks first and only proposes`.

---

### Task 17: The same "?" on every tab

**Depends on:** none. **Weight:** hard. **Covers:** §4.1, P26, P27, P35, P36, P37.

**Files:** Create `DesignKit/ScreenHelpButton.swift`, `WatchtowerCore/Services/ScreenHelpTable.swift`, `WatchtowerCore/Services/HelpChatChoice.swift`, `Views/Chat/ScreenHelpCard.swift`, `Tests/ScreenHelpTests.swift`. Modify `App/Navigation.swift` (`sidebarToggleRow`), `App/AppState.swift`, `App/AppState+Chat.swift`, `App/AppState+HelpChat.swift`, `ViewModels/ChatViewModel.swift`, `Views/Chat/HelpChatPanel.swift`, `Views/Chat/ChatThreadView.swift`, `Views/Calendar/RecordingSearchView.swift`, `Views/Inbox/ActionStripView.swift`, `Views/Inbox/List/{InboxListPanel,InboxListSwitcher}.swift`, `docs/features/in-app-help.md`, `docs/guide/features/{ai-chat,menu,inbox}.md`. No tab's header is touched.

**Interfaces — Produces:**

```swift
struct GuideSection: Equatable { let path: String; let anchor: String? }
struct ScreenQuestion: Equatable { let text: String; let guide: GuideSection; let action: Action
    enum Action { case ask, reactionCheatSheet } }
struct ScreenHelp { let title: String; let questions: [ScreenQuestion] } // one to three
enum ScreenHelpTable { static func help(for: SidebarDestination) -> ScreenHelp } // a switch without default
enum HelpChatChoice { static func decide(last: ChatLandingPolicy.LastConversation?, now: Date) -> ChatLandingPolicy.Decision }
enum ChatPanelKind { case ask, help }
extension AppState {
    var helpViewModel: ChatViewModel? // beside chatViewModel: the same client, its own saved keys
    var chatPanel: ChatPanelKind? // the one panel on screen; isHelpChatShown stays, as "chatPanel is .ask"
    func askHelp(_ text: String, guide: GuideSection?) async
}
```

`helpViewModel` is a second `ChatViewModel` over the one `ChatClient`, with its own `UserDefaults` keys for all three things a model saves: the new-chat draft, the chats to discard, and "the right panel is open". So the two never discard each other's drafts, and help never opens the right panel of a work chat, now or after a restart. The help model never opens a right panel at all: not on a press (decision 14 says what each press does: sources, an artifact, an edit card's version, **Open the panel**), and not by itself when an answer writes an artifact or the agent opens the browser. Code that means the chat on screen (`AppState.chatViewModel` in the browser card, `AppState+Chat.swift:73`) is checked for a card shown in the help panel.

Whatever closes the ⌘/ panel today (a `watchtower-nav://` link, the welcome tour) closes either panel. Going to Chats closes the ⌘/ panel as today, and the help panel only when Chats shows the help chat itself.

The questions and their sections are the table of §4.1, word for word. If `ScreenHelpTable` cannot see `SidebarDestination` from `WatchtowerCore`, it lives beside it in `App/`.

- [ ] **Step 1: Write the failing tests.**
  - Table: `testEveryDestinationHasOneToThreeQuestions` (over `allCases`: different, none empty), `testEveryQuestionNamesAnExistingGuideSection` (reads `docs/guide/`, the anchors made as `guide.go` makes them).
  - Button: `testTheButtonIsInTheMenuRowOpenAndFolded`, `testInboxHasOneQuestionMark`, `testTheTourKeepsTheCardClosed`, `testCardClosesOnEscTabChangeAndCommandSlash`.
  - Card: `testTheFieldSendsTheTypedWordsWithTheScreen` (closes the card; an empty or blank field sends nothing), `testReadTheGuideOpensTheGuide` (with and without a tool), `testNoToolReplacesTheFieldWithSetUpAI` (the line, the arrows, no field; **Set Up AI** opens Settings → AI).
  - Help chat: `testAQuestionGoesToAFreshHelpChatElseToANewOne` (just under and exactly 2 hours, deleted, archived, still answering), `testTheWorkChatItsReplyQueueAndDraftAreUntouched` (a saved chat with queued messages, which then go out by themselves; the new-chat screen), `testStartingHelpNeverDiscardsTheWorkChatsNewChat` (and the other way round; first use in a launch, after a restart), `testChatsAndCommandSlashStillOpenTheWorkChat`, `testAQuestionWaitsBehindARunningHelpReply`, `testUnreachableChatKeepsTheQuestionInTheHelpBox` (a fresh help chat, none, an old one; nothing is sent on reconnect), `testOnePanelAtATime` (each with its own title), `testAskAIAndLearnCardsShowTheWorkChatOverHelp` (Ask AI with text and without; the text is in the work box, the help box is unchanged), `testNavLinkAndTourCloseTheHelpPanel`, `testSourcesOpenInsideTheHelpPanel` (Esc goes back to the feed; the work chat and its queue are untouched), `testAnArtifactInHelpOpensInChats` (also a version from an edit card; the work chat's queue is in its box), `testOpenThePanelInHelpShowsTheBrowserInChats` (the sign-in card is still waiting and can be answered), `testHelpNeverSavesTheRightPanelOpen` (an answer that writes an artifact; a new work model afterwards), `testNewStartsAnotherHelpChat`, `testOpenInChatsTakesTheBoxAndTheQueueAlong` (also when the chat is picked in the list; off with no help chat yet), `testDeletingTheHelpChatClosesThePanelAndKeepsTheText` (deleted, archived, undone), `testTheHelpChatOpenInChatsTakesTheQuestionThere`.
  - No AI: `testNoToolOpensTheGuideAndMakesNoChatCall`, `testAPendingOrFailedCheckCountsAsAvailable`, `testAProviderWithoutAToolCountsAsAvailable`, `testNotSignedInShowsReadInTheGuide` (and not for a typed question or another error), `testCheatSheetOpensWithoutAProvider` (P27: no chat call).
- [ ] **Step 2:** `make test-swift FILTER=ScreenHelpTests`: FAIL.
- [ ] **Step 3:** Implement. The question never passes through the work chat's model.
- [ ] **Step 4:** `FILTER='ScreenHelpTests|HelpChatPolicyTests|ActionStripActionsViewTests|InboxReadingPaneTests|NoOwnerEmptyStateViewTests|PopoverSurfaceTests|RecordingSearchViewTests|InboxRouteTests|WelcomeTourAppStateTests|ChatReadingPlaceMacTests|MainChatLiveLineTests'`: PASS; `go test ./docs/guide/` for the changed pages.
- [ ] **Step 5:** Read every guide section of the table and check that it answers its question; the test sees only that it exists. A section that does not answer gets the missing sentences in its page, by `docs/guide/WRITING.md`. A question or a section is not swapped for another without the owner: the table is approved. The report lists all the questions with "answers" or what was added. Then `go test ./docs/guide/` again: PASS.
- [ ] **Step 6:** Shots: the card on Targets, Inbox and Usage; the menu folded; no AI; the help panel with the link under the error. Commit `feat(help): the same question mark on every tab`.

**Failure and restart:** the panel's present errors and Retry apply. A question not yet sent when the app quits is not sent later. The id of the help chat survives a restart; the link under an error does not.

---

### Task 18: The short brief

**Depends on:** none (T3 is merged). **Weight:** hard. **Covers:** §4.2, C4, P28. **Design:** [2026-12-30-short-brief-design.md](../specs/2026-12-30-short-brief-design.md) holds the rules, the texts and the failures; it wins over this task where they differ. Approved in ask #1699.

**Files:** Create `internal/inboxfeed/shortbrief.go` (the rules, pure), `shortbrief_read.go` (the records, in the feed's own read transaction), `shortbrief_test.go`, `internal/inboxfeed/testdata/short_brief_cases.json`; `WatchtowerInterface/…/Inbox/ShortBriefText.swift`. Modify `internal/tower/api/inbox.go`, `internal/inboxfeed/{legacy,changetables}.go`, `internal/hub/slices/sources/inbox.go` (`short` survives the record budget), `Views/Inbox/InboxDayPane.swift`, `WatchtowerMobile/Sources/Features/Inbox/InboxCardDetailView.swift` with a new `InboxShortBrief.swift`, `docs/features/inbox-core.md`, `docs/guide/`.

**Interfaces — Produces:**

```go
type ShortBrief struct { // LegacySection.Short, omitempty; nil = the present card
	Lines    []BriefLine // at most 3
	Waiting  int         // the folders' waiting plus the Messages stand-in's; 0 with nothing_due: no number
	Sentence string      // nothing_urgent, nothing_due or "" (none)
	RestOpen bool
}
type BriefLine struct {
	Title, Reason string
	Action        string // reply, prepare, open
	RefKind       string // inbox_item, target, track, issue, event, workbench
	RefID         string
	Link          string // issue
	Detail        string // a target's text and intent, clipped; the phone's Open
	Due           string // yyyy-MM-dd
	Start         string // event, RFC 3339 UTC: the client writes the hour in its own zone
}
func shortBrief(b briefItems, facts briefFacts, today string, now time.Time) *api.ShortBrief
```

- [ ] **Step 1: Write the failing tests** from `short_brief_cases.json`: every row of the design's tables "Failures and races" and "Promises and their tests". **Step 2:** `go test ./internal/inboxfeed/ -run ShortBrief`: FAIL.
- [ ] **Step 3: Go.** Implement; `ChangeTables` gains `calendar_events`, `linear_issues`, `owner_asks`; `make gen-interface`. Run `go test ./internal/inboxfeed/ ./internal/tower/... ./internal/hub/slices/...`, `go test ./internal/db/ -run LIVE01`, `make interface-test`; `BenchmarkInboxFeedBuild` before and after. Commit `feat(inbox): the short brief's lines in the feed`.
- [ ] **Step 4: Mac**, then **Step 5: phone** (they may run side by side after Step 3). `make test-swift FILTER='InboxShortBrief|InboxDayPaneTests|InboxBrief'`, `make mobile-test MOBILE_FILTER=Brief`. Compare with screen 3 and the task's mockup. Commit each.
- [ ] **Step 6:** docs, review, gate, merge.

---

### Task 19: The Inbox line "Not set up"

**Depends on:** T7, T12. **Weight:** mechanical. **Covers:** §2.4 (Inbox), P19 (Inbox line), P22 (Inbox).

**Files:** Create `Views/Inbox/List/InboxNotSetUpLine.swift`, `Tests/InboxNotSetUpLineTests.swift`. Modify `Views/Inbox/List/InboxListPanel.swift`.

**Interfaces — Consumes:** `ModuleStateStore.notSetUp`, `Feed.setup`. **Produces:** `InboxNotSetUpLine.modules(store:setupState:) -> [ModuleRow]`.

- [ ] **Step 1: Write the failing tests:** `testLineNamesOnlyTheThreeInboxModules`, `testNoLineWhileNewOrUnknown`, `testLineAfterSkippedToo`, `testLineLeavesOutClosedModules`, `testShowUnfoldsCompactRows`, `testRemoveInTheLineRemovesItOnHomeToo`, `testNoModulesNoLine`, `testInboxSuggestionsTakeAtMost15Percent` (default size). **Step 2:** `make test-swift FILTER=InboxNotSetUpLineTests`: FAIL.
- [ ] **Step 3:** Implement: "Not set up: Idea finder, Track my threads" and **Show**, below the folded group. **Step 4:** the same: PASS. **Step 5:** compare with screen 3, commit `feat(inbox): one line for what is not set up`.

---

### Task 20: Documents, a rehearsal on a copy, the gate and the PR

**Depends on:** all. **Weight:** hard. **Covers:** "Documents changed with the code", "Order and gates".

**Files:** Create `docs/features/quiet-start.md`. Modify `docs/features/README.md`, `CLAUDE.md` (one line), `docs/features/{inbox-core,inbox-folders,target-brief-chat,feature-manager,first-run,onboarding-v2,in-app-help,always-on-hub}.md`, `docs/guide/features/{inbox,inbox-tune,targets,briefings,home}.md`, the first-run pages in `docs/guide/start/`, the shortcuts in `docs/guide/reference/`, the release notes.

- [ ] **Step 1:** Write the documents after `docs/guide/WRITING.md`; pages stay under 8 KB. `features/inbox-tune.md` says that a channel entry whose older messages are gone is not folded by a rule that names people. The release notes start with: "This version clears your Inbox once, folders included. Targets, chats, automations and synced messages stay." Run `go test ./docs/guide/ ./internal/kb/ ./internal/learn/`. Expected: PASS.
- [ ] **Step 2: Rehearse on a copy.** The owner names the database. Make the copy with the **installed** app's tools, into a new workspace folder outside the repo; a repo-built binary opens only that copy, with syncing and model calls off. A database encrypted for the installed app may refuse a repo-built binary (`docs/features/db-encryption.md`): then the rehearsal uses a signed test build, never the live file. Check: the counts per table before and after differ only as `TestFreshStart_DeletesExactlyTheList` allows; the open approvals are the same; the step's duration (write it in the PR; if the write lock is held longer than 5 seconds, tell the owner before the PR); a second start deletes nothing; no old item returns after one detector pass. Only counts and durations go into the report, no content. Ask the owner before deleting the copy.
- [ ] **Step 3:** Walk through screens 1–15, 30 and 31 in the built app on a fresh workspace and on the copy, and on the iPhone simulator.
- [ ] **Step 4:** Merge `origin/main` into the umbrella, renumber the migration if needed, run the full gate, then the final review of the whole branch (`debate-review`, whose panel has codex in it). Fix until it converges.
- [ ] **Step 5:** `scripts/leak-check.sh origin/main..HEAD`, push, one PR `feature/quiet-start` → `main`. Its body names the rehearsal's result, the Linux jobs CI must run, and that the release clears the Inbox. Before it merges, check the migration's number against `origin/main` and the open PRs once more; if an open PR holds a lower number, stop: that PR merges or is renumbered first (Global Constraints). Merge only after the owner says yes to this merge, in the terminal, with the rehearsal's result in front of them, and only when CI is green, read from the jobs' conclusions. A green CI, or the approval of this plan, is not that yes: the release after it clears the Inbox for good.

**A failure after the release:** the deletion cannot be undone (D5). A failed fresh start leaves the old Inbox and tries again at the next start; the reason is in `inbox_setup.fresh_start_error` and the daemon log.

---

## Where each promise is tested

| Promise | Task | Promise | Task | Promise | Task |
|---|---|---|---|---|---|
| P1 | 2 | P11 | 10 | P21 | 13 |
| P2 | 2 | P12 | 9 | P22 | 12, 19 |
| P3 | 2, 4 | P13 | 10 | P23 | 14 |
| P4, P4a–P4f | 3 (P4g: 6) | P14 | 10 | P24 | 15 |
| P5 | 3 | P15 | 10 | P25, P25a, P25b | 15, 16 |
| P6 | 4, 5, 7 | P16 | 1 | P26 | 17 |
| P7 | 5 | P17 | 6 | P27 | 17 |
| P8 | 5 | P18, P18a | 1, 10; 1, 11 | P28 | 18 |
| P9 | 8 | P19 | 11, 12, 19 | P29 | 1, 9 |
| P10 | 10 | P20 | 11 | P30 | 4, 5, 7 |
| P31 | 3, 6, 7, 10 | P32 | 15 | P33 | 15 |
| P34 | 15, 16 | P35 | 17 | P36 | 17 |
| P37 | 17 | P40 | 11, 12, 19 | P41 | 11 |
| P42 | 11 | P43 | 11 | P44 | 11 |
| P50–P53 | 5 | P54 | 5, 7 | | |
