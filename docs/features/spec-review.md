# Spec review

When an agent files a `review` ask for a spec or a plan, a second, independent reviewer agent reads the document against the conversation that produced it and the workbench folder. It stores a structured, quote-checked result next to the ask. For a session's own spec or plan, the author and the reviewer settle the findings in a hidden loop first, and the owner opens one ask with what is still disputed.

- Contracts SPECREVIEW-01..05: [docs/inventory/spec-review.md](../inventory/spec-review.md). They hold the run's write limits, the quote rules, every exit of the loop and the guard tests; this note does not repeat them.
- What the owner sees: the guide pages [Reviewing a spec or plan](../guide/features/workbench/spec-review.md) and [Discussing a spec review](../guide/features/workbench/spec-review-discuss.md).
- The Desktop screen, the marks, the verdicts and the Discuss threads: [spec-review-desktop.md](spec-review-desktop.md).
- Specs: [reviewer](../superpowers/specs/2026-10-25-spec-review-design.md), [author loop](../superpowers/specs/2026-10-26-spec-review-author-loop-design.md), [open-ended loop, threads and summary](../superpowers/specs/2026-11-08-spec-review-discuss-design.md), [document order, §4](../superpowers/specs/2026-12-10-watchman-checkpoints-design.md).

## Data and writers

Access is in `internal/db/spec_reviews.go` and `internal/db/spec_review_threads.go`.

- `owner_asks.doc_type`: `''` (not a review), `design`, `spec`, `plan`, `other`.
- `spec_reviews`: one row per review ask. `status` is `queued`, `running`, `done`, `failed` or `skipped`, with `reason`, `result`, `provider`, `model`, `doc_sha`, `dropped`, `pid`, `attempt` and the timestamps. The loop columns are `loop` (`''`, `author`, `owner`), `loop_rules`, `round`, `replies`, `open_items`, `ledger` and `loop_end`. Go is the only writer.
- `spec_reviews.findings` is the number of findings when the review **first** finished (`-1` = not known). A re-run never rewrites it: the [agent coach](agent-coach.md) needs the first round's count and a re-run replaces `result`.
- `spec_review_marks(ask_id, item_key, state, body, about, updated_at)`: the owner's mark per item. The Desktop writes them; Watchman writes them with its own answer (`internal/askanswer/answerer.go`). The phone only reads them.
- `spec_review_questions` (`state` `open`, `answered`, `expired`, `gone`; a partial unique index allows one open question per thread) and `spec_review_thread_findings`. Go is the only writer; the Desktop goes through the CLI. Both cascade with the ask.

Every state change is conditional, so a race has one winner:

