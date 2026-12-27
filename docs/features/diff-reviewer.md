# Diff reviewer — guided review of a session's changes (2026-10-16, Plans 1–3 of 3)

Board #328. Spec: `docs/superpowers/specs/2026-10-16-workbench-diff-reviewer-design.md`.
Plan 1: `docs/superpowers/plans/2026-10-16-diff-reviewer-p1-core.md`.
Plan 2 (Deep mode): `docs/superpowers/plans/2026-10-16-diff-reviewer-p2-deep.md`.
Plan 3 (agent tools, AI overview, Undo, Find repeats): `docs/superpowers/plans/2026-10-16-diff-reviewer-p3-agent-ai.md`.
Contracts: `docs/inventory/review.md` (REVIEW-01..05), the PROJ-12 and PROJ-04 entries in
`docs/inventory/workbench.md` and DEV-06 in `docs/inventory/dev-surface.md` (eighteen workbench tools).

The owner reviews what an agent session changed in a folder-bound workbench, writes
comments on lines, sends them as a **round**, and the agent reads them with
`get_review`. The next round shows only what changed since, carries the unresolved
comments and keeps the Viewed mark of every file whose content is unchanged.

## What Plan 1 ships

**Go, read side (`internal/reviewdiff`).**
- `Snapshot` writes the work tree (tracked and untracked, not ignored) as a tree
  object through a private temporary index, seeded from a copy of the owner's index
  (read only, its mtime kept so racy entries are still re-hashed; `read-tree HEAD` when
  the index is split or the copy fails), then `add -A`, `write-tree`. Both seeds give the
  same tree. Only objects are written — no ref, not the owner's index, no work-tree file
  (REVIEW-01).
- `Base` picks the comparison base (merge-base with the default branch, a label for it);
  `TreeExists` tells whether a stored tree is still in the object store. A done
  context (the 30 s budget, a cancel) is an error in `Base`, `File`, `TreeExists` and
  the HEAD check, never "no commit", "not in the tree" or "pruned": `start` then answers
  an envelope and persists no round.
- `Diff(from, to)` parses `diff-tree -p` plus `diff-tree -z --raw` into files (status,
  the new side's `new_blob` and `new_mode` — "" for a deleted file —, hunks with stable
  hunk ids, collapsed reasons by name pattern, caps in `limits.go`). An empty line inside
  a hunk (`diff.suppressBlankEmpty`) is a blank context line.
  A type change (file to symlink and back) consumes two patch sections; a scanner error
  fails the whole `Diff` rather than returning a partial one.
- `File(tree, path)` returns one side of one file; `review file --old-path` reads a
  renamed file's old side at its old path.
- `DeliveryLine` / `CommentCount` render the one fixed line typed after Send and the
  brief's count; pinned against Swift by `internal/reviewdiff/testdata/lines`.
- Every git call goes through `internal/gitbin` `ExecEnv` with the background-read
  hardening; `add`, `write-tree` and `diff-tree -p` count as content reads and blank the
  folder's `filter.*` drivers (REVIEW-05).

**Go, storage and CLI.**
- Migration 00121: `review_rounds` (status `open|sent|delivered`, one open round per
  session by a partial unique index), `review_comments` (status
  `draft|sent|carried|resolved|outdated`, anchored by path, side, lines and a quote with
  prefix/suffix), `review_viewed`. `internal/db/review_rounds.go` owns create, tree
  refresh, the guarded `SendReviewRound`, `MarkReviewRoundDelivered` and the brief's
  `ReviewRoundsWaiting` (REVIEW-04).
- `watchtower workbench review start|diff|file|send|context` (`cmd/workbench_review.go`).
  `start` opens or reuses the session's round on a fresh snapshot (`--refresh`
  re-snapshots the open round and, with none open, answers `ok: false` "no open review
  round" — it never creates one), `diff` takes the
  all-changes or since-round view, `send` stores the round, and
  `context` (`cmd/workbench_review_context.go`) gives the review a plan or task to read
  against: it checks session ownership, resolves symlinks of plan reads, stays inside
  the folder and caps a read at 1 MB. A non-repository folder answers an envelope.
- `get_review` (`internal/tools/workbench_review.go`): the agent reads a sent round's
  comments (quote, body, lens, carried-from) by id; its text names an old-side comment
  `path:a-b (old side)` and keeps blank quote lines as `> `. Its one write,
  `sent → delivered`, made only after the comments were read, is unaudited like `get_ask` — an AGENT-06 scope exception. Open rounds, drafts and
  other workbenches' rounds are not readable. DEV-06's workbench tool set is now sixteen.
- The brief (`cmd/workbench_brief.go`) adds `Review round #N waiting (<n> comments) →
  get_review N` for sent, unread rounds of the session, rendered with the rules block
  and never cut. Skill pack v9 gets a "Review rounds" section.

**Swift core (`WatchtowerCore`).** `Models/ReviewModels.swift`,
`Database/Queries/ReviewQueries.swift` (drafts, Viewed with content sha, carry-over,
replace/mark outdated, resolve), `Services/Review/ReviewDeliveryLine.swift` (dual of the
Go line) and `ReviewCommentAnchor.swift` (quote anchoring: moved or lost; a design
comment without a file never moves — REVIEW-03).

**Swift app.** `Services/WorkbenchCLI.swift` review calls; `SessionLineDelivery` gets
`LineKey.review` so the round line goes through PROJ-12's gates; `ReviewChangesModel`
drives a round: open, select a file, add/delete/resolve comments, Viewed (per file: `review_viewed(round_id, path, content_sha)`, the sha a hash of the file's
`new_mode + "\n" + new_blob` from the *all* diff in every view, so binary, too-large,
truncated and mode-only changes move it too), refresh, new round with carry-over
(sent and carried comments carried or outdated, outdated ones carried as outdated,
resolved ones never; deleting a carried comment resolves it, so reopening does not carry
it again), the **All changes / Since round N** view (old-side comments are refused in
the since view), and Send, which types the line once. After Send the round is closed
in the model too: adding or editing a comment is refused, and Refresh on it opens the
next round through `open()` (the one path that creates a round and carries); Go
answering `sent: false` shows "This round was already sent". The header **Changes**
button was disabled while there was no session to review (since 2026-10-20 the
session strip's **Review** shows only when there is something to review; see
"Branch review UI" below).

