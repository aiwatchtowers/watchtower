# Spec review — Behavior Inventory

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/specreview/`, `internal/db/spec_reviews.go`,
> `internal/daemon/spec_review_sweep.go`, `cmd/workbench_spec_review*.go`, or the spec
> review parts of `internal/tools/workbench_asks.go`, read this file first. Any proposed
> change that would break a guard test or remove a contract must be raised as a
> question before touching code.

**Module:** `internal/specreview/` (`loop.go`, `chain.go`, `drift.go`, `owner_items.go`) + `internal/db/spec_reviews.go` + `internal/daemon/spec_review_sweep.go` + `cmd/workbench_spec_review.go` + `cmd/workbench_spec_review_launch.go` + `internal/tools/workbench_asks.go` (`doc_type`, launcher)
**Last full audit:** 2026-10-25 (created)
**Owner approval:** spec `docs/superpowers/specs/2026-10-25-spec-review-design.md`; Watchman's twin verdict, spec `docs/superpowers/specs/2026-11-16-watchman-design.md` §13 (ask #1373); author loop spec `docs/superpowers/specs/2026-10-26-spec-review-author-loop-design.md` (asks #647, #649, #650, #653, #658); open-ended loop spec `docs/superpowers/specs/2026-11-08-spec-review-discuss-design.md` (SPECREVIEW-04/-05 amendments, ask #593); feature note `docs/features/spec-review.md`.

---

## SPECREVIEW-01 — the reviewer never writes the folder, and writes only its own `spec_reviews` row

**Status:** Enforced (Go).

**Observable:** A reviewer run (`workbench spec-review run`, `specreview.Run`) reads
the ask, the conversation and the workbench folder, and stores its result in the ask's
`spec_reviews` row (claim, finish or fail). Every other table keeps its rows, the
folder keeps every entry's mtime and size, on success and on failure alike.

**Why locked:** The reviewer is an agent that reads an unreviewed document and the
folder; a write outside its row would let a spec steer the owner's data.

**Test guards:**
- `internal/specreview/run_test.go::TestSpecReview01_RunWritesOnlyItsRow` (every table but `spec_reviews` diffed before and after a done run and a failed run; the folder's mtimes and sizes)

**Note (2026-11-06, asks #507, #514, #522):** the codex reviewer is capped at
`specreview.MaxTurns` (40) model turns like the claude one (`--max-turns`): it
counts the model responses of its run's rollout, so the run is not
`--ephemeral` but runs in a private temp `CODEX_HOME` (`specReviewCodexHome`:
the owner's `auth.json` and `config.toml` linked, never copied) that is
removed after the run, rollout included — nothing reaches the owner's codex
history. An owner signed in without an `auth.json` (codex's keyring store,
tied to the home) keeps the reviewer in their own home, `--ephemeral` as
before, its cap counted by the stream rule. The response past the cap ends
the review with a `budget` failure.
Guards: `cmd/workbench_spec_review_test.go` —
`TestSpecReview_CodexReviewerHasTheTurnCap`,
`TestCodexSpecReview_StopsAtMaxTurnsFromRollout`,
`TestCodexSpecReview_KeyringSignInKeepsTheOwnersHome`.

**Note (2026-12-26, board #3712):** a provider with folder tools
(`read_folder: folder_tools`: OpenCode, GitHub Copilot, and Antigravity
since 2026-12-27) reviews through its
module's `NewAgentClient` (`specReviewModuleClient`) with `ReadFolder` set to
the review's folder, `NoMCP`, and the same cap of `specreview.MaxTurns` (40)
model turns. Its one MCP server is `watchtower mcp --read-folder <folder>
--folder-only`: three tools that read the folder (LLMTRANSPORT-02), with no
database and no config behind them. The CLI's own file and shell tools are
closed. A run whose tools never started, or with no tool server alive at its end, is
`failed`, never a result (a server that died and was started again passes); a cancelled run leaves no process. The organization's policy is
asked before any client is built (POLICY-03).
Guards: `cmd/workbench_spec_review_test.go::TestSpecReview01_FolderToolsRunWritesOnlyItsRow`,
`cmd/workbench_spec_review_test.go::TestSpecReviewModuleClient`,
`cmd/workbench_spec_review_test.go::TestSpecReview_FolderToolsReviewerReadsUnderTheTurnCap`,
`cmd/workbench_spec_review_test.go::TestSpecReview_FolderToolsCancelledLeavesNoProcess`,
`cmd/workbench_spec_review_test.go::TestSpecReview_ToolsStoppedMarksFailed`.

**Locked since:** 2026-10-25

---

## SPECREVIEW-02 — `ask_owner` files the ask whatever the reviewer does

**Status:** Enforced (Go).

**Observable:** A review ask is filed and returned even when the reviewer cannot be
launched, the surface has no launcher, or the
`spec_reviews` queue write fails (it runs after the ask's own transaction has
committed). The review row is then `skipped` with the reason ("launch failed: …",
"no reviewer on this surface", "could not queue: …"; a queue
failure may leave no row, and the reason is then only in `spec_review`); the ask
itself is never failed or delayed by it.

**Why locked:** The ask is the owner's channel; a broken background reviewer must
not cost the owner the question.

**Test guards:**
- `internal/tools/workbench_asks_spec_review_test.go::TestSpecReview02_AskOwnerLaunchFailureStillFiles`
- `internal/tools/workbench_asks_spec_review_test.go::TestSpecReview02_AskOwnerQueueFailureStillFiles` (an injected `spec_reviews` insert failure)

**Locked since:** 2026-10-25

---

## SPECREVIEW-03 — no stored quote is absent from its source, and "the owner's words" are the owner's

**Status:** Enforced (Go).

**Observable:** `specreview.Parse` keeps an item only when each quote it cites is a
(whitespace-normalised) substring of the conversation or the document it names; an item
with an invented quote is dropped and counted in `dropped`. A quote shorter than 8 runes or
longer than 1000 is rejected, never clipped, so every stored quote is a real substring.
Every stored `source` carries the `speaker` Parse found (`owner` | `agent`, never the
model's): `owner` only when the quote lies in the owner's own words of that ref — an
owner line of the conversation, the owner's answer texts — the chosen option labels and
free answers — / notes / comment bodies of an ask (in the asks block or as a conversation
ask-answer entry; never the ask's questions or check items), an owner comment. The
target, the Decisions section and the spec are `agent` (author side). `idea.owner_source`
must be `owner`; an agreement citing the conversation, an ask or a comment must be
`owner`, while `decisions`, `spec` and `target` sources stay allowed as `agent`.

**Why locked:** The owner reads the findings as evidence; one invented quote makes
all of them unreliable.

**Test guards:**
- `internal/specreview/specreview_test.go::TestSpecReview03_ParseDropsInventedQuotes`
- `internal/specreview/specreview_test.go::TestSpecReview03_IdeaNeedsOwnerWords` (an idea quoting an agent line or the target is dropped)
- `internal/specreview/specreview_test.go::TestSpecReview03_AgreementSpeakers` (agent conversation line, an ask's question and an agent comment dropped; speakers recorded)

**Locked since:** 2026-10-25

---

## SPECREVIEW-04 — a hidden review ask always becomes visible

**Status:** Enforced (Go).

**Observable:** A spec or plan review ask in the author loop (`spec_reviews.loop = 'author'`) is hidden from the owner only while the loop runs. Every exit ends in `loop = 'owner'` with its `loop_end`: the normal end (`settled`: nothing left for the author), a loop that stopped making progress (`stalled`, since 2026-11-08: from round 2 under the open-ended rules, a round that confirmed none of the author's explicit `fixed` replies while items are still open), the round fuse (`cap`: 8 rounds for a loop started under the open-ended rules, `loop_rules = 2`; 3 for a loop started before 2026-11-08, `loop_rules = 0`, which keeps its rules to the end), a reviewer that failed, was skipped or could not start (`reviewer_failed`, also from `ask_owner` when the queue or launch is skipped), an ask that lost its session or whose findings could not be delivered (`session_gone`), an author silent for `AuthorTimeout` (30 min from `finished_at`, `timeout`) and the owner's **Show Now** (`owner`; on a first round the reviewer has not finished, the row leaves the loop as a plain review, `loop = ''` with `loop_end = 'owner'`, so the findings land on the findings screen). The daemon's `sweepSpecLoops` owns the time-based and dead-reviewer exits and does not depend on the launcher or on the Desktop being open; the owner never gets more than one ask per loop. Since 2026-11-08 a loop can follow the owner's answer: when the owner answers a review with **Request changes**, the author's re-round starts a new hidden loop (round 1, its own fuse), which ends by the same exits in one new ask.

**Why locked:** A loop stuck on a dead session, a failed reviewer or a silent author would hide the owner's ask for good.

**Test guards:**
- `internal/daemon/spec_review_sweep_test.go::TestSpecReviewSweep_LoopTimeoutReveals`
- `internal/daemon/spec_review_sweep_test.go::TestSpecReviewSweep_LoopSessionGoneReveals`
- `internal/daemon/spec_review_sweep_test.go::TestSpecReviewSweep_DeadReviewerRevealsLoop`
- `internal/daemon/spec_review_sweep_test.go::TestSpecReviewSweep_FailedOrSkippedLoopReveals`
- `internal/tools/workbench_spec_review_loop_test.go::TestAskOwner_LoopSkipReveals`
- `internal/specreview/run_test.go::TestRun_LoopFailureReveals`
- `internal/specreview/loop_test.go::TestNextRound_CapMovesOpenToUnsettled`
- `internal/specreview/loop_test.go::TestNextRound_FuseAt8` (2026-11-08)
- `internal/specreview/loop_test.go::TestNextRound_NoFixHeldStalls` (2026-11-08)
- `internal/specreview/loop_test.go::TestNextRound_LegacyRulesCapAt3` (2026-11-08)

**Locked since:** 2026-10-26

---

## SPECREVIEW-05 — nothing the author changed in the loop is hidden from the owner

**Status:** Enforced (Go).

**Observable:** Every finding the author answered `fixed` in any round ends in the final ask, either in the `ledger` (the reviewer judged it resolved, with its round and note) or in `open_items` (a dispute or "not settled"). `NextRound` drops no `fixed` reply, and an early `Reveal` keeps each such item: a done row shows its own `open_items`, a failed row the previous round's, and an unchecked fix says so instead of "the author did not answer". Since 2026-11-08 (open-ended rules): only a `fixed` reply the author gave explicitly and the reviewer resolved keeps the loop going — a missing reply still counts as `fixed` for the ledger but never as progress; a stalled loop keeps every open item as unsettled in the ledger (a `disagree` keeps its reason). Nothing closed comes back: a finding resolved after `fixed`, one the owner marked Skip / Checked / Author is right (`ok`) or Not useful anywhere along the review chain is on the closed list, which the reviewer is told and `Parse` enforces (same key, or same kind and where-quote). A new loop after the owner's **Request changes** opens round 1 with the owner's items — every comment of the answer and every finding the owner added from a thread, a key the owner closed never seeded — and settles them like any open item, so whether each was fixed reaches the owner; an answer stored before 2026-11-08 has no `item_key` on its comments, so those seed as `oc:` owner comments with the owner's words. Since 2026-11-18 every findings comment of a review answer carries its `item_key` whoever answers — the Mac (`SpecReviewAnswer.build`), the phone through the Go hub, and Watchman, the owner's twin, on a session handed to it — because all three build the answer with one Go builder (`specreview.BuildAnswer`, its marks by `specreview.AnswerMarks`, written in the answer's own transaction) pinned against the Desktop by a shared fixture; before that the phone's answers dropped it. The twin's verdict waits while the review is queued or running or its author loop is open, and an answer that loses to a reopened loop is released, so a twin verdict never closes a loop the author is still in.

**Why locked:** The author could otherwise rewrite what the owner agreed without the owner seeing it.

**Test guards:**
- `internal/specreview/loop_test.go::TestNextRound_*` (resolved and disputed settle, a disputed-after-fixed item stays open, a missing verdict stays open, a missing reply is `fixed`, new findings skip known keys, settled when nothing is open)
- `internal/specreview/run_test.go::TestReveal_DoneRowUsesItsOpenItems`
- `internal/specreview/run_test.go::TestReveal_FailedRowUsesPrevious`
- `internal/specreview/run_test.go::TestRun_SeededRound1VerdictsOwnerItems` (2026-11-08)
- `internal/specreview/run_test.go::TestReveal_SeededRoundFailedShowsOwnerItems` (2026-11-08)

- Twin and phone answers (2026-11-18, Watchman phase 2 Task 11, ask #1373): `internal/specreview/answer_test.go::TestBuildAnswer_FixtureCases`, `internal/specreview/answer_test.go::TestAnswerMarks_CommentsMatchBuildAnswer`, `WatchtowerDesktop/Tests/Core/SpecReviewAnswerFixtureTests.swift` (the Desktop builds the same fixture); supporting: `internal/watchmanact/twin_review_test.go` (`TestTwin_ReviewDocWritesVerdictAndMarksInOneTx`, `TestTwin_ReviewDocWaitsForAuthorLoop`, `TestTwin_ReviewDocLoopReopenedReleases`)

**Locked since:** 2026-10-26

---

## Changelog

- 2026-10-25 (spec review Plan 1): file created with SPECREVIEW-01, 02, 03.
- 2026-11-06 (LLM transport independence, Task G2, **owner approved in asks #507, #514 and #522**): SPECREVIEW-01 gains a note — the codex reviewer is capped at `specreview.MaxTurns` model turns counted from its own rollout, in a private `CODEX_HOME` removed after the run. Additive, no guard changed. Guards added: `TestSpecReview_CodexReviewerHasTheTurnCap`, `TestCodexSpecReview_StopsAtMaxTurnsFromRollout`, `TestCodexSpecReview_KeyringSignInKeepsTheOwnersHome`.
- 2026-10-25 (Plan 1 final review fixes): SPECREVIEW-02 covers a failed queue write (queued after the ask's commit); SPECREVIEW-03 checks the speaker of the owner's words and stores `speaker` on every source.
- 2026-10-25 (PR #473 review fixes): wording only, no guard changed — SPECREVIEW-03's Observable names the chosen option labels among the owner's answer texts (as `ownerAnswerWords` always did). A plan's review header carries no `decisions_section`; a spec's Decisions section is a `## ` heading starting with "Decisions" (`isDecisionsHeading`, Swift `SpecReviewDecisions`); an empty idea is left out of the result (`idea` omitted).
- 2026-10-26 (spec review author loop, board #1121, **owner approved in asks #653 and #658**): **SPECREVIEW-04** and **-05** added; SPECREVIEW-01..03 unchanged (delivery of findings is the Desktop's, not the reviewer's). Migration 00160 (`spec_reviews` `loop`, `round`, `replies`, `open_items`, `ledger`, `loop_end`), `get_spec_review` (DEV-06 nineteen tools), `review_replies` on `ask_owner`, prompt `review.spec` v2, pack v18. The old "the owner is the filter" rule of the 2026-10-25 spec is replaced for spec and plan asks in a loop (owner decision D2, ask #649).
- 2026-10-26 (author loop final review fixes): SPECREVIEW-04 gains the guard `TestSpecReviewSweep_FailedOrSkippedLoopReveals` — the sweep reveals a loop row left `failed`/`skipped` when the immediate reveal did not land. No guard weakened.
- 2026-10-26 (owner): wording only, no guard changed — the automatic start no longer skips on the Claude plan's limits, so SPECREVIEW-02's Observable drops "plan near limit" from its examples.
- 2026-10-26 (agent coach, board #1120): additive, no guard changed. `spec_review_marks.state` gains `not_useful` (migration 00162; Swift `SpecReviewMarkState.notUseful`, never sent to the author by `SpecReviewAnswer`; an older reader skips it), so `workbench spec-review show --json` `marks[].state` may be `ok`, `comment`, `viewed` or `not_useful`; `spec_reviews.findings` (`-1` = not counted) is written by `FinishSpecReview` with the count of findings in `result`, at the first finish only. Rows are never rewritten by the coach.
- 2026-10-27 (owner, in session: "фиксани" after the plan loop of ask #683): additive, no guard changed. SPECREVIEW-04 gains the exit `owner` — **Show Now** in the stack's Reviewer and author rows (`workbench spec-review reveal --reason owner`); on a first round still queued or running the row becomes a plain review (`LeaveSpecLoop`), the one exit not ending in `loop = 'owner'`. `ask_owner` refuses a plan review while a spec review ask of the same session is open.
- 2026-11-08 (open-ended loop, Discuss and the summary, board #1036, spec `docs/superpowers/specs/2026-11-08-spec-review-discuss-design.md`, **owner approved in ask #593**): **SPECREVIEW-04 amended** — the cap of 3 becomes a fuse of 8 (`cap`; loops started before, `loop_rules = 0`, keep 3), the new end `stalled`, and a loop can follow the owner's **Request changes** (one ask per loop still); **SPECREVIEW-05 amended** — the explicit-`fixed` continue rule, the closed list along the review chain, the owner's items seeded into a new loop (legacy `changes` answers seed as `oc:` items). Migrations 00177 (`loop_rules`) and 00178 (`spec_review_questions`, `spec_review_thread_findings`, Go the only writer), prompt `review.spec` v4, `answer_review_question` (DEV-06 twenty-one tools), pack v20. Guards added: `TestNextRound_FuseAt8`, `TestNextRound_NoFixHeldStalls`, `TestNextRound_LegacyRulesCapAt3`, `TestRun_SeededRound1VerdictsOwnerItems`, `TestReveal_SeededRoundFailedShowsOwnerItems`; `NextRound` gained a `rules` argument: `TestNextRound_CapMovesOpenToUnsettled` now calls it with the legacy rules (`LegacyMaxLoopRounds`, `loop_rules = 0`) and keeps every assertion ("Not settled in 3 rounds"); the other existing `TestNextRound_*` guards only pass `0` (legacy rules), assertions unchanged. SPECREVIEW-01 (the reviewer still writes only its row; thread rows and questions are written by the CLI and the tool, never by the reviewer) and -03 (every stored quote, theses and thread findings included, is a real substring) unchanged. No guard weakened.
- 2026-11-18 (Watchman phase 2 Task 11/12, **contracts approved by the owner in ask #1373**, SPECREVIEW-0x): additive, no guard relaxed. SPECREVIEW-05's Observable gains the `item_key` line — the phone's answer comments now carry `item_key` like the Desktop's (one Go builder, `specreview.BuildAnswer`/`AnswerMarks`, pinned by the shared fixture `internal/specreview/testdata/answer_marks.json`), and Watchman's verdict on a spec or plan review of a session handed to it is written through the same builder with its marks in the answer's transaction; guards added. SPECREVIEW-01..04 unchanged.
- 2026-12-27 (Antigravity reads folders, #3033): the folder tools guards of SPECREVIEW-01 that go over every provider with folder tools run for it too. No guard changed.
- 2026-12-26 (folder tools for OpenCode and Copilot, board #3712): SPECREVIEW-01 gains a note and guards — a provider with folder tools reviews through `NewAgentClient` with `NoMCP`, `ReadFolder` and the cap of 40 model turns; its only server is the folder tools, without a database. Additive, no guard changed.
- 2026-12-27 (OpenCode's live turns passed, board #3712): its row is `read_folder: folder_tools` again, and the folder tools guards of SPECREVIEW-01 run on a scripted OpenCode and a scripted Copilot, with every assertion they had. No guard relaxed.
