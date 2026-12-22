# Diff reviewer — Behavior Inventory

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.
>
> AI assistant: when working in `internal/reviewdiff/`, `internal/reviewai/`, `internal/reviewmap/`,
> `internal/db/review_rounds.go`, `internal/db/review_agent.go`,
> `cmd/workbench_review*.go`, `internal/tools/workbench_review*.go`,
> `WatchtowerDesktop/Sources/WatchtowerCore/Services/Review/`,
> `WatchtowerDesktop/Sources/ViewModels/ReviewChangesModel.swift`, or the review parts
> of `internal/gitbin/run.go` and `cmd/workbench_brief.go`, read this file first.
> Any proposed change that would break a guard test or remove a contract must be
> raised as a question before touching code.

**Module:** `internal/reviewdiff/` + `internal/reviewai/` + `internal/reviewmap/` + `internal/db/review_rounds.go` + `internal/db/review_agent.go` + `internal/db/migrations/{00121,00124,00128,00179}_*.sql` + `cmd/workbench_review.go` + `cmd/workbench_review_context.go` + `cmd/workbench_review_{revert,overview,lessons,map}.go` + `internal/tools/workbench_review{,_annotate,_reply}.go` + `internal/gitbin/run.go` + `WatchtowerDesktop/Sources/WatchtowerCore/{Models/ReviewModels.swift,Database/Queries/ReviewQueries.swift,Services/Review/}` + `WatchtowerDesktop/Sources/ViewModels/ReviewChangesModel.swift`
**Last full audit:** 2026-10-16 (created; Plan 3 amendments the same day)
**Owner approval:** spec review ask #179 (2026-10-16), board #328; spec `docs/superpowers/specs/2026-10-16-workbench-diff-reviewer-design.md` §13; Plan 3 amendments (REVIEW-01/03 amended, REVIEW-02 new, REVIEW-05 strengthened) ask #214; Watchman's twin round and Approve (REVIEW-04), spec `docs/superpowers/specs/2026-11-16-watchman-design.md` §13, ask #1373.

---

## REVIEW-01 — the reviewer never writes a ref or the owner's index, and writes a work-tree file only on the owner's Undo or Accept

**Status:** Enforced (Go). Amended 2026-10-16 (Plan 3, ask #214): Undo and
Accept are the two owner-pressed writes. Amended 2026-11-08 (big-branch review,
board #1025, ask #591): the overview's chapter parts and the round's `head_sha`
are database rows; `review map` writes nothing.

**Observable:** Opening, refreshing or diffing a review (`workbench review
start|diff|file|send|context`) only reads the folder. The snapshot of the work
tree (tracked and untracked files, not ignored ones) is built through a private
temporary index (`GIT_INDEX_FILE` in a fresh temp directory, removed
afterwards): seeded from a copy of the owner's index (read, never written —
copied into the temp directory; `read-tree HEAD` instead for a split index or a
failed copy), then `add -A`, `write-tree`; both seeds give the same tree. The
repo's split-index config is overridden for the temp index (`core.splitIndex=false` through
`GIT_CONFIG_*` env), so no `sharedindex.*` file appears in the owner's `$GIT_DIR`. The
only things written are git objects; no ref is created or moved, the owner's
`.git/index` keeps its bytes, and no work-tree file changes. The diff and the file sides are read
from tree objects (`diff-tree`, `cat-file`), never from the work tree. A folder
that is not a repository answers an envelope, writes nothing. The AI overview
(`review overview`) and Find repeats (`review lessons propose`) write only
database rows (`review_overviews`, `review_overview_parts` — one row per
described chapter —, `review_lessons`), never a file in the folder (the
overview's one-run lock lives under the workspace's `locks/`). `start` and
Refresh store the folder's HEAD commit on the round (`review_rounds.head_sha`,
read with `rev-parse`); the big-branch map (`review map`) writes nothing at all.

The two exceptions, both pressed by the owner in the Desktop:
- **Undo** (`workbench review revert-hunk`, `reviewdiff.Repo.RevertHunk`)
  writes one work-tree file — the file of the one hunk taken back — with
  `git apply -R` run from the repository top (`git rev-parse
  --show-toplevel`), never with `--index` or `--cached`: the owner's index and
  every ref stay as they were. A path whose parent directory is a symlink is
  refused ("undo is not available for a symlink file"), so the apply cannot
  write or unlink outside the repository; renamed, binary, symlink, submodule,
  too-large and truncated files are refused too. REVIEW-02 holds its
  preconditions. The undone hunk is recorded in `review_reverts` (one row per
  `(round_id, hunk_id)`; a second Undo of it is refused).
