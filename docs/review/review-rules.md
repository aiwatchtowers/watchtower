# Review Rules

> **Priority 0 — does the change actually work?** Before any style/DRY/architecture critique,
> every reviewer must first establish that the change **does what it is supposed to do**: it
> builds (`make build`, and `swift build` if Desktop changed), `go vet` and `make lint` are
> clean, the tests it adds actually exercise the real behaviour and would fail if it broke, and
> they run green under `go test ./... -race` rather than racing, false-greening, or depending on
> an un-mocked AI subprocess. A beautifully-styled change that does not verify working behaviour
> fails review. Weigh dimension **6 (AC correctness)** and **7 (test quality)** first; everything
> else is secondary.

Project-specific binding review rules, assembled over time from merged PRs and `debate-review`
reflections. Every review agent (prosecutor, codex, judge, style-guardian, the pr-review-toolkit
specialists) reads this file. Empty sections are fine — agents fall back to the dimension definitions in
`.claude/skills/debate-review/references/agent-prompts.md` plus `CLAUDE.md` and `docs/inventory/`
until rules are filled in here.

Format: under each dimension, one bullet per rule. Keep each rule concrete and testable (a
reviewer should be able to point at code and say pass/fail). Cite the PR or lesson it came from.

## 1. Architecture style

- New backend code lives in `internal/<domain>/`; cross-cutting seams go through interfaces (`ai.Provider`, `digest.Generator`) so they stay mockable in tests. (seed)
- Desktop code follows Models → Queries → ViewModels (`@MainActor`, `@Observable`) → Views; UI reads SQLite through GRDB `ValueObservation`, never raw SQL in a View. (seed)
- A daemon pipeline phase added/reordered must preserve the documented phase order (detectors → classifier → AI prioritize → … → unsnooze); do not insert a phase that depends on later output. (seed, see CLAUDE.md Inbox Pulse)

## 2. Architecture decision correctness

- Do not add a speculative export (function, type, interface, CLI flag) with no caller in the same change; defer it until something needs it. (seed)
- Reuse the existing pipeline/table for a domain instead of spinning up a parallel one; extend `digest.Generator` / the existing detector rather than duplicating the flow. (seed)
- Never force a full Slack sync on first run — search/incremental sync handles a fresh DB; full sync on a large workspace takes hours. (seed, CLAUDE.md Sync Architecture)

## 3. Code style

- Wrap returned errors with `%w` and enough context to locate the call site; no bare `return err` that loses the operation. (seed)
- Go names are idiomatic and stutter-free (`inbox.Item`, not `inbox.InboxItem`); `gofmt` is clean. (seed)
- Use "polling" (not "pooling") in retry/wait helper identifiers. (seed)

## 4. Solution efficiency

- Batch SQLite writes / avoid N+1 queries in pipeline loops; load once and index in memory where a per-row query would otherwise run. (seed)
- Do not add work to the hot sync path that a daemon phase already does (e.g. re-deriving inbox state the detector already wrote). (seed)

## 5. Codebase fit

- Tests reuse the established helpers: mock `digest.Generator` (never call the live `claude`/`codex` subprocess), `baseMux()` / `messageMux()` for Slack API stubs, the shared query layer. (seed)
- For TCC isolation use `--setting-sources project,local`; never set `CLAUDE_CONFIG_DIR` (any value breaks keychain auth → "Not logged in"). (seed, memory)
- A by-id domain getter returning `(*T, error)` maps `sql.ErrNoRows → (nil, nil)` so callers can distinguish not-found from a real error (the GetDigestByID pattern); wrapping ErrNoRows with `%w` leaks the stdlib sentinel and turns every downstream `if x == nil` not-found branch into dead code. (2026-06-28)

## 6. Requirement correctness (AC)

