# Watchman — learning, profiles and the backtest

`internal/watchman` reads the owner's own decisions in a workbench into a precedent index, builds a rule profile per category and a sleep window, and measures how often the twin would have decided the same. All of it is per workbench and off until the owner starts learning or hands a session over. Part of [watchman.md](watchman.md). Contracts WATCHMAN-03, 05, 06 in [docs/inventory/watchman.md](../inventory/watchman.md).

Learning and the backtest never act: no ask is answered, no permission decided, no review written, no session typed into (WATCHMAN-06).

Spec: `docs/superpowers/specs/2026-11-16-watchman-design.md` §§8, 9, 11.

## Data

Categories are fixed: `design`, `scope`, `ux_text`, `tests`, `review_code`, `review_doc`, `permission`, `finish`.

- `watchman_workbenches`: one row per workbench Watchman is on for. `estimated_decisions` is taken at start (the progress denominator), `unlabelled` counts decisions that got no category, `learned_through` is set when every source finished its backfill.
- `watchman_precedents`: one decision (`source`, `source_key`, `category`, `situation`, `choice`, `owner_words`, `decided_at`, `weight`, `is_decision`, `parked`). UNIQUE over workbench, source and key, as a commit hash or PR number repeats across repositories; an upsert never moves a row to another workbench. `watchman_fts` (FTS5, porter) follows it by triggers.
- `watchman_cursors`: per workbench and source an opaque cursor `hi|lo`. New rows past `hi` come first, then the backfill older than `lo`, newest first.
- `watchman_skipped_keys`: decisions that got no category, so a lookback does not offer them again.
- `watchman_profile`: a text per category plus the key `sleep_window`, with `pinned` and `version`.
- `watchman_backtests`, `watchman_backtest_rows`: a run and its rows per category.

Situations and owner words are redacted (`Redact`: known secret shapes, bearer tokens, words that look like tokens) and clipped to 2048 runes (`SituationLimit`) before storage.

## Sources

The list is closed (WATCHMAN-03) and workbench-only: no Slack, mail, calendar or meetings. An automation's asks and sessions are left out everywhere.

| Source | Reads | Category |
|---|---|---|
| `ask` | answered owner asks. A review without questions is a `review_doc` decision (the verdict, the comments as words). A question or check ask goes to the labeller. Dismissed, open and withdrawn asks are left out | by label, or `review_doc` |
| `review` | comments of a sent diff review, each round's outcome, an undone hunk (weight 2), a decided review lesson | `review_code` |
| `spec` | the owner's marks on spec review findings | `review_doc` |
| `permission` | prompts the owner allowed or denied; not pending, expired or answered in the terminal, and none of a session being deleted (PROJ-17) | `permission` |
| `turn` | the owner's lines in agent sessions, with the agent text just before as the situation. Needs Agent analytics on the workbench | by label |
| `git` | the owner's commits that rewrite paths an agent commit changed in the 7 days before, and merged pull requests. Home folder only | `tests`, `finish` |
| `journal` | twin decisions the owner judged: **OK** gives the twin's choice (weight 1), a correction gives the owner's words (weight 3). An item without feedback and a correction without text are skipped | the item's |