- **Accept** (`workbench review lessons accept`, `reviewdiff.AppendLessonRule`,
  its only writer) writes `.watchtower/review.md` in the **workbench folder**
  (`projects.folder_path`): `- <rule>` under the lens's `## <name>` heading
  (created when missing, the file too). `.watchtower` must be a real directory
  (lstat; created when absent) and an existing `review.md` a regular file read
  under the Plan 2 lens-file rules (no symlink, `O_NOFOLLOW|O_NONBLOCK`, fstat
  re-check, at most 65,536 bytes); a result over 64 KB is refused; a rule
  already in the lens writes nothing. When `review.md` is absent it is created
  with `O_EXCL|O_NOFOLLOW`; otherwise the new text goes to a temp file in
  `.watchtower` renamed over it. A refusal writes nothing and the
  lesson stays `proposed`.

Both commands refuse to run under an AI agent's environment marker
(`refuseUnderAgent`, the AGENT-07 marker set) and, without one, run only after
the owner's Confirm in the running Desktop (`confirmWithOwner`, board #568; the
Desktop's own press is confirmed at once, the window shows the hunk or the
lesson text), so "owner-pressed" holds: an agent in the session cannot undo a
hunk or write a house rule through the CLI.

**Why locked:** The reviewer runs over the owner's live work while an agent may
be editing it. A staged file, a moved ref or a rewritten file under the owner's
hands is a loss they cannot see coming; a temporary index and loose objects
(collected by git's own gc) cost nothing visible. Undo and Accept are writes the
owner asked for, one file each; an agent able to run them would turn the
reviewer into an unreviewed write path.

**Test guards:**
- `internal/reviewdiff/snapshot_test.go::TestReview01_SnapshotWritesNoRefNoIndex` (untracked files are in the tree; the index bytes and every ref are unchanged)
- `internal/reviewdiff/snapshot_test.go::TestReview01_SnapshotWritesNoSharedIndex` (`core.splitIndex=true`, and an already split owner index with `sharedIndexExpire`: the files in `.git` outside `objects/` and the index bytes are unchanged)
- `internal/reviewdiff/revert_test.go::TestReview01_UndoWritesOnlyTheHunksFile` (only the hunk's file changes; the index bytes and every ref are unchanged)
- `internal/reviewdiff/lessonfile_test.go::TestReview01_LessonAcceptWritesOnlyReviewMD` (only `.watchtower/review.md` changes)
- `cmd/workbench_review_revert_test.go::TestWorkbenchReviewRevertHunk_RefusedUnderAgentMarkers`, `cmd/workbench_review_lessons_test.go::TestWorkbenchReviewLessons_AcceptRefusedUnderAgentMarkers` (per marker: refused, the file and the rows unchanged)
- supporting: `TestSnapshot_NoCommitYet`, `TestSnapshot_OwnerIndexSeedMatchesReadTree` (both seeds, the owner's index bytes unchanged, split index falls back), `TestSnapshot_DoneContextIsAnError`, `TestTreeExists`, `TestBase_MergeBaseWithDefaultBranch` (`internal/reviewdiff`); `internal/gitbin/run_test.go::TestExecEnv_KeepsCallerIndexDropsInherited`; Undo: `TestRevertHunk_RefusesASymlinkedParent`, `TestRevertHunk_FromASubfolderWorksAtTheTop`, `TestRevertHunk_RefusesUnsupported`, `TestRevertHunk_ModifiedKeepsTheOtherHunk`, `TestRevertHunk_AddedFileIsRemoved`, `TestRevertHunk_DeletedFileIsRestored`, `TestRevertHunk_NoNewlineAtEOF`, `TestRevertHunk_OddPathRoundTrips` (`internal/reviewdiff`), `TestWorkbenchReviewRevertHunk_RecordsOnce`, `TestWorkbenchReviewRevertHunk_SinceView` (`cmd`); Accept: `TestAppendLessonRule_RefusesUnsafe` (symlinked `.watchtower`, symlinked or FIFO `review.md`, a result over 64 KB), `TestAppendLessonRule_InsertsUnderTheHeading` (`internal/reviewdiff`), `TestWorkbenchReviewLessons_AcceptWritesAndDecides`, `TestWorkbenchReviewLessons_DecideOnlyProposed` (`cmd`)

**Locked since:** 2026-10-16

---

## REVIEW-02 — Undo applies only to the file the owner reviewed, in an open round, while the agent is not working

**Status:** Enforced (Go and Desktop — a dual path). Added 2026-10-16 (Plan 3, ask #214).

**Observable:** `workbench review revert-hunk --round R --hunk H` takes a hunk
back only when every check passes, in this order, and otherwise writes nothing
— no file byte, no `review_reverts` row — and answers `ok: false` with the
reason:
- the round is open ("the round is not open");
- the round's session agent does not report `working`
  (`db.TerminalAgentWorking`: "the agent is working in this session — undo
  when it stops");
- the hunk was not undone in this round already ("this hunk was already
  undone in this round");
- the hunk is in the round's diff (all or since view; "hunk … is not in this
  round's diff") and its file is a supported kind (REVIEW-01);
- no parent directory of the file under the repository top is a symlink
  (REVIEW-01: "undo is not available for a symlink file");
- the work-tree file is still the round tree's blob (`git hash-object`; a
  deleted file is still absent; otherwise "the file changed since this round's
  snapshot — refresh first");
- `git apply --check -R` of the one-hunk patch passed ("this hunk no longer
  applies to the file").

The Desktop refuses before calling the CLI while the session's dot is
**working** or **Agents working** (`ReviewChangesModel.agentWorkingKinds`;
"The agent is working in this session — undo when it stops."), on a round that
is not open, and while another Undo or a Send runs; the diff page shows Undo
disabled with its reason. After an Undo the model reloads the reverts and
refreshes the round. Accepted window: the agent-state read and the blob check
precede the apply, so a write landing in between is bounded by `apply --check
-R` and apply's own context check to one hunk's lines.

**Why locked:** Undo is the reviewer's only write to the owner's code. A file
the agent changed since the snapshot, or is changing right now, would be
patched against content the owner never saw; a revert of a sent round would
land outside the review the agent will read.

**Test guards:**
- `internal/reviewdiff/revert_test.go::TestReview02_RefusedWhenFileChanged` (the file byte-identical afterwards)
- `internal/reviewdiff/revert_test.go::TestReview02_CheckFailureAppliesNothing`
- `cmd/workbench_review_revert_test.go::TestWorkbenchReviewRevertHunk_RefusedWhileAgentWorking` (no file change, no `review_reverts` row)
- `WatchtowerDesktop/Tests/ReviewChangesModelTests.swift::testUndoRefusedWhileAgentWorkingCallsNoCLI`
- supporting: `TestWorkbenchReviewRevertHunk_SentRoundRefused`, `TestWorkbenchReviewRevertHunk_RecordsOnce` (`cmd`); `ReviewChangesModelTests` (`testUndoRefusalShowsGoText`, `testUndoReloadsRevertsAndRefreshes`, `testUndoInTheSinceViewPassesSince`, `testUndoWhileTheCloseIsPendingCommitsNothing`); `WatchtowerDesktop/Tests/ReviewPresentationTests.swift::testUndoReasonByState`

**Locked since:** 2026-10-16

---

## REVIEW-03 — a review comment is never silently lost across rounds

**Status:** Enforced (Desktop)

**Observable:** When the owner opens the next round of a session, every comment
of the previous round that is not resolved goes with it: it is copied into the
new open round as `carried` (its `carried_from` pointing at the original, its
anchor moved to the new snapshot when the quoted lines moved —
`ReviewCommentAnchor`), or, when its quote is gone or its file is gone, kept as
`outdated` with its quote and body still showing; a comment already `outdated`
goes on as `outdated` with its quote. A design comment (no file)
never moves. Nothing is dropped: a comment leaves the owner's list only by the
owner resolving it (`resolve`, including deleting a carried one, which resolves
it so that reopening does not carry it again), or by the agent resolving it, in
which case it stays listed with **Reopen** (amended 2026-10-16, Plan 3, ask
#214). The agent resolves through `reply_review_comment` with `resolved: true`
(`db.ReplyReviewComment`): a `sent` (or already `resolved`) comment of a sent or
delivered round of the session's workbench gets `agent_reply`/`agent_reply_at`
and `resolved`, and in the same transaction its open `carried`/`outdated` copy
in the same session follows; `resolved: false` only stores the reply. Such a
comment is not carried into the next round, but the Desktop lists it under
**Resolved by the agent** with its reply (`ReviewQueries.agentResolved`: the
previous round and the open one, the open copy standing in for its source).
**Reopen** (`ReviewQueries.reopen`) puts it back into the open round — the open
copy back to `carried` (a copy-less draft to `draft`), or a new `carried` copy
of the resolved source; a comment of neither the open round nor the round it
follows changes nothing, and a round that is not open throws, rolling the
transaction back. Sent rows are immutable;
`outdated` rows are never sent. A sent round takes no new or edited comment
(the Desktop refuses it), and the next round is opened only by `open()` — the
path that carries: Refresh on a sent round opens the next one, and Go's
`start --refresh` with no open round answers `ok: false` and creates nothing. Old-side comments are refused in the "Since
round N" view, where the old side is not the base.

**Why locked:** The point of rounds is that a remark survives the agent's edit.
A comment that vanishes because the line moved teaches the owner not to trust
the tool, and they cannot notice an absence.

**Test guards:**
- `WatchtowerDesktop/Tests/Core/ReviewQueriesTests.swift::testReview03_CarryNeverDropsAComment` (moved copies, lost outdated, nothing disappears)
- `WatchtowerDesktop/Tests/ReviewChangesModelTests.swift::testSendThenRefreshOpensTheNextRoundAndCarries` (no comment into a sent round; Refresh after Send opens the next round, carrying comments and Viewed marks)
- `internal/tools/workbench_review_agent_test.go::TestReplyReviewComment_RepliesResolvesAndFollowsTheOpenCopy` (also in `internal/db/review_rounds_test.go` for the accessor)
- `WatchtowerDesktop/Tests/Core/ReviewQueriesTests.swift::testAgentResolvedListsOnlyAgentResolved`, `testReopenInsertsACarriedCopy`
- supporting (agent resolution): `TestReplyReviewComment_RefusesDraftsOpenRoundsAndOtherWorkbenches` (`internal/tools`, `internal/db`); `ReviewQueriesTests` (`testReopenRestoresTheOpenCopy`, `testReopenRefusedForAnUnrelatedRound`, `testReopenRefusedOnSentRound`); `ReviewChangesModelTests` (`testReopenAgentResolvedComment`, `testReopenOnASentRoundThrows`, `testReopenWhenTheRoundWasSentBehindTheModelThrowsRoundClosed`)
- supporting: `ReviewQueriesTests` (`testCarryKeepsOutdatedAndLeavesResolvedBehind`, `testReplaceMovesAndMarkOutdatedKeepsTheRow`, `testResolveClosesCarriedAndOutdatedOnly`, `testDraftLifecycleAndSentRowsAreImmutable`); `WatchtowerDesktop/Tests/Core/ReviewCommentAnchorTests.swift` (`testLostWhenQuoteGone`, `testLostWhenFileGone`, `testMovedWhenLinesShift`, `testDesignCommentNeverMoves`); `WatchtowerDesktop/Tests/ReviewChangesModelTests.swift` (`testNewRoundCarriesPreviousComments`, `testDeletingACarriedCommentResolvesItAndReopenDoesNotCarryAgain`, `testRefreshMovesAndOutdatesDrafts`, `testOldSideCommentIsRefusedInTheSinceView`); `cmd/workbench_review_test.go::TestWorkbenchReview_RefreshNeverCreatesARound`

**Locked since:** 2026-10-16

---

## REVIEW-04 — a round's delivery is stored before anything is typed, and the line goes only through PROJ-12's gates

**Status:** Enforced (Go and Desktop — a dual path)

**Observable:** Send is one guarded transaction first — `workbench review send`
(`db.SendReviewRound`): the open round becomes `sent` and its draft and carried
comments become `sent` together; a round that is not open, or belongs to
another workbench, writes nothing (`ok` false). A session has at most one open
round (unique index `review_rounds_one_open`). Only after that call returned
does the Desktop type anything: the fixed line `Review round #<id> sent (<n>
comment[s]) — read it with get_review <id> using the watchtower-workbench
skill.` (Swift `ReviewDeliveryLine`, Go `reviewdiff.DeliveryLine`, pinned by
`internal/reviewdiff/testdata/lines`) goes through `SessionLineDelivery` with
`LineKey.review`, under exactly PROJ-12's gates (hooks reported this run, no
permission prompt, no half-typed owner text, one delivery per session at a
time). The line holds an id and a count, never owner or agent text. A second
Send of the same round, or a Send that finds the round already sent, types
nothing (the latter shows "This round was already sent"). If the line is not delivered (the session is gone or held), the round
stays `sent` and the brief carries `Review round #N waiting (<n> comment[s]) →
get_review N`, rendered with the rules block and never cut.

Approve (#964) takes the same order. `workbench review approve --round R
[--resolve-open]` (`db.ApproveReviewRound`) is one guarded transaction first:
the open round becomes `status='sent', outcome='approved'` (Send sets
`outcome='changes'`), and with `--resolve-open` its `carried` and `outdated`
comments become `resolved` in the same transaction; it writes nothing (`sent`
false) when the round is not open, belongs to another workbench, has draft
comments, has open `carried`/`outdated` rows without `--resolve-open`, or has no
session. Only after that call returned does the Desktop type anything: the fixed
line `Review round #<id> approved — the owner approved this branch; finish it the
way your methodology says (read get_review <id> using the watchtower-workbench
skill).` (Swift `ReviewDeliveryLine.approved`, Go `reviewdiff.ApprovedLine`,
pinned by the `kind: "approved"` fixture) goes through `SessionLineDelivery`
with `LineKey.review`, under the same PROJ-12 gates. It holds only an id. A
second Approve, or one Go refuses, types nothing (the refusal shows "This round
was already sent"). The Desktop turns Approve off while the round has drafts
("Send or delete the N drafts first") or its session is gone ("The session is
gone"), and resolves the earlier rounds' open comments only when the owner
presses **Resolve N and approve** (REVIEW-03). An undelivered approved round
reads `Review round #N approved → get_review N` in the brief.

**Scope exception (AGENT-06):** `get_review` is a read tool whose one write —
`sent → delivered` (`MarkReviewRoundDelivered`) — is not audited, exactly like
`get_ask`. It is bound to the session's workbench and writes nothing for a
round of another workbench, an open round or a draft.

Since 2026-11-18 (Watchman phase 2, spec `docs/superpowers/specs/2026-11-16-watchman-design.md` §3, **owner approved in ask #1373**): Watchman, the owner's twin, runs review rounds on the diff of a session handed to it (the finish gate's `review_code` item). It stores its round first, in one transaction with its item's finish — `SendReviewRoundTx` with one design comment (no path), or `ApproveReviewRoundTx` — under the same open-round guard as the owner's writes, then types `review send`'s or `review approve`'s line through `askanswer.Answerer.DeliverLine` under PROJ-12's gates; a round the owner sent, approved or repointed first wins and the twin's item ends `owner_first`. The twin approves only for a PR (`gh pr view <branch> --json baseRefName`) whose base is known and not the default branch; base = default branch or unreadable parks for the owner, and a diff touching `docs/inventory/**` or a guard test parks without an Approve (WATCHMAN-01). The twin's Approve counts as the owner's for merging into a non-main branch only (the core skill pack rule, v22). It writes in the daemon and never runs `workbench review approve`, whose owner Confirm and agent refusal stay as they were.

**Why locked:** A line typed before the round is stored sends the agent to read
a round that does not exist; two lines pasted into one prompt are one message;
a stray Return can confirm a permission dialog. Same reasons as PROJ-12, which
this entry reuses rather than restates.

**Test guards:**
- `internal/db/review_rounds_test.go::TestReview04_SendIsGuardedAndStoredBeforeTheLine`
- `WatchtowerDesktop/Tests/ReviewChangesModelTests.swift::testReview04_SendTypesOnce`
- `internal/db/review_rounds_test.go::TestReview04_ApproveIsGuardedAndStoredBeforeTheLine`
- `WatchtowerDesktop/Tests/ReviewChangesModelTests.swift::testReview04_ApproveTypesOnce`
- supporting: `TestReviewRounds_RefusedSendFromAnotherWorkbenchWritesNothing`, `TestReviewRounds_SendIncludesCarried` (`internal/db`); `internal/reviewdiff/line_test.go::TestDeliveryLine_Fixtures`; `WatchtowerDesktop/Tests/Core/ReviewDeliveryLineTests.swift::testMatchesGoFixtures`; `WatchtowerDesktop/Tests/SessionLineDeliveryReviewTests.swift`; `ReviewChangesModelTests` (`testAlreadySentTypesNothing`, `testRefusedSendSetsLastError`, `testApproveRefusedTypesNothing`, `testApproveDuringARefreshTypesNothing`, `testApprovalBlockerWithDrafts`, `testApprovalBlockerNoSession`, `testOpenEarlierCommentsListsCarriedAndOutdated`); `internal/tools/workbench_review_test.go` (`TestGetReview_ReadsCommentsAndMarksDelivered`, `TestGetReview_OtherWorkbenchRefused`, `TestGetReview_OpenRoundAndDraftsStayHidden`)

- Watchman (2026-11-18, ask #1373): `internal/watchmanact/twin_review_test.go::TestTwin_ReviewCodeChangesSendsDesignComment`, `internal/watchmanact/twin_review_test.go::TestTwin_ReviewCodeApproveOnFeatureBase`, `internal/watchmanact/twin_review_test.go::TestTwin_ReviewCodeMainBaseParks`, `internal/watchmanact/twin_review_test.go::TestTwin_ReviewRoundOwnerClosedFirst`; supporting: `TestTwin_ReviewCodeRoundRepointedDuringDecideIsNotApproved`, `TestTwin_ReviewCodeTreeMovedDuringDecideIsNotApproved`, `TestTwin_ReviewCodeOwnerCommentsPark`; every `TestReview04_*` unchanged

**Locked since:** 2026-10-16

---

**Amended 2026-12-22 (native session delivery, target #3436, spec `docs/superpowers/specs/2026-12-21-native-session-delivery-design.md`, Contracts; **owner approved in ask #2876**):** the line "goes only through PROJ-12's gates", with "no half-typed owner text" among them. On the native channel that gate does not apply, because the prompt is not written: a round's line is delivered beside the owner's draft and the draft is unchanged. The order is as before (the round is stored as `sent` first; the line still holds only an id and a count), and the other gates (hooks reported this run, no permission prompt) stay; native sends of one run are serialized in the host, while a Workchat paste does not wait for a pending native send (`testPasteDoesNotWaitForANativeSend`). Guards unchanged (`internal/reviewdiff/line_test.go::TestDeliveryLine_Fixtures`, the Swift review delivery tests: their host has no `native_line`). New: `WatchtowerDesktop/Tests/SessionLineDeliveryTests.swift::testReviewLineGoesNativeBesideADraft`.

## REVIEW-05 — every git call of the reviewer runs with the background-read hardening; none runs a filter driver, hook or fsmonitor from the folder

**Status:** Enforced (Go)

**Observable:** The folder is the owner's to bind, not ours to trust. Every git
process of the reviewer (`reviewdiff.Repo.git`, via `gitbin.ExecEnv`) runs with
the read hardening of `internal/gitbin` (`core.fsmonitor=false`,
`core.hooksPath=/dev/null`, no signature display, inherited repository
variables dropped), and the calls that read file content — `add`, `write-tree`,
`diff-tree -p` and, since Plan 3 (ask #214), Undo's `apply` and `hash-object` —
additionally blank the folder's `filter.*` drivers
(`gitbin.ReadArgsIn`, the unexported `readsContent`), so a clean/smudge/process filter or an
fsmonitor named in the folder's own `.git/config` or `.gitattributes` never
runs. A scanner error while splitting the patch fails the whole diff instead of
returning a partial one; a type change consumes two patch sections.

**Why locked:** A config in a repository an agent just worked in can name
commands; running one from a background snapshot would execute whatever the
agent (or a cloned repository) planted, with no owner action.

**Test guards:**
- `internal/reviewdiff/guard_test.go::TestReview05_SnapshotAndDiffRunNothingFromTheFolder` (a filter driver and an fsmonitor named by the folder never run through snapshot, diff and file)
- `internal/reviewdiff/guard_test.go::TestReview05_UndoRunsNothingFromTheFolder` (the same through Undo's `hash-object` and `apply`)
- `internal/reviewdiff/guard_test.go::TestReview05_HistoryReadsRunNothingFromTheFolder` (the same through the big-branch map's history reads: `rev-list --first-parent`, `log --name-only -z`, `merge-base --is-ancestor`, `rev-parse --verify`; none asks for content)
- supporting: `internal/gitbin/run_test.go` (`TestReadArgsIn_BlanksTheFoldersFilterDrivers`, `TestReadsContent` (the unexported `readsContent`), `TestReadsContent_AddAndPatchDiffTree`, `TestReadsContent_ApplyAndHashObject`, `TestReadArgsIn_NoFilterIsReadArgs`); `internal/reviewdiff/diff_test.go` (`TestDiff_TypeChangeToSymlink`, `TestSplitSections_LineOverMaxIsAnError`)

**Locked since:** 2026-10-16

---

## Changelog

- 2026-10-16 (board #328, diff reviewer Plan 1, spec review ask #179): file created with REVIEW-01, 03, 04, 05. REVIEW-02 (Undo) reserved for Plan 3. PROJ-12 amended to cover the round line (see `workbench.md`).
- 2026-10-16 (board #328, final review fix wave): REVIEW-01 — the temp index is seeded from a read-only copy of the owner's index (read-tree HEAD fallback). REVIEW-03 — outdated rows are carried as outdated; a sent round takes no comment and only `open()` opens the next round (`start --refresh` never creates one). REVIEW-04 — Go's `sent: false` now shows "This round was already sent"; `get_review` marks delivered only after the comments read.
- 2026-10-16 (board #328, owner ask #183): REVIEW-01 — the temp index is forced unsplit (`core.splitIndex=false` via `GIT_CONFIG_*` env); no `sharedindex.*` is written into the owner's `$GIT_DIR`.
- 2026-10-16 (board #328, diff reviewer Plan 3, **owner approved in ask #214**): REVIEW-01 amended — Undo (one hunk's work-tree file, `apply -R` from the repository top, never `--index`/`--cached`, symlinked parents refused) and Accept (`.watchtower/review.md` in the workbench folder, `AppendLessonRule` only) are the two owner-pressed writes; both CLI commands refuse under the AGENT-07 agent markers (`refuseUnderAgent`). REVIEW-02 added (Undo's preconditions: open round, agent not working — Go `agent_state`, Desktop working/Agents working —, not undone yet, blob unchanged, `apply --check -R`). REVIEW-03 amended — the agent may resolve a comment with `reply_review_comment`; it is not carried but stays listed under Resolved by the agent with Reopen. REVIEW-05 strengthened — `apply` and `hash-object` join `contentReads`. Module list gains migration 00128 (`review_agent_ai`, renumbered from 00125 at the merges with main, which took 00125–00127; 00124 is Plan 2's `review_checks`), `internal/reviewai/`, `internal/db/review_agent.go`, the new cmd and tools files. No guard relaxed or renamed. `agent-actions.md` needs no change: `annotate_changes` and `reply_review_comment` are ordinary audited workbench writes under DEV-06's DirectApply, and the two refusals reuse the AGENT-07 marker set without widening AGENT-07's list (their guards live here).
- 2026-10-18 (board #568, AGENT-07 amended, owner approved in ask #357): strengthening, no guard changed. Undo and the lessons commands keep the marker refusal; without a marker they also need the owner's Confirm in the running Desktop (`confirmWithOwner`), whose window shows the hunk or the lesson text.
- 2026-10-20 (board #712, Branch review UI): note only — **no contract, guard test or status changed**. Desktop only: the Changes pane is renamed **Branch review** (row menu **Review Branch**, a contextual **Review** button on the session strip), an identity bar, ⌥⌘↑ / ⌥⌘↓ to the previous / next unviewed file, and no `review overview` call for an empty diff. The snapshot, round, carry-over and Undo rules above are unchanged.
- 2026-10-24 (board #964, Branch review polish, **approved by the owner, ask #559**): REVIEW-04 amended — the Approve path joins Send under the same order (the round stored as approved first, then the approved line through `LineKey.review` under PROJ-12's gates); migration 00155 `review_rounds.outcome`; new guards `TestReview04_ApproveIsGuardedAndStoredBeforeTheLine` and `testReview04_ApproveTypesOnce`. No assertion relaxed, no guard renamed.
- 2026-10-25 (board #964, final review fix): strengthening, no guard relaxed. `workbench review approve` refuses under the AGENT-07 agent markers (`refuseUnderAgent`) before anything is read and otherwise needs the owner's Confirm in the Desktop (`confirmWithOwner`, the Desktop's own Approve granted without a window), like Undo and the lessons commands; by the owner's decision in ask #575 `send` gets the same guard (REVIEW-04's order and guards unchanged). Guards: `TestWorkbenchReviewApprove_RefusedUnderAgentMarkers`, `TestWorkbenchReviewApprove_OwnerDeniedLeavesRoundOpen`, `TestWorkbenchReviewSend_RefusedUnderAgentMarkers`, `TestWorkbenchReviewSend_OwnerDeniedLeavesRoundOpen`; AGENT-07's list in `agent-actions.md` names it.
- 2026-11-07 (board #1012, owner rule in ask #543, scoped in fix round 1 to "the folder on the default branch or a detached HEAD", pending the owner's confirmation): strengthening, no guard relaxed or renamed. REVIEW-01's "only reads" now also covers a round on the task branch's committed tip (`source = 'pr'`, read from refs, never checked out), and REVIEW-02's Undo is refused on such a round before any other check after "the round is not open" (Go `revert-hunk`, Desktop `canUndo`/`undo` — no file, no `review_reverts` row). REVIEW-03 holds through a moved round: an open round whose place changed is moved in place (`RepointReviewRound`), keeping its comments; the Desktop re-places them on open as on Refresh, keyed on base and tree, and a failure there leaves the rows untouched. A removed worktree is not a move (the round stays, `place_missing`), a git failure other than git's exit 1 is an error rather than a fallback, a move keeps `prev_round_id` and a new round links to the session's last sent round whatever its place (so its unresolved comments carry), while **Since round N** treats a previous round of another place as a lost snapshot, and the round stores the branch it reviews (migration 00173 `review_rounds.branch`) so a renamed ticket branch moves it. New supporting tests: `TestWorkbenchReview_RenamedTicketBranchMovesTheRound`, `TestWorkbenchReviewRevertHunk_RefusedOnABranchRound`, `TestWorkbenchReview_OpenRoundFollowsTheSessionsPlace`, `TestWorkbenchReview_FolderOnAnotherBranchKeepsTheFolder`, `TestWorkbenchReview_RemovedWorktreeKeepsTheOpenRound`, `TestWorkbenchReview_GitFailureDoesNotMoveTheRound`, `TestWorkbenchReview_PreviousRoundOfAnotherPlace` (`cmd`), `TestReviewRounds_RepointMovesOnlyAnOpenRound`, `TestReviewRounds_RepointKeepsThePreviousRoundLink` (`internal/db`), `TestBranchReads_OtherGitFailuresAreErrors` (`internal/reviewdiff`), `testUndoRefusedOnABranchTipRoundCallsNoCLI`, `testOpenOfAMovedRoundReplacesItsDrafts`, `testOpenFinishesWhenCommentsCannotBeReplaced`, `testBaseOnlyChangeReplacesOldSideDrafts`, `testRoundAtAnotherPlaceCarriesCommentsAndShowsAllChanges` (`ReviewChangesModelTests`).
- 2026-11-08 (board #1025, big-branch review, **owner approved in ask #591**): REVIEW-01 amended — the AI overview also writes `review_overview_parts` (one row per described chapter, keyed by the chapter's files, their blobs, its own line notes and the prompt; pruned after 30 days; migration 00179), and `start`/Refresh/a moved round store `review_rounds.head_sha` (a database row, read with `rev-parse`); `workbench review map` writes nothing; the one-run lock file lives under the workspace, never the repository. REVIEW-02..04 unchanged. REVIEW-05 note: the map's new git reads (`FirstParentWalk` = `rev-list --first-parent --parents`, `CommitFiles` = `log --first-parent --no-merges --name-only -z`, `IsAncestor` = `merge-base --is-ancestor`, `HeadCommit` = `rev-parse --verify`) go through `reviewdiff.Repo`'s hardened runner and ask for no content; guard `TestReview05_HistoryReadsRunNothingFromTheFolder` lists them. The finish gate still checks only the session's own intent items (lane items are the owner's view) and finds the cached overview without the lane map (only a missing overview packs the session's diff once, lanes left out, for the big-branch hint; a failure drops the hint) and never runs the model. No guard relaxed or renamed.
- 2026-11-08 (board #1025 phase 3, the reviewer beside the diff): note only — **no contract, guard test or status changed**. The reviewer's turns read the round's folder and write only their own chat rows (`review_reviewer_threads`, migration 00180, Desktop writer); **Send to author** is the owner's design comment through the existing draft path, so REVIEW-03/04 hold as written.
- 2026-11-18 (Watchman phase 2 Task 12, **contracts approved by the owner in ask #1373**, REVIEW-0x): **REVIEW-04 amended**, additive, no guard relaxed — Watchman, the owner's twin, stores its own round (changes with one design comment, or Approve only onto a known non-default PR base) in one transaction with its item before typing the line through PROJ-12's gates; its Approve counts for merging into a non-main branch (skill pack v22). Guards added. REVIEW-01, -02, -03 and -05 unchanged.
- 2026-12-22 (native session delivery, target #3436, spec `docs/superpowers/specs/2026-12-21-native-session-delivery-design.md`, **owner approved in ask #2876**): **REVIEW-04 amended**, additive, no guard relaxed — on the native channel the "no half-typed owner text" gate does not apply, because the prompt is not written; the round is still stored first and the line still holds only an id and a count. REVIEW-01, -02, -03 and -05 unchanged.