- A change that claims to fix a bug must add a test that fails on the pre-fix code and passes after — not just a green happy-path test. (seed)
- For a subtle data-corruption fix, verify the new regression test by mechanically reverting the fix, running the test to capture the real failure, then reapplying — not by reasoning that it "would" fail. (2026-07-26)
- A capped window + timestamp watermark must be tie-safe at the timestamp's resolution: ORDER BY ts,id and drain boundary ties, and the guard test must seed more-than-cap same-timestamp rows. (2026-07-04, 3rd recurrence 2026-07-15)
- A capped query (LIMIT N) paired with a watermark advance is a lossy pair: advance the watermark only with proof the window was fully consumed — to the last fully-processed row, never past an unprocessed one. (2026-07-04)
- An AI-output "stop/clean/success" decision must key off an AFFIRMATIVE field (`Done==true`), never off the absence of a field — unmarshal-only parsing collapses "model said stop" and "model emitted garbage" into one branch right before a destructive side effect fires. (2026-06-25, verbatim recurrence 2026-07-15)

## 7. Test quality + race risk

- `:memory:` SQLite DBs must set `SetMaxOpenConns(1)` — otherwise a transaction opens a fresh, empty connection and the test false-greens or panics. (seed, CLAUDE.md)
- Tests needing a custom `conversations.history` handler use `baseMux()`, not `defaultMux()` — Go 1.25 panics on duplicate `HandleFunc` registration. (seed, CLAUDE.md)
- The AI generator is mocked in tests; a test must never shell out to the real `claude`/`codex` CLI. (seed)
- `docs/inventory/` guard tests (`Test<Module>NN_`) are load-bearing: do NOT weaken their assertions, rename them out of the convention, or split them into weaker tests. A change that needs to is **stop-and-ask-the-owner**. (seed, CLAUDE.md Behavior Inventory)
- New behaviour gets a `-race`-clean test; a data race that only appears under `-t race` is a blocker, not a flake. (seed)
- A test that starts a subprocess (fake `claude`/`codex` stub, helper binary) kills its process group and waits for it in `t.Cleanup`, on the cancel/timeout path too; a stub left reparented to PID 1 after `go test` exits is a blocker. (CLAUDE.md Agent-driven runs)

## 8. Regression / blast radius