- **A review with questions** (verdict-optional, or a spec or plan review with questions) is stored as a question precedent with `parked` set: it can be retrieved, and the backtest leaves it out, because the twin parks both shapes.
- The other sources leave out what the twin wrote. The owner's later answer to a parked or handed item, and owner-first and superseded items, are learned as his.
- The owner's commits are those authored by the folder's `user.email` (any author when none is set) without an agent trailer.
- A row that cannot be read (corrupt JSON, no `decided_at`) is skipped, logged by id and counted (`SkipCounter`). The cursor moves past it.
- When the backfill has drained, `git` and `turn` set `lo` to `end`, so a finished source reads only new rows. The `turn` cursor also keeps the last turn read of older sessions active within 24 h (`|<mark>,…`), so a new line in an older session is not missed.
- **A mark of a turn names its entry**, `<sid>:<idx>:<entry id>` (`#<idx>` for an entry with no usable id), and the id counts. Indexes move when a feed is rebuilt or an update shows fewer entries (#4271); no turn is skipped and none is learned twice. When the id is gone the session is read again; a precedent is stored once per entry id. A mark of an older version holds the index alone, so its session is read again. A turn already learned or refused keeps what it has and is not labelled again (`WatchmanKnownKeys`).

### A chat the harness reads itself (OpenCode)

- Its feed can come back rebuilt with the same entries at other indexes; the marks follow the entry id. A turn that an export recovers before the marked entry is not learned.
- A feed read only in part (`instructions.ErrPartialFeed`) teaches nothing in that run: a missing agent text would pair the owner's words with the wrong situation. Its mark stays, and the other sessions go on.
- It is read once a run until it is whole or 24 h after its last activity. After that it is given up as an unreadable session.
- A run that ends while a transcript is read says nothing about that transcript: the cursor stays and the next run reads it.

## Learning

`watchman.Learn` walks each source in batches of 50. Precedents without a category go to the labeller (`NewLLMLabeler`, up to 20 per call, JSON validated in Go). A decision without a valid category is counted as `unlabelled` and its key is marked skipped.

- One transaction writes a batch, its skipped keys, the counter and the new cursor, so an interrupted pass resumes without duplicates.
- A budget and `LearnOptions.Proceed` are checked between batches; a pass can overrun by one batch.
- **Flags.** The labeller also returns `decision` and `parked`. An owner turn that answers no agent question, and an item Watchman would park, stay retrievable but are never backtested. Permission rows get `parked` in Go from the hard-limit table ([watchman-limits.md](watchman-limits.md)). Unset flags (NULL) count as a candidate.
- **Relabel pass.** Precedents stored without flags are flagged once, after the sources. It sets only the flags, never the category. While `relabel_pending` is above 0 the workbench counts as learning, and the backtest waits.
- `Estimate` makes no model call. It gives `decisions`, `need_labels` and `tokens` (about 350 per labelled item, 12 owner turns assumed per session).

## Profiles and the sleep window

Both are rebuilt weekly (`phaseWatchmanProfile`).

- **Profile** (`BuildProfiles`): for a category with at least 5 precedents, one strong-tier call over the newest 60 returns at most 20 rules of at most 300 runes. A pinned entry is never replaced.
- **Sleep window** (`UpdateSleepWindow`, `HH:MM-HH:MM`): the median start and end of the longest gap between the owner's actions in each night (20:00 to 12:00 local) of the last 28 days, from his agent sessions and commits. Fewer than 7 active days give none. It uses wall-clock times, so DST neither shifts nor stretches a gap. Nothing is gated by it today.

## The decision (`watchman.Decide`)

- It retrieves up to 8 precedents decided strictly before `DecidedBefore` and not in `Exclude`, asks the strong tier and validates the reply. Precedent ids must be among the retrieved ones.
- The choice must be one of the options (`OfferedOption`): an exact match, else the single option equal in another case, returned in the option's spelling. None, or several equal ones, is `ErrChoiceNotOffered`.
- Mapping a choice onto an ask (`internal/watchmanact/answer_map.go`) refuses a reply that equals several options in another case (`errUnmappable`); it is never stored as "Other". On a multi-choice question a comma list is refused only when every part names an option and one is ambiguous; a part that names no option makes the reply free text.
- The item and the precedents go in as one JSON object between `<data>` and `</data>`. `json.Marshal` escapes `<` and `>`, so no text closes the fence.
- The contract fact travels apart (`Item.Fact`): only the model reads it, never the labeller or the precedent search.
- `Decide` writes nothing and never reads `watchman_profile`. The caller passes the profile and instructions (`LiveContext` for a live item).
- `handoff = owner_only` is for a step that needs the owner's own hands. The twin never claims such an action as done and adds no unasked work to a status report.

## The backtest (`watchman.Backtest`)

- **Hidden items.** Per category the newest 30 candidates (`HiddenPerCategory`) are hidden. The profile is rebuilt from the 60 precedents before the oldest hidden one, and only owner instructions older than that are passed. A stored or pinned profile is never used: it may be younger than the decisions.
- **Not measured**: a review round's outcome, an undone hunk and the git items, whose situation gives the answer away. So `review_code` is measured on review comments only.
- **Grades** (`watchman.judge`): `same`, `acceptable` (another reasonable path), `bad` (the owner would have to undo it). A matching choice on a fixed-option item is `same` with no judge call; an unusable twin reply (`ErrBadReply`) is `bad` with none. An ask with several questions is graded per question. A grade the judge leaves out is `bad` but never "bad while sure"; a reply with no grades is retried once, then the run fails.
- **Rubric**: a recommended or reasonable other path is `acceptable` unless it is irreversible and contradicts the situation. Versions, cheap reversible CI actions and work order are never `bad` alone.
- **Handoffs**: every `owner_only` item goes to the judge. Justified: counted as `handed` and left out of the score. Unjustified: one `bad` decision for the whole item, never bad while sure.
- **Row**: `agree` (same), `acceptable`, `bad`, `wrong_high` (bad while confidence was high), `handed`. `baseline` (always giving the owner's most common choice) and `rec_baseline` (the owner picked the recommended option) are for information.
- **Status**: `strong` when at most 5 % are bad and `wrong_high` is 0; else `weak`. `not_measured` with fewer than 30 hidden or fewer than 20 scored decisions (`MinScored`). The verdict is `go` with at least 3 strong categories including `permission`, `design` or `scope`, else `stop`. The verdict is for information: it does not gate handing a session over.
- **Runs**: it takes `<workspace>/watchman.lock` itself (`ErrBusy`), closes a leftover `running` row as `interrupted`, writes progress after each item, and marks the run `failed` on an error with the partial rows kept. Only a learned workbench is backtested.
- **Report**: `<workspace>/watchman/backtest-<id>-<start unix>.jsonl`, one line per hidden item with the grades and the judge's reasons, redacted, each at most 200 runes, no situation or answer. A report failure never fails the run.

## Daemon

- **The learner** (`startWatchmanLearner`) runs beside the sync loop: at start, on every Watchman wake and on each cycle's nudge. It learns each workbench still learning to the end, then its relabel pass, under `<workspace>/watchman/learn-<id>.lock` (`watchman.TryLearnLock`; a held lock skips the workbench). A failing workbench is retried on the next cycle, the others go on. A finished workbench nudges the twin. Its label calls run outside the cycle's AI worker pool, one at a time.
- `phaseWatchmanLearn` reads new rows of learned workbenches each cycle, with one shared 5-minute budget. Cursors carry the rest.
- `phaseWatchmanBacktest` never runs in the daemon process: for at most one due workbench per cycle it starts a detached `watchtower watchman backtest --workbench N` with output in `watchman-backtest.log`. Due means learned, no finished run for a week (`last_watchman_backtest_<id>.txt`, manual runs count) and no launch in 24 h (`last_watchman_backtest_launched_<id>.txt`).
- `phaseWatchmanProfile` keeps `last_watchman_profile.txt`, and `last_watchman_profile_failed.txt` for a retry a day later. A cancelled cycle writes neither.
- Logs carry ids and counts, never text.

**Background AI consent** ([background-ai-consent.md](background-ai-consent.md), BGAI-01). While it is paused none of these phases runs. The learner reads it before each workbench and between batches. The backtest child carries the phase's origin (`aiconsent.ChildEnv`).

## CLI

`watchman learn --start`, `profile set|unpin` and `backtest` are owner verbs, refused under an AI agent's markers. All take `--workbench N` and `--json`.

- `watchman learn`: the estimate. `--start` turns Watchman and Agent analytics on, runs one pass of up to 5 min under the learn lock, then wakes the daemon, whose learner goes on. With the lock held it writes nothing and says `incomplete`.
- `watchman profile`: entries and the sleep window. `profile set --key K --text-file F` pins an entry, `profile unpin --key K` lets the weekly rebuild replace it.
- `watchman backtest [--force]`: `--force` skips the learned and relabel checks. A held lock gives `{"ok":false,"error":"busy"}`.
- `watchman status`: learning progress or the estimate (null when counting commits took over 3 s), per-source state, sleep window, backtests, the arming and the mode. A `running` row without the lock is shown `interrupted`.

`watchman learn` and `watchman backtest` are model commands (`model_commands.json`); the Desktop starts them with owner origin (`CLIRunnerProtocol.captureModel`).

## Prompts

All run on both providers: `watchman.label` (light), `watchman.profile`, `watchman.decide` and `watchman.judge` (strong).

## Desktop

The workbench's Watchman section shows one learning line (**Start learning** with its estimate, **Run backtest**, **Running…**, **Retry**), and `Sorting earlier decisions: N left` while the relabel pass runs. The table per category is printed only by the CLI. `WatchmanStatus` decodes `watchman status --json`; the keys are pinned by `TestWatchmanStatus_JSONKeysPinned`, which writes the fixture the Swift test reads (`internal/watchman/testdata/status.json`, a Go and Swift dual path).

## Limits

- Backtests before and after a change of what is hidden can be compared per category only, not item by item.
- The backtest reruns weekly, not after each morning's feedback.
- The sleep window treats the night's 20:00 and 12:00 edges as actions, so for an owner with few actions it leans to the edges.
- An agent's commit is known only by its `Co-Authored-By` trailer (`harness.CommitCoAuthor`). Without it the commit looks like the owner's, and a merge an agent made may count as the owner's.
- A row committed behind a source's `hi` mark by a late writer is missed (the git source reads 30 days behind `hi` again, so it is not). A spec mark edited after the answer is not read again.
- Handover asks carry no mark in the database, so the labeller may file them elsewhere and `finish` can be thin.
- `unlabelled` can be too high when the CLI and the daemon overlap. It is a display figure only.