**The Changes pane (Task 9, built in parallel).** A workspace pane `Changes` (a
`WorkspacePane.changes(sessionID)`, picked in the pane picker) with a file list (status,
Viewed, comment counts, collapsed files) and a Monaco diff page (`diff.html`) in
side-by-side or inline mode; selecting lines offers **Comment**. It opens from the
session row menu **Review Changes**; one model per session. (Since 2026-10-20, #712:
the pane is **Branch review** and the row item **Review Branch**; see "Branch review UI".)

## What Plan 2 ships (Deep mode)

**Lenses (`internal/reviewdiff/lenses.go`, `lenses.md`).** Built-in review lenses, in
order: `correctness`, `tests`, `security`, `simplicity`, `house_rules` (no built-in
questions). A lens id is its name lowercased, every run of non `[a-z0-9]` characters
replaced by `_` and trimmed; comments store the id in `review_comments.lens`, and
`intent` is the Wrap-up lens. The workbench folder may extend them with
`.watchtower/review.md` (the **workbench folder**, `projects.folder_path`, not the
session worktree; read; written only by an owner-pressed Accept (REVIEW-01)). Grammar: `## <name>` names a lens (a
built-in is matched case-insensitively and extended; any other name is added after the
built-ins in file order), `- <question>` is a question, blank lines are ignored, any
other line (text before the first heading too) is skipped and reported as
`line N: not a "## lens" heading or a "- question"`. A leading UTF-8 BOM is ignored. An
item key is the first 16 hex characters of sha256 of the trimmed question; a duplicate
question in one lens is kept once. A heading without a latin letter or digit (a non-latin
name) has no id: it is skipped with a note and its bullets are dropped. A heading whose id
is `intent` is reserved for Wrap-up: skipped with `line N: "intent" is reserved for
Wrap-up`, bullets dropped. Read rules: the file is read only when `.watchtower`
is a real directory (lstat) and `review.md` a regular file opened
`O_NOFOLLOW|O_NONBLOCK` and re-checked with fstat (same inode); over 65,536 bytes it is
not read. Any refusal gives the built-in lenses plus one note; a missing file is no note.
`workbench review context` returns `lenses` and `lens_notes` next to the items (the
Desktop shows the notes; Refresh re-reads the file).

**Checks (migration 00124 `review_checks`).** One row per
`(round_id, chapter_key, lens, item_key)` with `state` in `checked` (a checklist
question ticked), `commented` (turned into a comment), and the Wrap-up marks `done`,
`partial`, `not_done`. Unticking deletes the row; rows cascade with the round. Checks of
a chapter that no longer exists stay in the table.

**Round state.** `review_rounds` carries `phase` (`meaning`, `chapters`, `wrapup`; `''`
reads as `meaning`), `chapter_key` and `active_seconds`, returned in the round JSON of
`review start`/`review diff`. `mode` (`quick|deep`) is now set by the Desktop, and a new
round inherits the previous sent round's mode (Go, at create). Swift writes `mode`,
`phase`, `chapter_key` and `active_seconds` only with `WHERE id = ? AND status = 'open'`;
on a sent round the state is read-only (moving on screen is not saved). Reopening the
app lands on the same phase and chapter.

**Mechanical chapters (`ReviewChapters.swift`, no model).** The changed files are
grouped by directory; a test file sits next to its one subject and comes first in the
chapter; a chapter is capped at 400 changed lines (additions + deletions) and a larger
directory is split into parts; generated and lock files (collapsed) go last. A chapter
is done when all its files are Viewed.

**Pace (`ReviewPace.swift`).** Active review time counts only while the window is key and
the owner interacted within 120 s; one tick gap never counts more than 15 s. It is
persisted to `active_seconds` about every 30 s (open rounds only). At 3,600 active
seconds the header shows a break hint.

**Phases and views (`ReviewChangesModel`, `// MARK: - Deep`; `Views/Workbench/Review/`).**
Quick/Deep switch and a phase strip in the header. *Meaning*: the intent card (linked
targets with their intent and plan task) and the design comments. *Chapters*: the chapter
list, the per-chapter checklist (all lenses, ticking, **Comment** on a question turns it
into a design comment and marks it `commented`), the Monaco diff. *Wrap-up*: comments
grouped by chapter plus a General group, and the intent checklist — one item per linked
target (`target:<id>`); Done / Partly / Not done are `done` / `partial` / `not_done`
checks; Partly and Not done add a comment under the `intent` lens (`ReviewWrapUp`), and
re-marking an item replaces its earlier intent draft.

**Agent side.** `get_review` prints a comment's lens as a tag after its location, e.g.
`[tests]` or `[intent]`.

## What Plan 3 ships (agent tools, AI overview, Undo, Find repeats)

**Tables (migration 00128 `review_agent_ai`, renumbered from 00125 when main took 00125 for agent analytics, 00126 for board #267 and 00127 for the session chat feed; 00124 is Plan 2's `review_checks`, 00123
`workbench_methodology`).** `review_notes` (per workbench and session: `kind` `note` —
path, lines, quote, text — or `chapter` — title in `text`, `paths_json`, `core`, `why` —,
`tree_sha` of the snapshot they were checked against, `ord`); `review_overviews` (the
cached overview JSON, primary key `(project_id, tree_sha, base_sha, intent_hash)`, plus the
strong model's name); `review_reverts` (one row per undone hunk: `round_id`, `hunk_id`,
`path`, `header`, the reverse-applied `patch`, unique per `(round_id, hunk_id)`);
`review_lessons` (`lens`, one-line `text`, `source_comment_ids` JSON, `status`
`proposed|accepted|dismissed`, `decided_at`). Accessors in `internal/db/review_agent.go`;
the agent's reply lives in `review_comments.agent_reply`/`agent_reply_at` (Plan 1 columns).