- DB schema migrations are forward-only and versioned; bumping the schema version requires the migration plus updated Swift `FetchableRecord`/`Codable` models that read the new shape. (seed)
- Changing a public Go interface (`ai.Provider`, `digest.Generator`) or a CLI flag updates every implementation/consumer in the same change; keep the old form if back-compat is needed. (seed)
- Widening a sync/backfill time window (or any watermark lookback) requires auditing every downstream consumer that selects on synced_at/updated_at without its own event-time bound — backfilled rows inherit fresh sync timestamps and replay as "new" into detectors; a detector query with no event-time predicate is the tell. (2026-07-31)
- A migration that UPDATEs a column covered by an `AFTER UPDATE OF <cols>` trigger on the same table, or mirrored into a standalone FTS5 shadow table, must re-sync the dependent side effect (rebuild the FTS/trigger output) in the same migration — plus a test that queries THROUGH the dependent index/view post-migration, not just the base table. (2026-08-03/04, PR #58)
- Rebuilding `messages` (or any table an FTS index is keyed to by rowid) copies `rowid` explicitly, and writes to it never use REPLACE — SEARCHIDX-01. (2026-10-20, #872)
- A write to `owner_asks` (Go or Swift) is one literal SQL statement — never assembled from parts at run time, never a GRDB record write — and never rewrites `payload` after filing (the merge's folder-ask `$.other_bench` update aside; a SQL migration's table rebuild may only copy the column verbatim): an ask's questions and checklist key its "Not clear?" item chats by position, and `internal/db/ask_payload_guard_test.go::TestAskPayloadItemsAreNeverRewritten` sees only literals. One exception is built at run time: `internal/workbenchfolders`' `pinHomeThenMove` / `pinHomeSQL` (askMove, homePins) re-key `owner_asks`' folder and bench columns only, never `payload`, pinned by `internal/workbenchfolders/ask_payload_helper_test.go::TestOwnerAsksBuiltSQLNeverNamesPayload`. (2026-11-27, #2412)

## 9. DRY + error handling + security

- A swallowed error (caught/ignored without log or return) is a blocker unless it is a documented known-safe idempotency case (e.g. already-resolved); rethrow/return everything else so it surfaces. (seed)
- No committed credentials, Slack/Google tokens, or machine-absolute paths (`/Users/...`); load secrets from config/keychain and gitignore token files. (seed)
- A macOS TCC prompt triggered by `Watchtower.app` is a **P0**: fix the attribution, never suppress the symptom or blame the source CLI. Note that `responsibility_spawnattrs_setdisclaim` in the daemon spawn path — the obvious fix, and what this rule used to recommend — was tried and rolled back: it does move `responsible_path`, but `tccd` resolves the *subject* shown in the prompt by walking up from the binary's physical path to the nearest `.app` and reading its `CFBundleIdentifier`, so the dialog still said `Watchtower.app`. Signing the CLI with its own `--identifier` did not move it either. The open direction is a sub-bundle (`Contents/Helpers/WatchtowerCLI.app` with its own `Info.plist`), so the upward walk terminates somewhere else. (seed, memory)
- SQL is parameterised; never string-concatenate user/Slack data into a query. (seed)
- This repository is public: no live-install data in tests, fixtures, docs, plans, audits or reports — no real Slack/Google/Jira ids, corp mail domains or workspace/company names, personal or colleague emails and names, usage stats read off a live database, or local absolute paths. Use placeholders (`<corp-workspace>`, `<corp-domain>`, `<owner-slack-id>`, "colleague A") and neutral samples (`acme`, `example.com`); an agent that audits or reports on the owner's live install redacts before writing into the repo. `scripts/leak-check.sh` (pre-push hook via `make hooks`, CI "Leak Check") catches the known shapes; a hit is a blocker. (2026-09-26 scrub)
- A new pipeline or poll-loop wired into the daemon block must receive the same logger its siblings get and log its errors like the sibling it cites; a nil logf in a production factory is a wiring defect, not a style choice. (2026-07-15, 2nd recurrence 2026-07-31)
- An existence-check helper used for validation must distinguish `(false, nil)` from `(false, err)` at every call site — fail the operation on err, never treat a lookup error as "not found". (2026-07-15, 4th recurrence 2026-07-31; Swift absent-vs-undecodable variant under "Swift / Desktop conventions")

## Swift / Desktop conventions

Promoted 2026-08-04 from recurring `review-lessons.md` findings (source dates cited per rule;
the matching lesson entries are marked `[promoted]`). These bind authors as well as reviewers —
read this section before writing or reviewing anything under `WatchtowerDesktop/`. Dimension
tags in brackets.

### Lifecycle & state

- State for an async operation that must survive navigation lives in `AppState` or an app-wide center (`MeetingRecorderCenter`, `TranscriptNotesCenter`), never in a view-local ViewModel; the test must exercise start → navigate away → return. (memory) [1/6]
- A ViewModel backing an always-visible surface (sidebar badge, indicator) must be constructed on EVERY path that reveals that surface — e.g. both `!needsOnboarding` and `completeOnboarding()`. (2026-06-16) [6]
- When a view gains the ability to mutate data that a lazily-created sibling ViewModel snapshotted at init, every mutation site must invalidate or recreate that VM — newly-mutable state plus a `let`-snapshot consumer is the auto-flag. (2026-07-13 CX-1, recurred 2026-07-31) [6]
- Any new view in the recording file-family that loads recordings/recaps on appear must also reload on `meetingRecorderCenter.phase → .idle`; conversely, a change to the `phase` projection must prove `.idle` stays reachable from every terminal state. (2026-07-31, 2026-08-03) [6/8]
- An automatically-invoked action riding a user gesture (e.g. auto-record on Join) must inherit every capability/availability gate its manual twin enforces; a `.disabled(...)` condition on the manual control with no matching guard on the automatic path is the tell. (2026-07-31 meet-join) [6/9]

### Go ↔ Swift dual-path contracts

- A Go-side write guard, status/ack cascade, or collision guard on a table also written by a Swift `*Queries` twin must land with its mirror in the same change (or document divergent semantics and ship the collision test); the existing twin guard is the auto-flag. (2026-07-04 R2-F13, 2026-07-13 F1) [8]
- Wire shape: a nil Go slice marshals to JSON `null` and a non-optional Swift `[T]` then throws on decode; initialise slices to `[]T{}` (or omitempty + Swift optional/default) and add a test asserting the empty-state wire shape. (2026-06-16, recurred verbatim 2026-07-04) [8/9]
- A string datetime column read by both Go and Swift pins an explicit timezone in BOTH formatters; a sibling formatter that sets UTC while the used one doesn't is the tell. (2026-07-04) [6/8]
- Envelope symmetry: each NEW best-effort payload in a CLI command gets its own `*_ok`/`*_error` envelope fields (the `recap_ok` precedent) AND a Swift decoder field consuming them, in the same change; a degradation warning must survive the caller's exit-0 path — since 2026-09-13 `ProcessCLIRunner` logs exit-0 stderr (`CLILog.warning`) instead of discarding it, but a log line is a trace for the developer, not a surface for the owner: the envelope fields are still what the UI must read. (2026-07-31 ×3) [8/9]
- A Swift ViewModel that hardcodes a CLI flag (e.g. `--app-return`) requires verifying the flag is registered on EVERY cobra subcommand that reaches that flow — mechanically greppable; cobra rejects unknown flags before RunE runs. (2026-08-03) [6]

### Error handling

- Desktop mark-read/ack must not clear UI state before the DB write succeeds: do/catch and clear only on success (the DigestViewModel pattern), never `try?` plus an unconditional clear. (2026-06-16) [9]
- A ViewModel read-modify-write of a whole JSON column must reload the row immediately before writing (the TargetChatViewModel pattern). (2026-07-04) [9]
- A scan/validation site where "file missing" is a meaningful contract state must treat "file present but undecodable" as a THIRD state, never fold it into the missing branch; a `compactMap` over two chained `try?` where only one of them means "absent" is the tell. (2026-08-03, 5th recurrence of the absent-vs-error class) [9]

### Design kit

- New Desktop UI is built from `Sources/DesignKit/` per [docs/design/desktop-style-guide.md](../design/desktop-style-guide.md). The reviewer checks layout as well as lint: detail in a panel, not a pop-up or sheet (sheets only for short blocking flows); one prominent action per screen; no dividers between rows; empty, loading and error states present; and the PR carries the `make desktop-shots` PNGs. A new token goes into `DesignKit/` in the same PR, never an inline number. (2026-10-19, #719) [6]

### The assistant & chat contracts

Owner decision 2026-08-19 (supersedes the two-persona split of 2026-08-18): the app has ONE AI
persona — **the assistant** — and that is the only word UI strings, prompts, and
the user guide (`docs/guide/`) may use for it ("secretary" survives only in stable identifiers:
`workspace.secretary_profile`, the `secretary-inbox` feature id, historical type names). What
used to be encoded as two personas is now encoded as per-surface capability contracts, and those
contracts did NOT move:

- **Draft-only surfaces** (the Setup assistant and other memory surfaces; since the chat
  workbench parity spec, 2026-12-03 D2, the meeting, track, idea, "Not clear?", spec review
  thread, reviewer and code question chats are action surfaces on `main`, AGENT-04 — a folder turn
  of theirs on a provider without the chat gate, codex, stays tool-free): the assistant
  discusses and drafts but never acts on the world. The only writes are learning side-effects
  (belief evidence, learned rules), never actions.
- **Action surfaces** (target/task chat, setup panels): the assistant acts on local state, but
  ONLY through the proposal→Approve gate — nothing is written until the owner approves
  (execute-mode directives ride the same single-writer executor, per TGT-BRIEF-03), or through
  the tool registry's proposal path (`agent_actions`, AGENT-01..05) — both land behind Approve;
  a draft-only surface must never receive `toolMode` (AGENT-04).

Rules: a new chat surface must consciously pick ONE of the two capability contracts — never
inherit one by copying a sibling VM. A change that gives a draft-only surface any action
capability must route it through the proposal/approval mechanism, not grant direct writes —
flag it for owner review. A draft-only surface that mutates data, or new UI text calling the
assistant a "secretary", is the tell. [5/6]

### Scrolling

- A chat over a lazy stack uses `BottomUpScroll` from ChatUI: items listed newest first, each with `.bottomUpItem()`,
  the newest end reached with `scrollTo(endID, anchor: .top)`. With rows in reading order the bottom is a sum of
  guessed heights, and a jump there can show an empty chat until the reader scrolls up. A row that grows
  while it is on screen makes the stack guess every old row again, so `ChatFeedView` keeps its newest rows outside the
  stack (`NewestRows`); a row moves between the two only off screen, since the move builds it anew
  (aside from a catch-up of 24 rows at once, and the newest row, which comes out again once in view). On the iPhone a
  bubble of a message has a name (`bottomUpItem(name:)`): the place of a named item is held first. (#3251)
- Any other scroll view that opens at its bottom (an eager stack) uses `.bottomAnchoredScroll()` from ChatUI, never
  `.defaultScrollAnchor(.bottom)`: the plain anchor's initial-offset role stays live after the open and makes each
  scroll step of a lazy stack about four times dearer (`ChatFeedScrollCostTests`). A `ForEach` in a lazy stack yields
  one view per element: an element that yields a varying number of views (an `if` beside the row) makes the stack
  build rows off screen on every step. (#2997) [4]
- The content of a `.bottomAnchoredScroll()` carries `.bottomAlignedInScroll()`, outermost, so a short chat sits at the
  bottom. Never a scroll anchor with the `.alignment` role over a lazy stack: on macOS 26 it can lay the content out
  again and again for seconds with the main thread blocked (`ShortChatLayoutTests`). (#3234)

### Tests

- Every new `@Observable` ViewModel/center ships with its own test suite in the same change — the recurring failure shape is bimodal coverage: a thorough library-layer suite beside a zero-test VM or CLI entry point, where green-overall masks the untested core. (weak-dimension 7 in ≥5 consecutive lesson entries) [7]
- A test never puts a window on screen: no `orderFront`/`makeKeyAndOrderFront` on a test's `NSWindow`. A hosted view lays out and runs `onChange`/`onAppear` in a window that is never ordered in (`layoutSubtreeIfNeeded` plus a run-loop spin, as `ViewRenderProbe` does); an ordered-in window flashes over the owner's screen on every `make test-swift`, which agents run all day. (2026-10-16, two tests flashing empty windows) [7]

## Review process

Checks on the review loop itself, promoted from `review-lessons.md` process findings.

- Before starting or continuing a convergence loop on a PR, check `gh pr view <N> --json state,mergedAt` (or diff the branch tip against `origin/<branch>` and `origin/main`): if the PR is already merged, the loop is reviewing a POST-MERGE fix candidate, not a pre-merge gate, and the final report must say so explicitly (push + new PR), never a plain "approve". (2026-08-04, PR #58)
- A round-N review must diff round-(N-1)'s ADDED tests for assertions that encode the residual defect as intent (a test that REQUIRES the buggy behavior to pass); otherwise the next fixer patches the test toward the bug. Rewrites that make assertions strictly stronger need no owner sign-off. (2026-08-04, recurred twice in one arc)
- A "this is a regression vs main" claim — and equally a "that was never a regression" retraction — must be reproduced by running main's actual function on the same input before severity is assigned or a lesson is relabeled; an unreproduced retraction is a claim like any other. (2026-08-04)
- When a fix adds a comment/doc asserting an invariant, verify every gate variable that invariant READS against the fix, not just the reported code path; eagerly clearing a mutual-exclusion flag while deferring only its wake-up is the recurring shape. (2026-08-04)

🤖 Generated with [Claude Code](https://claude.com/claude-code)