- `ClaimSpecReview` moves `queued` to `running` under the reviewer's pid. `FinishSpecReview` and `FailSpecReview` act only on a running row of that pid.
- `RelaunchQueuedSpecReview` (the sweep) changes a row only while it is `queued` with `attempt < 3`. `RequeueSpecReview` (the owner's `start`) sets `attempt` back to 1, because the cap of 3 counts automatic launches only.
- `RevealSpecLoop` is the one flip of `loop` from `author` to `owner`. `LeaveSpecLoop` turns a loop with no result yet into a plain review.
- A question closes only `WHERE state = 'open'`; the loser gets `db.ErrQuestionClosed`.

## Filing a review

- `ask_owner` (`internal/tools/workbench_asks.go`) takes `doc_type`. Without one, `specreview.ClassifyDoc` guesses from the path; it never answers `design`. An invalid value is refused, never guessed.
- A `design` is a Markdown file that links a mockup or a layout. It gets no reviewer and no loop, and goes straight to the owner or to Watchman.
- A spec or plan queues its row after the ask's own transaction has committed, then calls the surface's launcher. The launcher never looks at plan limits. The `spec_review` key of the tool result is `queued`, `author_loop` or `skipped: <reason>`.
- `LaunchSpecReview` (`cmd/workbench_spec_review_launch.go`) starts `workbench spec-review run --ask N` detached, in its own session, without the agent-session markers in its environment. Output is appended to `<workspace>/logs/spec-review.log` (0600, never rotated). Tests replace `specReviewExe` so that no test starts a real reviewer.
- The [agent instructions](agent-instructions.md) pack tells agents to pass `doc_type`, to keep a `## Decisions` section in every spec (one line per owner decision with its source) and to answer the reviewer's lines.

### The order design, spec, plan

`docAfterEarlier` (`internal/tools/workbench_doc_order.go`) refuses a later type while an earlier document of the same session waits, and an earlier type while a later one is open.

- Review asks of one session are one document when they share folder and `doc_path`, or are linked by `previous_ask_id`. A hidden ask counts.
- The newest ask of a document that is not withdrawn decides. Open or answered `changes` (by the owner or by Watchman) holds the later types; an approval or a dismissal lets them through. An answer that does not decode is an error.
- The ask being superseded does not count as open, unless the new ask is of a later type.
- `other` documents, withdrawn asks, another session's asks and a caller with no session neither hold nor are held.
- The check runs at the scope step and again in the insert's transaction, so two filings at once cannot both pass.

## The run

`specreview.Run` (`internal/specreview/run.go`) claims the row, builds the inputs, calls the agent once, validates the reply and stores it. A row that is no longer queued is left alone. A review whose ask was withdrawn before the claim fails at once; an ask withdrawn later still gets its result. Any failure after the claim stores `failed` with a one-line reason.

**Inputs** (`BuildInputs`): the document snapshot, the session's conversation trimmed to `MaxConversationRunes`, the answered asks, the target with its comments, the linked spec of a plan, mockups and the style guide when the document talks about screens, the previous round's findings and the closed list. The header says `decisions_section: present|absent` for a spec only; a plan takes its agreements from its spec. A Decisions section is a `## ` heading whose text starts with the word "Decisions" in any case (`isDecisionsHeading`, same rule in Swift `SpecReviewDecisions`).

**Model.** The reviewer uses the provider of the session that filed the ask and the exact model of that session's main conversation (`specReviewSessionConfig`). The model is not normalised to a family alias or moved to a newer one. A session with no model on record uses that provider's strong model; no session means the global default. A transcript that cannot be read fails the review instead of hiding the error. The usage purpose is `workbench.spec_review`.

**Agent** (`specReviewCLIAgent`, `specReviewReadFolder` in `cmd/transport_wiring.go`): the provider reads one folder, `specreview.ReadFolder`: the session's recorded working directory while it exists, else the workbench folder.

- It has none of the owner's MCP servers and none with company data. Claude gets Read, Grep, Glob and LS only; Codex runs in its read-only sandbox; a provider with folder tools gets those tools as its only server.
- Every kind is capped at `MaxTurns` (40) model turns and `RunTimeout` (10 minutes), and runs in its own process group.
- Ollama has no file tools: it answers from the prompt's data and the result says `code_read: false`. On a folder-tools provider `code_read` is true, but the reviewer does not see what git ignores or nested repositories ([adding-a-harness.md](adding-a-harness.md), "Reading a folder").
- A provider that the organization's policy forbids is refused before any client is built (POLICY-03).

**Result.** `Parse` keeps only valid items; the caps are in `internal/specreview/limits.go`. Keys: `summary`, `brief`, `theses`, `idea`, `agreements`, `decided_alone`, `blind_spots`, `checks`, `resolved`, `notes`, `dropped`, `dropped_by`, `code_read`.

- Items have stable keys: a prefix (`ag:`, `th:` and so on) and 12 hex digits of a hash. A thesis is keyed by its kind and normalised text, so its thread survives a re-run.
- `severity` (`blocker`, `major`, `minor`) is kept on differing or missing agreements, items decided alone, blind spots and `concern` checks, and emptied elsewhere. Keys ignore it. Swift reads it as optional.
- An item's chapter is the chapter of its where-quote. A missing agreement or a blind spot without one keeps the chapter the reviewer named when the document has it, else `""` (shown as Other).
- An idea without real quotes is left out. A thesis whose quote is not found is dropped and counted.

## The author loop

`internal/specreview/loop.go`. A spec or plan ask of a Watchtower session, on a surface with a launcher, starts hidden (`loop = 'author'`).

1. The reviewer finishes a round. The Desktop types one line into the author's session: `Spec review of ask #N, round R: K findings to address …` (`asks.SpecReviewLine`, Swift twin, shared fixtures in `internal/asks/testdata/spec_review_lines`).
2. The author reads the open items with the workbench tool `get_spec_review` (keys `ask_id`, `round`, `max_rounds`, `loop`, `status`, `reason`, `items`, `hint`).
3. The author files the document again with `previous_ask_id`, `changes` and `review_replies` (`[{key, reply: fixed|disagree, note}]`). `disagree` needs a note of at most 500 runes. An unknown key is refused.
4. `NextRound` folds the reviewer's verdicts (`resolved`, `disputed`, `open`) and the replies into the next `open_items` and `ledger`. A missing verdict leaves the item open. A missing reply counts as `fixed` in the ledger but is never progress.
5. The loop ends, `loop` becomes `owner` and the ask appears.

Replies are refused, not dropped, when the new ask will not loop or when the owner already has the previous review ("the owner has this review now — wait for their answer"). The hidden ask is open for its author: `get_ask` and `list_asks` return it with `spec_loop`, and the Stop ask guard counts it.

### How it ends

`loop_end` is `settled`, `stalled`, `cap`, `reviewer_failed`, `session_gone`, `timeout` or `owner`.

- **Stalled:** from round 2, a round in which the reviewer resolved none of the author's *explicit* `fixed` replies while something is still open. Round 1 never stalls.
- **Cap:** `MaxLoopRounds` (8) is a fuse, not the normal exit. Rows with `loop_rules = 0` keep their older cap of 3 rounds and no stall (`MaxRoundsFor`).
- **Timeout:** `AuthorTimeout`, 30 minutes from `finished_at`, per round.
- **Session gone** means the ask's session row was deleted. A stopped session can be resumed, so its round waits for the timeout.
- **Owner:** **Show Now** in the app. Open items of a done round become unsettled; a first round with no result leaves the loop and becomes a plain review.

An early exit goes through `Reveal`. A done row uses its own `open_items`; a failed row uses the previous round's, and a fix nobody checked says so instead of "The author did not answer". An item open after an earlier `disagree` keeps that reason. A successful forced retry after an empty first round that failed turns into a plain review; rows with findings or later rounds keep their loop state.

### Guards against drift

`internal/specreview/drift.go` applies to loop rounds under `LoopRulesOpen` only. `NewRefs` is the set of sources (owner lines, answered asks, comments) newer than the previous ask.

- From round 2, and already in round 1 of a loop that follows the owner's **Request changes**, a new finding that is not a blocker is dropped when its where-quote lies wholly in paragraphs that did not change since the previous ask ("on unchanged text"). A quote over several paragraphs counts as changed. A finding whose source quote is in `NewRefs` passes: a document that contradicts what the owner just said is news.
- A new finding with no where-quote passes only as a blocker or with a source in `NewRefs`. A check has no where-quote: it passes when its chapter has a changed paragraph.
- From round 3 a new finding below `major` is dropped, one with no severity included ("minor finding after round 2").
- A finding on the closed list is dropped ("already decided"), also when it is a reworded repeat: same kind and same where-quote. An agreement's status is part of its kind, so dismissing an **As agreed** card never hides a later difference on the same passage.
- The baseline is the previous ask's whole snapshot. Only the prompt's copy is trimmed.

`ClosedList` (`internal/specreview/chain.go`) reads the whole chain of asks linked by `previous_ask_id` (depth 100): ledger items resolved after a `fixed` or missing reply, and every key the owner marked `ok` or `not_useful`. A later `comment` mark on a closed key opens it again. There is no separate "dismissed in a thread" state; the mark is the state.

### After the owner's Request changes

When the owner answered the review `changes`, the author's next filing starts a **new** hidden loop at round 1, under the same conditions. An approval with fixes does not. `SeedOf` opens that round with the owner's items, each with `owner: true`:

- One item per comment of the answer, keyed by the comment's `item_key`, else by an `oc:` key of its body and quote. Kind, text and severity come from the finding behind the key; the owner's comment is the note. An empty comment with no finding behind it is left out.
- Then every finding added from a thread of the previous ask that is not seeded or closed.
- A key marked `ok` or `not_useful` is never seeded. Rows that do not decode become notes of the round instead of disappearing.

### Who sees a hidden ask

`db.AskInSpecLoopSQL` is the one predicate in Go, used by `OwnerAskFilter.ExcludeSpecLoop`, the hub, `sessionstate.Load` and the phone's answer handler. Swift uses `OwnerAskQueries.notInSpecLoop` and `visibleAsk`. The guarded `open` → `answered` update refuses a hidden ask (PROJ-12).

A session with a hidden ask has the state **Spec review** (`sessionstate.StateSpecReview`), between *open ask* and *stopped* in the PROJ-11 order, with the round in its caption. Go and Swift share `internal/sessionstate/testdata/status_cases.json`. It counts as working in the hub's `session_counts`. The session is idle for input when its turn is over, so that the findings line can be typed. Spec: [session state](../superpowers/specs/2026-11-18-session-spec-review-state-design.md).

## The daemon's sweep

`phaseSpecReviewSweep` (`internal/daemon/spec_review_sweep.go`) is the last step of a cycle.

- A `queued` row older than 60 seconds is launched again, at most 3 rows a cycle, and only when `RelaunchQueuedSpecReview` changed the row. After 3 attempts it fails with "could not start".
- A `running` row whose pid is gone, or that started more than `RunTimeout` + 2 minutes ago, fails. An overdue reviewer that is alive first gets SIGTERM to its process group, but only when the pid still leads its group and the process is not younger than `started_at`: a reused pid is never signalled.
- `sweepSpecLoops` ends loops whose session is gone, whose author is silent or whose reviewer failed and was not revealed. `sweepSpecReviewQuestions` closes questions as `gone` or, after `QuestionTimeout` (30 minutes), `expired`. Both run without a launcher.
- **Background AI paused.** A relaunch is background work, so a paused daemon leaves every queued row whole and spends no attempt; the repairs and the loop sweep still run. An admitted relaunch is the unit `review:<ask id>`, and its origin goes to the child through `aiconsent.ChildEnv`. `workbench spec-review run` checks consent again before it claims the row and exits 0 when paused. See [background-ai-consent.md](background-ai-consent.md).

## CLI: `watchtower workbench spec-review`

| Verb | Use |
|---|---|
| `run --ask N` (hidden) | The detached reviewer process. |
| `start --ask N [--force]` | Queue and launch. Exit 3 when one is running, or when the review is finished and `--force` is missing. A failed launch leaves the row queued for the sweep. |
| `show --ask N [--json]` | The row, the marks and the thread findings, from a read-only database. The JSON keys are pinned by `specReviewShowJSON`. |
| `reveal --ask N --reason session_gone\|owner` (hidden) | The Desktop ends a loop: a line it cannot deliver, or **Show Now**. |
| `question`, `add-finding`, `thread-context` | The Desktop's calls for a thread: see [the Desktop note](spec-review-desktop.md#discuss-threads). |

## One answer, three writers

An answer to a review ask carries the owner's marks as comments. `specreview.BuildAnswer` (`internal/specreview/answer.go`) builds it for the phone (`internal/hub/actions/handlers/ask_specreview.go`) and for Watchman (`AnswerMarks`, which writes marks and verdict in one transaction). The Mac builds the same answer in Swift, `SpecReviewAnswer`. The shared fixture `internal/specreview/testdata/answer_marks.json` pins both: change them together.

## Limits

- The findings line is typed by a running Desktop. Without the app a loop ends by the timeout.
- Without a daemon, a queued row whose process died before the claim waits for the owner's **Run reviewer**.
- A lost start can wait a whole cycle, and a cycle cancelled early skips the sweep.
- The phone has one status line per review (`specReviewLines` in `internal/hub/slices/sources/owner_ask.go`, Swift twin `SpecReviewLines`): no findings screen, no threads, no marks of its own.
- `--read-folder-ask N` exists so that `--read-folder` does not accept every folder a session ever recorded: it takes exactly the folder of one spec or plan review. Do not merge the two flags. Branch review does the same with `--read-folder-round`.