**Undo (`workbench review revert-hunk`, `reviewdiff.Repo.RevertHunk`; REVIEW-01, REVIEW-02).**
The owner presses Undo on one hunk of the diff page. Refused under an agent marker
(`refuseUnderAgent`), without the owner's Confirm in the running Desktop (AGENT-07,
`confirmWithOwner`; the Desktop's own Undo press is confirmed at once), on a round that is not open ("the round is not open"), while the
session's `agent_state` is `working` ("the agent is working in this session — undo when it
stops"), for a hunk already undone ("this hunk was already undone in this round"), for a
hunk not in the round's diff (`--since` takes it from the since view), and for a renamed,
binary, symlink, submodule, too-large or truncated file ("undo is not available for a …
file"). It runs from the repository top (`git rev-parse --show-toplevel`, since the round's
paths are top-relative and a workbench may be a subfolder) and refuses a path whose parent
directory under the top is a symlink. Then the work-tree file must still be the round tree's
blob (`hash-object`; a deleted file still absent) — else "the file changed since this
round's snapshot — refresh first" —, `git apply --check -R` must pass — else "this hunk no
longer applies to the file" —, and `git apply -R --whitespace=nowarn` takes the one-hunk
patch back (never `--index`/`--cached`; no ref moves). `apply` and `hash-object` blank the
folder's filter drivers (REVIEW-05). The revert is recorded in `review_reverts`. The
Desktop disables Undo with a reason ("Round already sent", "Undo is off while the agent is
working" — the session dot is working or Agents working —, "Undo is off while another
action runs"), refuses before calling the CLI, shows Go's refusal text, then reloads the
reverts and refreshes the round; undone hunks are listed in an **Undone** group.

**AI overview (`internal/reviewai`, `workbench review overview`).** When it runs depends on
the mode (board #585, owner ask #309). **Deep**: on round open and on a refresh that changed
the tree the Desktop runs `review overview --round R` (the model call). **Quick**: it runs
`review overview --round R --cached-only`, which answers a cached overview (shown at once,
no click) or `ok` with no overview, never loading the config or calling the model; the pane
then shows **Make overview** (`OverviewState.onRequest`), and only that button runs the
model call. A Quick refresh onto a new tree without a cached overview drops the old tree's
AI state — risk badges, AI chapters, Wrap-up coverage — so chapters come from the agent or
the mechanical split. **Retry** repeats what failed: a failed cached read retries the cached
read, a failed model call the model call. Switching to Deep makes the overview unless the
current tree's is shown. One place shows the spinner (`startOverview`, model calls only; a
cached read keeps what is shown).

**The agent's overview (2026-10-24, board #947).** `review overview --session S` (exclusive with
`--round`) snapshots the session's folder as it stands and opens no round; an empty diff answers ok
with no overview and no model call. It caches under the same (tree, base, intent hash) key, so the
Desktop round on that tree reads it without a second call. `finish_session` reads that cache to
check the session's work (PROJ-14, `docs/features/workbench.md`).

