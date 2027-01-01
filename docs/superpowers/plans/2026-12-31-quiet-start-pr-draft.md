# Quiet start: an Inbox set up from your own words, modules you choose, targets created as written, help on every tab

## Summary

A new install turned everything on and filled the Inbox before the owner had chosen anything. After this change nothing is chosen for them.

> **This release clears every existing Inbox once, folders included, and it cannot be undone.** Targets, chats, automations, approvals, tracks, ideas, day plans and synced messages stay. Read "The one-time clearing" before merging.

- **Inbox.** The owner says in their own words what matters; a draft turns it into rules they can read and change. Rules put items on top or fold them; nothing is hidden for good. An approval, a reminder or an agent's question is never folded. The Mac and the iPhone show the same groups and counts.
- **Modules.** Twelve parts of the app look the same until they are set up: one sentence, **Try**, **Remove**. A removed module comes back from the menu or Settings.
- **New target.** Enter only creates it, as written. **Brainstorm** asks first, and in that chat every change of the target waits for Approve until the proposed text is accepted. **Split into several…** is the former "Extract with AI".
- **Help.** One "?" on every tab, with ready questions and a help chat of its own, so a work chat is never interrupted.
- **Short brief** on the Morning brief card, computed in Go, the same on both devices.
- Onboarding goals start unchosen; the first workbench is explained before a folder panel opens.

Specs: `docs/superpowers/specs/2026-12-27-quiet-start-design.md`, `2026-12-31-fresh-start-design.md`. Map of the parts and their notes: `docs/features/quiet-start.md`.

## The one-time clearing

- The daemon does it at the first start after the update, before any detector or automation, in one transaction: whole or not at all. Never on a new install, never on the always-on host. Contract INBOX-11.
- It may hold the database for 4 seconds at most. Longer: it undoes itself, the old Inbox stays, the Inbox says why, and the next start tries again. On a Mac about three times slower than the one measured, with as large a database and an always-on host, every try can be too slow: the old Inbox then stays, with the reason on screen, and no data is lost. A sync that waits for the database meanwhile loses no write (tested with the product's own limits).
- What was stored before is remembered, so old mail, events, issues and comments do not come back as new.
- **Known limits** (accepted, listed in the fresh start spec): the Mac's clock set back right after the clearing; the Mac asleep before its always-on host learned of the clearing; two rare losses of a new Slack message's place in the Inbox, only with a host that syncs Slack itself, which the usual setup cannot have.

- **With an always-on host: update the host first, then the Mac.** A host still on the previous version applies the deletions but drops the memory of what was old, and updating it later does not bring that back: a second brief for the day and old invites can return. Nothing is lost.

**Rehearsal on a copy of a real database:** <!-- FILL: done / not done -->
- time under the lock with a warm and with a cold disk cache: <!-- within / not within the limit -->
- the same with an always-on host's journal: <!-- within / not within the limit -->
- only the listed tables changed; approvals and the setup draft are the same: <!-- yes / no -->
- a second start clears nothing; no old item comes back: <!-- yes / no -->

## Migration

`00290_quiet_start.sql`: new tables and `ADD COLUMN` only, in one transaction. Checked right before this PR against `main` and the trees of all open PRs: <!-- date, result -->. If an open PR with a lower number is merged first, or one takes this number, this branch is renumbered before the merge.

## Final review of the whole branch

Two reviewers, codex, three specialists and a judge read the branch as one change; no blocker. Fixed before this PR:

- Only the signed Mac app can end a brainstorm. Before, any local process could, and a tool the owner trusts would then have run without Approve.
- New tests: the clearing on a really full disk (`SQLITE_FULL`: everything stays, the next start finishes it), and the chat's id reaching the tools of Antigravity, Codex and OpenCode.
- A brief line about an open Jira or Linear message opens its ticket instead of saying the message is gone; `watchtower inbox` counts folded messages apart; the brief's card has one name on the Mac.

Left for later, all with an always-on host or minor: a brief line made on the other host can show another target's due date; that host can say "Nothing urgent" while an agent's question waits on the Mac; two similar first names can be taken for one in the rules draft, which the owner sees before saving.

## How tested

- Full local gate before the last fixes: green. `make lint-all`, leak check, script tests, all Go packages with coverage, Go race, the Desktop suite with the Kit, strict pool, Swift UI tests, the iPhone suite, the Stream Deck plugin.
- After it only an iPhone demo file, two Go test files and one spec line changed: their tests and lints, and then the whole CI on the branch, green. <!-- link the CI run of the PR's commit -->
- Screens: the main quiet-start screens of the Mac were looked at as rendered pictures over sample data, not in a running app. <!-- simulator, rehearsal -->
- **Not checked live:**
  - Dictating by voice into a target's Intent. Tests cover a phrase still being composed there when the theme changes, and the save when the tab changes or the page closes (`ComposedTextRedrawTests`), and which field dictation writes to (`DictationTargetTests`). No test speaks into it.
  - Antigravity in a brainstorm chat. Tests cover each step: Antigravity starts our tools with the chat's number (`TestAgyChatUsesOurTools`); the `mcp` command finds the chat by that number (`TestMCPChat_BrainstormWaitsForApproveByTheConversationFlag`); and a tool call from a chat whose brainstorm is open waits for Approve, even for a trusted tool (`TestBrainstorm_StandingTrustWaitsForApprove`, the same for every provider). No single test goes from Antigravity itself to the waiting Approve.
- **Only CI can run these** (no Docker on the Mac used): Go Build (Linux), Go (linux/arm64), Go Test and Go Lint on Ubuntu, Swift with CI's Xcode.
- **CI does not run these on a PR**, so they ran locally, before the last fixes: Go race, Swift UI tests.
- `BrowserCommandFrameTests.testFrameMountedInTheMiddleOfALongTextGetsNoKey` fails intermittently; the code under test is unchanged from main; tracked separately.
- Known red outside this change: the full `make desktop-shots` (not in CI). <!-- check whether main is red too -->

## User guide

- [x] The change is user-facing and `docs/guide/` is updated in this PR

## Checklist

- [x] Tests added or updated for the change
- [ ] No live data <!-- leak-check on the final range -->
- [ ] `docs/inventory/`: new INBOX-10, INBOX-11, MODULE-01; changed contracts approved in the asks named in the specs <!-- verify the list against the diff -->
- [ ] Schema change: migration, `schema.sql` and snapshots <!-- after the last merge of main -->

## Before the release

- **The release command does not read the release notes.** Take them by hand from "Release notes" in `docs/features/quiet-start.md`. They begin with the clearing.
- Merging this is not a release. The clearing reaches people only with the next one.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