A model call in flight (Make overview, Retry, or Deep's own) is never cancelled by a
refresh, an Undo or a mode switch (`generationID`); only opening another round drops it.
If the tree moved while it ran, it is followed up when it lands: Deep makes the new tree's
overview; Quick reads the new tree's cache and, on a miss, shows the made overview as
`outdated` ("for an earlier version of the changes") with **Make overview**, without its
risks, chapters or coverage. The model call has a 330 s timeout (the cached-only read uses
the CLI's default one); the CLI bounded the whole command — git, the model call, the db — at
5 minutes, `reviewAIBudget` (since #1025 that bounds only `review lessons`; an overview run is bounded
by its run ceiling, see "Big branches" below), and a cancelled parent or a SIGINT/SIGTERM cancels the model
call, which kills its claude/codex child. The refresh after an owner **Undo** does not ask
for a new overview (ask #249): after an owner Undo, the overview is kept until the next
Refresh, which asks again (Deep makes one, Quick reads the cache; as does an auto-refresh;
one is asked for anyway when none is on screen). The cache is looked up before
the diff is read, and a failed cache write is logged to stderr while the overview is still
answered. A linked target that cannot be read fails `review context` and `review overview`
(`ok:false`, nothing cached) instead of being skipped. Input: the review
context items (the linked targets' text, intent and plan task, `reviewContextItems`), the
session's agent notes, the lens ids, and the round's diff from base to tree. Caps live only
in `internal/reviewai/limits.go`: since #1025 at most 300 diff lines per file
(`MaxOverviewFileLines`, the rest counted as `(+N lines not shown)`) and 2,500 per call
(`MaxBatchLines`); a change that fits one call is still one call, a bigger one is described per
chapter (see "Big branches" below). The calls are strong tier, with ledger purposes and prompts
`review.overview` v3 (the one full call), `review.chapters` v1 and `review.summary` v1, all
tunable in Settings → Prompts (before #1025: `workbench.review_overview`, prompt v2, 6,000 lines
in all).
The reply is validated, never trusted: malformed JSON, an array root or an empty `summary`
fails the call; coverage entries with an unknown status (`done|partial|not_found`) or an
`index` (the item's 1-based number in the INTENT list) out of range or already used, risk
entries on an unknown path or level (`low|medium|high`), unknown paths in `where`,
`out_of_scope` and chapters, and unknown lens ids are dropped one by one; a chapter left
with no path disappears; caps of 50 coverage, 200 risk, 30 chapters, 2,000 runes of
summary and 500 runes per field. A good result is cached in `review_overviews` under
`(project_id, tree_sha, base_sha, intent_hash)` — `intent_hash` is sha256 hex of the JSON
of the context items plus the session's notes (row ids out), so a new note re-runs it — and
a cached answer comes back with `overview_cached`. Failures are never cached: the envelope
says "AI overview unavailable: …", the Desktop shows the reason with **Retry**, and the
review stays usable on mechanical (or agent) chapters. The Meaning phase shows the summary,
"Does it cover the intent?", "Outside the intent" and a risk line; the file list carries a
compact overview and per-file risk badges.

**Chapter sources and lenses per chapter (`ReviewChapters.resolve`, `lenses(for:all:)`).**
First non-empty source wins: the agent's chapters (`annotate_changes`), then the AI's, then
Plan 2's mechanical split. A chapter keeps only paths in the diff and not taken by an
earlier chapter (core chapters first, tests first inside); files no chosen chapter names go
into mechanical chapters appended after. Keys are `agent:<n>` / `ai:<n>` (1-based index in
the source list); mechanical keys are unchanged. Mechanical and agent chapters show every
lens; an AI chapter shows the lenses it marks plus `house_rules` and every non-built-in lens
(the owner's own rules never hide). An overview arriving after the owner already ticked
checks in the shown chapters does not swap them: a banner offers **Use AI chapters**.
Reopening a round on AI chapters (a saved `ai:` chapter, or checks on `ai:` keys) applies
the AI chapters again and lands on the saved chapter.

**Intent items from coverage (`ReviewWrapUp.intentItems(_:coverage:)`).** Wrap-up's intent
checklist is always one item per context item (linked target): key `target:<id>`, text from
the context item. With an overview, the coverage entry whose `index` names that item adds
the AI's status as `aiStatus`. The model's wording never reaches the key, so a mark (and the
Not done / Partly done draft it leaves) survives a new overview that words the item
differently; an overview cached before `index` existed decodes it as 0 and adds no status.

**The agent's tools (DEV-06: eighteen workbench tools; skill pack v12).**
- `annotate_changes` (`internal/tools/workbench_review_annotate.go`): `notes` (≤ 40: path,
  `start_line`, `end_line`, a 1–800 rune note — why, not what), `chapters` (≤ 20: title ≤ 120
  runes, 1–200 paths, `core`, `why` ≤ 400 runes) and a `reason`. It needs the calling
  `terminal_sessions` row of workbench N (`WATCHTOWER_TERMINAL_SESSION_ID`), reads the
  session's review place (the folder's snapshot, or the task branch's tip since #1013), checks that every note's file is a text file of the current changes and
  its lines exist, stores each note with its quote, and replaces the session's earlier notes
  and chapters. The Desktop places a note on the selected file by its stored lines on the
  same tree, else by its quote (`ReviewNotePlacement`), shows it as a zone in the diff, and
  lists all notes in **The agent's walkthrough** (a lost one says "no longer in the file").
- `reply_review_comment` (`workbench_review_reply.go`): `comment_id`, a 1–2,000 rune
  `reply`, `resolved` and a `reason`. Only a `sent` (or already resolved) comment of a sent
  or delivered round of the workbench; the reply (and, with `resolved: true`, the resolution)
  also goes to its open `carried`/`outdated` copy in the same session, in one transaction.
  The Desktop shows `Agent: <reply>` under a comment and lists agent-resolved comments under
  **Resolved by the agent** with **Reopen** (REVIEW-03); `ReviewQueries.reopen` refuses a
  comment of an unrelated round and throws on a round that is not open.
- Both are `AccessWrite` workbench-surface tools, applied directly and audited (DirectApply).
- `get_review` lists the round's reverts ("Undone by the owner (reverted in the work tree — do
  not redo without asking)") with path, hunk header and patch; the delivery line is unchanged
  (PROJ-12).
- Pack v11's "Review rounds": before handing work back, read `.watchtower/review.md` and check
  the changes against it, then call `annotate_changes` once (chapters for more than ~400
  changed lines); when a round arrives, answer every comment with `reply_review_comment` and
  do not redo undone hunks without asking.

**Find repeats (`workbench review lessons propose|accept|dismiss`).** Header **Find Repeats…**
opens a sheet. Input: the owner's comments of the workbench's newest 20 sent or delivered
rounds, `sent` or `resolved`, never carried copies (a remark carried across rounds is one
remark), minus comments a decided lesson already cites; fewer than two calls no model.
Strong tier (`workbench.review_lessons`, prompt `review.lessons` v1; the same cancel and
5-minute bound as the overview). Validation: a lesson
needs at least two distinct source ids from the input, an unknown lens becomes
`house_rules`, the text is one line of 1–300 runes, at most 20. Each propose replaces the
workbench's `proposed` lessons (decided ones stay). **Accept** writes `- <rule>` under the
lens's heading in the workbench folder's `.watchtower/review.md` (`reviewdiff.AppendLessonRule`,
the file's only writer: real `.watchtower` directory, regular `review.md` read under the
Plan 2 rules, 64 KB cap, a rule already present writes nothing; created with
`O_EXCL|O_NOFOLLOW` when `review.md` is absent, otherwise a temp file in `.watchtower`
renamed over it). Accept decides first: it moves the lesson `proposed` → `accepted`
(compare-and-set; one already decided stops before the file is touched, so a second Accept
never writes a second copy), then appends; an append failure sets it back to `proposed` and
reports the error. Propose, Accept and Dismiss all refuse under an agent marker (REVIEW-01
covers Accept). A model reply without a `lessons` list is an error (earlier proposals stay);
an explicit `"lessons": []` is an empty answer. **Dismiss** marks it `dismissed`. The sheet
disables Accept and Dismiss (and Find Repeats) while a decision runs. The new rule shows up in the
`house_rules` (or its lens's) checklist on the next context read.

**Quick mode** also shows the agent's notes, the risk badges (once an overview exists:
cached, or made with **Make overview**), per-hunk Undo and the
Resolved by the agent / Undone groups (controller ruling). Active review time stays scoped
to the key window (owner ruling, ask #221).

## Flow

1. Row menu **Review Branch** (or the header **Review** button) → `review start` snapshots the tree and opens the round.
2. Owner reads, marks files Viewed, comments lines (drafts stay local to the round).
3. **Send** → `review send` stores the round and its comments as `sent`; only then the
   Desktop types `Review round #N sent (n comments) — read it with get_review N …`
   into the session (held at a prompt, pasted only over a draft — PROJ-12).
4. The agent calls `get_review N` (round becomes `delivered`), edits, replies.
5. Next round: **Since round N** — unresolved comments are carried (moved if the quote
   moved, outdated with their quote if it is gone; an outdated one stays outdated) and a
   file's Viewed mark stays while its new blob and mode are unchanged.

## v1 limits

- Generated and vendored files are collapsed by name pattern only; `linguist-generated`
  attributes are not read.
- Intent items are the linked targets (the overview only adds its status to each); there is no free-form intent.
- A repository with a local `filter.lfs.*` is snapshotted with raw content (filters are
  blanked, REVIEW-05), so LFS files show their pointer or raw bytes.
- No GitHub PR source; since #1012 `source = 'pr'` marks a round on the task branch's tip (below).
- Active review time counts the owner's input anywhere in the window, not only in the
  Branch review pane (owner ruling, ask #221).
- Keep is implicit: a hunk not undone is kept; there is no explicit Keep mark.
- Undo is not LFS-aware: filters are blanked (REVIEW-05), so an LFS file is checked and
  patched on its raw content, as it was snapshotted. Renamed, binary, symlink, submodule,
  too-large and truncated files cannot be undone.
- One notes set per session: each `annotate_changes` call replaces the session's notes and
  chapters, whatever round they were written for.
- The walkthrough's line numbers for notes in files other than the selected one are the
  stored ones; they are not re-placed against the current tree.
- A workbench bound to a subfolder of a repository snapshots only that subfolder's
  uncommitted changes.
- The overview cache key does not include the lens file: editing `.watchtower/review.md`
  does not re-run the overview until the tree changes.

## Branch review UI (board #712, 2026-10-20)

The pane formerly called Changes is **Branch review**; the button is **Review** (on the session strip since the 2026-10-20 header redesign, board #788), the row menu item **Review Branch** (a Ready-to-check row also carries a **Review Branch** hover button, and its session report a **Review Branch** link). Spec: `docs/superpowers/specs/2026-10-20-branch-review-design.md`.

- **Identity bar** (`ReviewIdentityBar`, pure lines in `ReviewIdentityPresentation`): `branch → base · N files · +a −d · n uncommitted · worktree x`. The branch, uncommitted count and place come from the session's `SessionPlace` and git status (`status(place:mainStatus:)`: a worktree's own status, else the main folder's); base and base commit from the round; size from the diff files. On the default branch with nothing committed past its base (with a round: the branch is the base and HEAD is the base commit; without one: `main`/`master` with no unpushed commits) the base is dropped and the line says only uncommitted edits are reviewed; a `main` ahead of `origin/main` shows the normal line, since its unpushed commits are in the diff. A failed status read adds the place-label stale note. The first linked target shows as the For line.
- **Review button** (`showsReviewButton(sessionID:projectID:)`): "Review" on each session's strip (`WorkbenchSessionStrip`, after Report; #712 first put it right of the header's view capsule, the 2026-10-20 header redesign moved it to the strip), for an agent session with uncommitted edits, unpushed commits, a branch other than main/master, or a detached HEAD, and always while that session's own pane is on screen. Each strip answers for its own session (header spec call 8); on puts the pane beside its session's terminal, off closes it in a split.
- **Empty-diff guard**: no `review overview` call while the round's diff has no files, also after an Undo refresh empties it.
- **Busy write**: a write that hits `SQLITE_BUSY` is retried once after 300 ms; the state flush on pane changes is quiet (no error banner).
- **`hasChanges`** reads the whole diff, not the selected file or the Since view.
- Deep: Next buttons at the foot of Meaning and Chapters; Wrap-up has no Send (the toolbar's Send review); a sent round shows **Start next round**; the Since view with nothing new says "Nothing new since round N"; ⌥⌘↑ / ⌥⌘↓ go to the previous / next unviewed file.
- The identity bar's session title opens the session in its recorded mode (`vm.showSession`, terminal or Workchat); the ⋯ menu's **Open in Terminal** forces the terminal. Unfolded target cards scroll inside a third of the pane's height. The Since view's file column says "Nothing new since round N" like the detail.

## Polish (#958, 2026-10-24)

Board #958–#964, spec `docs/superpowers/specs/2026-10-24-branch-review-polish-design.md` (approved, ask #559). Eleven tasks; what shipped:

- **Approve / Request changes (#964).** Migration 00155 adds `review_rounds.outcome` (`''`, `changes`, `approved`; mirrored in `schema.sql`). `db.SendReviewRound` sets `changes`; `db.ApproveReviewRound(projectID, id, resolveOpen)` is one transaction that updates the round first (status `sent`, outcome `approved`) and, with `resolveOpen`, resolves the carried and outdated comments; a round that is not open or not the workbench's writes nothing (`ok` false). `reviewdiff.ApprovedLine` (fixture `approved.json`, Swift twin `ReviewDeliveryLine.approved`) is the typed line; `watchtower workbench review approve --round R [--resolve-open]` stores, then prints the line (envelope `ok`/`sent`/`line`); like Undo it is owner-only — refused under the AGENT-07 agent markers before anything is read and otherwise confirmed in the Desktop (the Desktop's own Approve is granted without a window); since ask #575 `send` is guarded the same way. `get_review` starts with `Outcome: approved — no changes requested` and has an `outcome` key; the brief says `Review round #N approved → get_review N`. Desktop: `ReviewChangesModel.approve`, `approvalBlocker` (drafts or a gone session), `ReviewApprovePopover` (warnings, earlier open comments, **Resolve N and approve**), `ReviewApprovedBanner`. Rulings: one prominent verdict button at a time; **Start next round** stays on the toolbar; a refused approve reloads the round's real status; the approved banner is not restored after a relaunch (v1). REVIEW-04 amended. Skill pack v15 (approved round = finish the branch; the flow preset gets a closing paragraph; v14 text kept as a fixture).
- **Folded diff (#959).** `diff.js` sets `hideUnchangedRegions` (3 lines of context, 6 minimum). `wt.setFullFile(on)` and the `fullFile` key of `showDiff` back the **Changes | Full file** switch (`ReviewChangesModel.fullFile`, reset on every file change, never stored). Zones on folded lines are unfolded by moving the modified editor's cursor onto each zone's anchor line (the line it sits after) (Monaco 0.57 reveals a hidden line then; the owner's own selection is put back). This primary path worked, so the Full-file fallback for zones was not needed. `wt.focus(line)` unfolds a line too. `make editor-bridge-check` covers it.
- **Chapters (#958).** `ReviewChecklistView` is gone: `ReviewChapterRisksView` lists the AI overview's risks per chapter (Comment… makes a design comment, Ask agent). `highestRisk(for:)` feeds the file list and header badge. AI chapters are held back once a shown chapter file is Viewed or commented. The compose sheet has no lens picker. **Chapter viewed** (`setViewed(_:on:)`, `markChapterViewed`, `nextUndoneChapter`, `ReviewChapterFooter`) is ⌥⌘Return, because ⌥⌘↓ is Next unviewed file on the same screen; on a sent round it behaves like the per-file Viewed toggle.
- **File tree.** `ReviewFileTree` (pure, WatchtowerCore) and `ReviewFileTreeView`: folders with an unviewed count or "all viewed" and an open-comment badge; the collapsed set resets per round.
- **Navigation (#960).** `ReviewPathMap` maps repo paths to the session folder (`git rev-parse --show-prefix`). `CodeLocationDestination` (with a `root`) registers per workbench on `WorkbenchesViewModel`; `showLocation`/`openFile(at:)` ask the key destination first, then fall through to Files. `ReviewNavigationDestination` answers only while the pane has a file area. A changed file selects and focuses the line in the diff; any other file opens in a read-only preview (`ReviewCodePreview`, its own host over the code viewer's `index.html`, **← Back to diff**). `codenav.js` is shared by `editor.js` and `diff.js` (⌘-click on the new side only, context menu **Show All Usages**); the menu commands (⌃⌘J, ⇧⌘U) reach the review page through the key destination. Usages show in a 200 pt strip under the diff (`showUsagesList`). Comment rows' "Line N" focuses the diff.
- **Ask agent and chat panel (#962).** `wt.ask` (context menu, ⇧⌘A) posts the selection; `ReviewAskQuote` builds the fenced quote (≤ 40 lines; the old side is marked, the new side is not) and prepends it to the session's shared Workchat draft. The panel (`ReviewAgentChatPanel`, `PanelSplit`, default open, ⌥⌘C or the toolbar button) is the session's `SessionChatView`; asking focuses its composer; risk **Ask agent** works on a sent round (it writes nothing). Width key `review.chatPanel.<workbenchID>.width`.

Shortcuts: Chapter viewed ⌥⌘Return, Ask agent ⇧⌘A, chat panel ⌥⌘C; ⌥⌘↑/⌥⌘↓ unchanged. Manual checks left for the owner: `wt.focus` after `showDiff` waits for the diff to compute; key-pane detection with Files and Branch review side by side; Ask agent with the panel closed; ⌥⌘C / ⇧⌘A while the diff has keyboard focus.

## Task branch and a round that follows the session (#1012, 2026-11-07)

Owner's report (board comment #451, target #987): on a session whose folder is on `main` the pane said "On main — only uncommitted edits" while the task's work sat on its branch, and after the agent moved into the branch's worktree **Refresh** still read `main` — the open round kept its `folder_root`. Owner's rule (ask #543), answering "the session folder is on main and the task has a branch": the folder if it is on the task branch; else the branch itself. The "else" is scoped to the situation the question described (fix round 1, pending the owner's confirmation): a folder on the default branch or a detached HEAD.

- **Place, resolved on every `review start`** (`tools.ResolveReviewSource`): the session's folder (the agent's worktree, else the workbench folder; unchanged); the task branch is the first non-empty `branch` of the session's ticket (`terminal_sessions.target_id`) and its ancestors (`db.TicketBranchChain`, bounded walk; `tools.TaskBranch`), the base branch the next different one above it (#986's nearest-branch-carrying-ancestor rule; `sessionreport.mergeBase` keeps its own walk, since it compares only the leaf's own branch). Then:
  - no ticket or no branch → the folder against the default branch, as before;
  - the folder checked out on the task branch (`HeadBranch`, read as the full `refs/heads/…` so a same-named tag cannot confuse it) → the folder, measured against the base branch with the tip's rule (`reviewdiff.HeadBase`), so switching between the folder and the tip keeps the base;
  - the folder on the default branch (`reviewdiff.DefaultBranch`: the first of origin/HEAD's target, `main`, `master` that exists, the names `Base` uses) or detached, and the branch found in `refs/heads/` or `refs/remotes/origin/` → the branch tip;
  - any other branch — Watchtower's own `wt/<slug>` worktree branch, a branch the owner checked out — or a task branch found nowhere → the folder against the default branch, as before.
- **Git failures are errors**: `reviewdiff`'s runner keeps git's exit code (`GitExitError`); only git's documented "no" — exit 1 of `symbolic-ref --quiet`, `rev-parse --verify --quiet` and `merge-base` — reads as detached, missing or no common base. Any other exit fails the start and the open round is not moved on a guess.
- **Branch-tip round**: `source = 'pr'` (`db.ReviewSourceBranch`, Swift `ReviewRoundInfo.branchTipSource`; the column's reserved value), `branch` = the reviewed branch (migration 00173 `review_rounds.branch`, '' for a folder round; the envelope's `round.branch` is read from it), `folder_root` = the session's folder (git runs there; the branch's objects are the repository's), `tree_sha` = the tip commit's tree, `base_sha`/`base_label` = the merge-base with the base branch (origin's, else local), else with the default branch as `Base` finds it (`reviewdiff.Branch`, `BranchBase`). Local wins for the tip (the owner's own work), origin for the base (what the branch merges into). No history in common with any base branch → the empty tree with `base_label = "no common base"` (`reviewdiff.NoCommonBase`, Swift `noCommonBaseLabel`; the identity bar's help says every file reads as added). A Refresh re-reads tip and base. Read-only: `revert-hunk` refuses it right after the open check ("undo is not available on a branch review: it reads the branch's commits, not a folder"), nothing is written; the Desktop's `canUndo` is false and `undo` refuses before the CLI (`branchTipUndoMessage`), the diff page's reason is `ReviewPresentation.branchTipReason`.
- **An open round follows the place**: when its `folder_root`, `source` or `branch` differs from what the session resolves to now (a renamed ticket branch counts), `start` (with or without `--refresh`) moves it in place (`db.RepointReviewRound`: folder, source, branch, base, tree; open rounds only) instead of closing it — the status CHECK has no "superseded" value and Send/Approve would deliver the round, so moving keeps the id, comments, Viewed marks and `prev_round_id` (REVIEW-03: nothing dropped). A new round links to the session's last sent round whatever its place, so that round's unresolved comments carry (REVIEW-03). **Since round N** needs a previous round of the same place (source, folder and branch, `samePlace`): otherwise the round reads `prev_tree_lost: true` and `diff --since` answers all changes from the base with `previous_tree_lost`, as for a pruned snapshot, so the pane opens on **All changes** with the lost-snapshot banner. A move prints one stderr line, `review round N moved: <source> → <source>`, and a base-only move `review round N base changed (<source>)` (ids and sources only, FILES-01). A folder round whose base branch changed in the same folder (it left its own branch for the task branch, measured against the parent's branch) counts as moved too: `start` compares the label of the base it would read now (`folderBaseMoved`), so the base and tree move together; the base commit alone advancing (main gained commits) is not a move, and a folder Refresh keeps its base. An unmoved round on a plain `start` is answered as stored; only `--refresh` re-reads it.
- **A removed worktree is not a move**: when the session's folder no longer exists (`workbenchgit.ScopeMissing`, e.g. after the #535 cleanup) and the open round's own `folder_root` is gone too, the round stays where it was, `start` and `--refresh` answer it unchanged with `place_missing: true`, and the pane shows "The session's worktree was removed — this round stays where it was opened". A new round for such a session reads the workbench folder, as before. When only the agent's last directory inside a still-existing folder is gone (a deleted subfolder), the round keeps refreshing at its own `folder_root` (`tools.ReviewSourceIn`).
- **Envelope (additive)**: `round.source` (`session` | `pr`), `round.branch` (the reviewed branch; "" for a folder round) and `place_missing` (start only, only `true`). Swift `ReviewRoundInfo.source`/`branch`/`isBranchTip` and `ReviewEnvelope.placeMissing` decode them with defaults.
- **Desktop staleness keyed on the diff**: the overview and comment re-placement follow `ReviewRoundInfo.diffKey` (base and tree), so a move that changes only the base regenerates the overview. A comment row records only its tree, so old-side drafts and carried comments are re-placed whenever the model has not seen the round on the same base (every first open, and a Refresh whose base changed). `open()` re-places drafts and carried comments of a moved round as Refresh does; a failure there is the banner "Could not re-place N comments on the new tree: …" and the round still opens with the rows untouched.
- **Identity bar**: a branch-tip round shows `feature/x → main · N files · branch tip, read-only · <place>` whatever the folder is on, never the uncommitted count or the on-main notice; its empty state reads "No commits on feature/x past main." (`ReviewIdentityPresentation.branchLine`/`emptyDescription`).
- **The agent's side reads the same place (#1013)**: `annotate_changes` (`snapshotSessionFolder`) and `tools.SnapshotReviewSession` — the finish check's gate 2 and `workbench review overview --session` — resolve through `ResolveReviewSource` and `ReviewSource.Read` like `review start`: on a branch-tip place a note is checked against and stamped with the tip's tree (a file only in the folder's work tree is refused), and the overview covers the tip against its base, cached under the key the branch round reads; a note refusal there ends with `(task branch <b> at its last commit)`. On a branch-tip place the snapshot also reads whether the folder has changes against its HEAD (`reviewdiff.Repo.Uncommitted`, untracked files included): the tip leaves them out, so gate 2 refuses and `review overview --session` answers an error — `the folder on <default> has uncommitted changes the reviewer does not read (it reads task branch <b> at its last commit) — commit them on <b> or move the folder onto it, then try again` (`ReviewSnapshot.DirtyFolderRefusal`) — even when the tip has nothing to review; and gate 2's left-its-worktree skip does not apply to a tip, which is the session's work wherever the folder is. The tool's description says lines refer to the task branch's last commit while the folder sits on the default branch. `get_review` adds `source` (`session` | `pr`) and `branch` (omitted for a folder round), and a branch round's text says `Reviewed: branch <b> at its last commit, not the folder's work tree`.
- **Not covered**: on a branch-tip round, Show in Finder, go to definition / usages and the read-only preview resolve paths in the session's folder, not in the reviewed tip: a file the folder lacks or holds in another version opens as it is in the folder.

## Big branches (#1025, 2026-11-08)

Owner's report: on a 700-file integration branch Branch review waited minutes for one AI call
and then showed folder chapters with no order of what to read first. Specs:
`docs/superpowers/specs/2026-11-07-big-branch-review-design.md` (business, owner-approved in ask
#591) and `docs/superpowers/specs/2026-11-07-big-branch-review-technical.md` (§ numbers below);
plan `docs/superpowers/plans/2026-11-08-big-branch-review.md`. Phase 1 (Go) is below; the
Desktop (phase 2) reads the map; the reviewer chat (phase 3) is the next section.

- **Map** (`internal/reviewmap`, `watchtower workbench review map --round R | --session S --json`,
  writes nothing, budget `reviewMapBudget` 20 s): chapters in reading order — the agent's
  chapters (`agent:<n>`), lane chapters (`lane:<lane>`, a lane over 400 changed lines split
  `lane:<lane>/<dir>[#N]`), the rest by directory (`dir:<dir>[#N]`, byte-identical to the old
  Swift builder), **Can skip** last (`collapsed`); no `ai:` keys. Each chapter carries its
  level, paths, signals and changed lines; the map lists every lane found (`lanes: [{name,
  title, target_id?, jira_key?}]`) and notes such as `lanes_partial`.
- **Lanes** (§2.1): from the round's `head_sha` (migration 00179, stored by `start`, Refresh and
  a moved round; empty on an older round → no lanes, `lanes_partial`) back to its base, a
  first-parent walk (`FirstParentWalk`, `rev-list --first-parent --parents`) finds lane merges
  by their subjects; a merge whose second parent is in the default branch is a base sync
  (`IsAncestor`) and is skipped. Direct commits on an integration lane go to their subject's tag
  (Jira key, `#N`, plan tag, conventional scope). Per-walk file lists (`CommitFiles`, `log
  --name-only -z`) give each file the lane with the most commits touching it, the others as
  `also`. Titles: a board target on that branch (`db.TargetsByBranches`), a Jira key in the
  branch name, a `#N` tag, else the name. Bounds 2,000 commits / 200 lanes, map budget 20 s;
  past them files fall back to package chapters with `lanes_partial`.
- **Danger** (§2.3): per file from the path, status and diff lines only — `migration_edited`,
  `api_removed`, `test_deleted` (breaking), `migration_added`, `dependency`, `ci`,
  `security_path`, `file_deleted` (significant), `repo:<level>`; a chapter's level is its
  highest file's. **Noise** (§2.2): lock and generated files, `testdata`/fixtures/snapshots/
  golden segments, `.snap`/`.pbxproj`/`.xcodeproj`, binaries, and the repository's own **Can
  skip** globs; never sent to a model.
- **Repository patterns** (§2.4): `.watchtower/review-map.md` in the workbench folder, read under
  the lens-file rules (≤ 65,536 bytes): `## Breaking`, `## Significant`, `## Can skip` headings
  with `- <glob>` lines (`path.Match` per segment, `**` any depth; a glob without `/` matches a
  top-level file only); anything else becomes a note in the map. This repository has its own
  (inventory, guard tests and the prompt defaults breaking; the schema, `internal/tools/**` and
  `cmd/**` significant; the generated schemas, golden and relay protos skippable), checked by
  `TestPatterns_ThisRepositorysFile`.
- **Packing** (§3.1): chapters in reading order, first fit, into batches of at most 2,500 shown
  lines (`MaxBatchLines`; a chapter over it gets a batch of its own, cut by file level then
  path); `collapsed` is never packed and a chapter with no line to show (its files past the
  diff's cap) is described "not shown" without a call. One batch = the one full call
  (`review.overview` v3: chapter descriptions plus summary, coverage, out of scope); more =
  `review.chapters` v1 per batch, then one `review.summary` v1 call over the intent, the map and
  every description, never the diff. Intent items: the session's (numbered first), then one per
  lane ticket with `source: lane`; `IntentHash` covers the session's items only.
- **Budgets** (§3.2): `min(batches, 4)` calls at once, one call `90 s + 60 s × ceil(lines/1000)`,
  summary 2 min, run ceiling `waves × max(call) + summary` capped at 45 min. Chapters not reached
  are `not_started`; a timeout names the budget that cut the call (its own or the ceiling's).
- **Cache** (§3.3): `review_overview_parts` (migration 00179), one row per described chapter
  under `part_hash` = its key, files with their blobs, its own line notes and the prompt id +
  version — no intent; 30-day pruning on write. A Refresh after editing one file redoes only its
  chapter. The assembled overview goes to `review_overviews` under the old key whenever a summary
  exists, with `incomplete: [chapter key]`; the summary never waits for every chapter. A change
  of only Can-skip files is assembled without a call ("Only files that can be skipped
  changed.", every item `not_found`).
- **Stream** (§3.5): `review overview … --json --stream` prints `map`, `waiting`, `tick` (every
  30 s), `chapter` (`cached|ok|failed|not_started`) and `summary` events, then the envelope.
  `--continue`, `--chapter K` (repeatable), `--summary` and `--cached-only` pick what to redo.
  Errors (§3.6): `timeout|provider|parse|cancelled|too_large|busy`, one owner sentence each;
  the provider's text goes to stderr and the envelope's `detail`, never to the log (FILES-01).
- **Lock** (§3.7): every model-calling form holds `<workspace>/locks/review-overview-<project>-<hash
  of the snapshot folder>.lock` for its run (holder `desktop|agent|cli` in the file). Only the
  streamed form waits (up to `LockWaitCap` 50 min, re-reading parts every 5 s and streaming them
  as `cached`), then calls the model only for chapters still undescribed; every other form
  answers `busy` at once.
- **Finish gate** (§4, `internal/tools/workbench_finish_gate.go`): unchanged in what it checks —
  every `source: session` item `done`; lane items never gate, an `incomplete` overview counts,
  and a Can-skip-only change (its overview assembled, every item `not_found`) is refused like any
  other until a handover ask. It finds the overview without the lane map and never runs the model;
  the missing-overview refusal adds "Re-run it; only the missing chapters are redone." and, when
  the session's diff packs into more than one batch, to run the command in the background. Skill
  pack v21 says the same and that `busy` means Branch review is describing the branch — run
  again later, nothing is lost.
- **Review place** (#1013 on main): the session forms of `review map` and `review overview`
  read the session's review place through `tools.SnapshotReviewSession` — on a branch-tip place
  the tip's tree against its base, with the tip's commit as the lane walk's head and the task
  branch as the head branch. The overview refuses a branch-tip place whose folder has
  uncommitted changes (as the finish gate does); the map shows the tip regardless.
- **Contracts**: REVIEW-01 amended (ask #591: `review_overview_parts`, `head_sha`; `review map`
  writes nothing), REVIEW-05 guard lists the map's git reads (`docs/inventory/review.md`).
- **v1 limits**: tech spec §9 — subjects only for lanes, squash-merged lanes, line-based
  `api_removed`, the head branch read at map time, no default branch → `lanes_partial`, NFC
  paths, top-level-only globs without `/`, and a multi-batch summary judging coverage from
  descriptions (the agent can hand over).

## The reviewer beside the diff (#1025 phase 3, 2026-11-08)

Business item 8 and tech spec §6 of `docs/superpowers/specs/2026-11-07-big-branch-review-*.md`; mockup frame 5 in `docs/design/mockups/big-branch-review/`.

- **Panel**: today's agent chat panel (PanelSplit, same toolbar toggle) gets a **Reviewer | Author** switch (`ReviewChatSide`, stored per workbench under `review.chatPanel.<id>.side`, Author at first). Author is the session's Workchat, unchanged; Ask agent switches to it. A test VM without `WorkbenchesViewModel.reviewer` shows no switch.
- **Surface**: `ReviewerSurface` (WatchtowerCore) — `toolAccess .actions(surface: "main")`, `ai query --purpose review.reviewer` (the usage ledger's "Branch review — Reviewer"), the folder reader from the provider's `read_folder` capability (LLMTRANSPORT-01), the owner's chat instructions, `ai query --read-folder-round <round id>`: the CLI reads the open round's recorded `folder_root` (the session's worktree when it has one; for a workbench bound to a repository subfolder, that subfolder inside the worktree; a branch-tip round's folder too), symlink-resolved, and refuses an unknown round or a folder that is gone (exit 2). Owner decision ask #611 replaced Task 13's first shape, a `--read-folder` widened to recorded session worktrees (ask #560); `--read-folder` takes workbench folders only. Copilot (2026-12-26, #3712) and Antigravity (2026-12-27) read it with Watchtower's folder tools. On them, as on Codex, a turn that reads the folder has no write tools and no Quick Connections (`ChatSurfaceSpec.turnToolMode`). Ollama and OpenCode read nothing and their turns run without the folder. Each turn's prompt is `ReviewerMapBrief` (≤ 6,000 characters: chapters in reading order with their level and up to three paths, "Can skip" as a count, the summary, the chapter open in Deep) plus the question; the system prompt says it is not the author.
- **Threads**: migration 00180 `review_reviewer_threads(project_id, branch, conversation_id, created_at)`, PK `(project_id, branch)`, Desktop writer (`ReviewerThreadQueries.ensure`). Since migration 00209 (multi-folder workbench) the key is `(project_id, workbench_folder_id, branch)` and the writer is Go's `chat.reviewer_thread` (its `folder_id` is the reviewed session's folder, absent = the home folder; the context id of a session's folder is `<workbench>:f<folder>:<branch>`). The key is the round's `branch` when set, else the folder's checked-out branch, a detached HEAD `session:<id>` (`ReviewerSurface.threadBranch`). The conversation is `chat_conversations` of context type `review_reviewer`, context id `<workbench>:<branch>`; a trigger deletes it with its row, so a deleted workbench takes its threads. Like code questions, reviewer threads are never mined for ideas, never in the knowledge index and save no knowledge prefix.
- **Send to author** (`ReviewerCenter.send`): one design comment through `ReviewChangesModel.addDesignComment` in the open round; nothing else is written and nothing reaches the session until the owner sends the round. Without an open round the button is off with "Start a round to send". The "Sent to the author as a design comment in round N" line is kept in memory only.
- **Map**: `ReviewerMapInput` is filled by `ReviewChangesModel.reviewerMapInput` from the round's `ReviewMap` (chapters in reading order, level = the map's danger level, paths) and the overview's summary; until the map is in, the pane's chapters with their most serious overview risk.
- **Send guard**: the write checks the round is still open (`ReviewQueries.requireOpenRound`), so a round sent elsewhere after the pane loaded it refuses the comment ("This round was already sent, so it cannot change."); once written, a failed reload is shown and not reported as a failed send. The Sent mark is per answer and round, so another session's round of the branch can still take the same answer.
- **Branch-tip round**: the folder is on another branch, so the panel line says "reads the workbench folder, which is not on <branch>" and the system prompt tells the reviewer its files are not the branch's (Codex reads the round's tip tree with `git show <tree>:<path>`, which works for an origin-only branch too). With Ollama the line says the reviewer answers from the map only.
- **v1 limits**: no **New thread** (one thread per branch for its lifetime; a renamed branch starts a new one); the Sent line does not survive a relaunch; on a branch-tip round Claude's file tools, and the folder tools of Copilot and Antigravity, read the folder's version of a file, not the branch's.
