# Lean agent context — plan

**Spec:** `docs/superpowers/specs/2026-12-15-lean-agent-context-design.md` (approved, ask #2677)
**Target:** #3123
**Note (2026-12-21, ask #2736):** the `workbench_guide` tool and the `internal/workbenchguide` package of Tasks 1 and 2 were replaced by main's `load_skill` `section` (#3174) before the merge; see the spec's superseding note.
**Umbrella:** `feature/3123-lean-agent-context` off `main`. Each task has its own branch off the umbrella, created in its own worktree. It is merged into the umbrella locally after its review. The full local CI gate runs once on each task branch before that merge, and once on the umbrella before the single PR into `main`.

Every implementer and reviewer brief carries:
- `docs/review/review-rules.md` (Go sections),
- the spec's "Guard tests" table,
- the rule "no assertion is dropped, renamed or relaxed to `Contains` where it was `Equal`".

Inner loop only per task: `go test ./internal/<pkg>`, plus `go test ./cmd -run '<named tests>'` where a task names them, and `make lint-diff`. Go only, no Swift.

## Task 1 — `internal/workbenchguide` and the `workbench_guide` tool

**Depends on:** none.

Files:
- new `internal/workbenchguide/guide.go`, `guide_test.go`
- new `internal/workbenchguide/topics/{setup,asks,review-rounds,finishing,images,git}.md`
- new `internal/tools/workbench_guide.go`, `workbench_guide_test.go`
- `internal/tools/workbenches.go` (register in `workbenchTools`)
- `cmd/actions_registry_test.go` (add `workbench_guide` to `pinProjectSurface`'s workbench list; the surface is session-only, so it does not join the chat list)
- `internal/mcp/workbench_test.go` (~line 165: the workbench tool count goes from 26 to 27, and `workbench_guide` is named in the listed set)
- `internal/agentlog/claude_tools.go` and `claude_tools_test.go` (the topic of a `workbench_guide` call, see step 6)
- new `internal/devpack/testdata/watchtower-workbench-v29.md` (a copy of today's shipped SKILL.md, next to v8…v28) and new `internal/devpack/workbench_guide_verbatim_test.go`

**Why session-only.** Chats bound to a workbench never load the skill. Chat children run with `--setting-sources ""`, so no project skill loads; `internal/chat/claudeai_test.go` pins that flag. Every topic is also about a session-only tool: `finish_session`, `annotate_changes`, `get_spec_review`, `answer_review_question` and the Stop hook's drift. A chat has nothing to read a topic for.

Steps:
1. Fill each topic with the text the spec's table moves out of the v29 core, **verbatim** from `internal/devpack/workbenchskill/watchtower-workbench/SKILL.md`. Each topic file starts with its section heading as in v29 (`## Setup`, `## Images`, `## Keeping the board in step with git` for `git`, and so on), so the v8 guards can compare by heading.
   - `asks` keeps only the long wording the spec lists: the refusals, the 3-round and 30-minute ends, the `spec_loop` state, the review-thread question, withdraw rules and raised-from-chat. Its heading is `## Asking the owner — details`.
   - `finishing` holds the overview check, the cleanup steps and the summary format.
   - `git` holds partial merges, `done_but_unmerged` and `stale`.
   - The core is not edited in this task.
2. `workbenchguide` API:
   - `Topics() []Topic` (`Name`, `When` — one line "read it when", `Text`), in a fixed order.
   - `Lookup(name) (Topic, bool)`.
   - `//go:embed topics/*.md`. `When` lives in a Go table next to the names. A test checks that every embedded file has a table entry, and every table entry has a file.
3. Tool `workbench_guide`:
   - `Access: AccessRead`, `Surfaces: sessionToolSurfaces` (workbench sessions only, no `workbench_id`).
   - Args: `{topic?: string}`. A known topic returns `{topic, text}`. An empty or unknown topic returns `{topics: [{topic, when}], note}`. The note names the unknown topic, and the call is not an error.
   - Description of at most 300 chars.
4. Tests:
   - `TestWorkbenchGuide_ReturnsTopicText`
   - `TestWorkbenchGuide_UnknownTopicListsTopics`
   - `TestWorkbenchGuide_EmptyTopicListsTopics`
   - `TestTopics_EveryFileHasAnEntryAndBack`
   - `TestWorkbenchGuide_TopicsAreVerbatimFromV29`, in `internal/devpack` (it imports `workbenchguide` and reads its own `testdata/watchtower-workbench-v29.md`; no test reads another package's testdata): each topic's paragraphs appear byte for byte in the fixture.
   - `cmd` `-run 'TestActionsRegistry|TestPinProjectSurface'`, or the test names that hold `pinProjectSurface`.
   - `go test ./internal/mcp ./internal/agentlog ./internal/devpack ./internal/workbenchguide ./internal/tools`.
5. Failure paths: the tool reads only embedded data. No disk, no DB and no network are touched, so a host close or a restart in the middle loses nothing. The test is that the tool works with a nil `*db.DB` (`TestWorkbenchGuide_NeedsNoDatabase`).
6. Analytics see the topic. `toolTarget` records a `workbench_guide` call as `topic:<name>` when `workbenchguide.Lookup` knows the name, and as `""` otherwise. The topic names are a fixed enum, so AGENTLOG-01 (no content) holds. No parser-version bump is needed: no old row has this tool. Test: `TestToolTarget_WorkbenchGuideTopic` covers a known topic, an unknown topic with the `SENTINEL` text, which must not leak, and both server spellings.

## Task 2 — core v30 and the guard repairs

**Depends on:** Task 1. The guards read `core + guide`, so the topics must exist.

Files:
- `internal/devpack/workbenchskill/watchtower-workbench/SKILL.md` (v30)
- `internal/devpack/methodology.go` (`v29CoreSHA256`, and the adopt match in `adoptShippedSingleFile`)
- `internal/devpack/workbench.go` (the pack version constant, if one is there)
- the devpack tests named in the spec's "Guard tests" table

Steps:
1. Rewrite the core per the spec's section table:
   - Move nothing that is not in a Task 1 topic.
   - Add the trigger lines (`read topic <x> with workbench_guide when …`).
   - In the Tools section, list `workbench_guide` in the `- \`a\` / \`b\` —` form.
   - Keep `` `in_review` (the work is being reviewed) ``, `kb.MediaReaderLine` and the "Keeping the board in step with git" heading.
   - Keep the short author loop and the design → spec → plan order in "Asking the owner".
   - Bump `x-watchtower-pack` to v30. Target size ≤ 14,000 chars.
2. Add `v29CoreSHA256`, the sha256 of the fixture from Task 1. Extend the `adoptShippedSingleFile` match and the `TestShippedCoreDigestsAreTheFixtures` map. Add v29 to `TestWorkbenchSkill_UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne`.
3. Add a guard helper `reachable() string = core + "\n" + every topic text` in the devpack test package, which imports `workbenchguide`. Repair each test in the spec's table as written there:
   - A moved phrase is checked in `reachable()`.
   - A core-only phrase stays checked in the core.
   - `TestWorkbenchSkill_CoreSectionsUnchangedFromV8` compares v8's section with the same heading in the core or in the topic.
4. New tests:
   - `TestWorkbenchSkill_CoreNamesEveryGuideTopic`: every `workbenchguide.Topics()` name appears in the core next to `workbench_guide`.
   - `TestWorkbenchSkill_CoreKeepsHardRules`: Rules, the ask levels, the `ask #<id>` naming, the board-in-step heading, the short author loop and the design/spec/plan order are in the core.
   - `TestWorkbenchSkill_CoreSizeBudget`: core ≤ 14,000 chars.
5. Run: `go test ./internal/devpack ./internal/workbenchguide ./internal/sessioncleanup ./internal/tuning`, and `go test ./cmd -run 'TestWorkbenchCheck|TestIntegrateOverlays|TestWorkbenchBriefMethod|TestWorkbenchPresetInstall'`.
6. Failure paths, all on the existing installer path with existing tests and the v29 fixture added:
   - An owner-edited v29 copy is kept (DEV-04).
   - An install killed in the middle leaves either the old file or a complete new file with its sidecar; `TestInstallWorkbench_AdoptsTheShippedSingleFileWithoutASidecar` covers v29.
   - Writers, as the spec lists them: the installer, the overlay re-render, the owner. A hand edit wins.

## Task 3 — shorter tool descriptions

**Depends on:** Task 2, merged into the umbrella. The branch is cut from the umbrella after that merge.

**Who keeps each hint.** The core and the descriptions must not both drop the same hint, so the order is fixed:
- Task 2 drops parameter detail from the core's Tools section only where the tool's description or its property descriptions on main carry it. The Task 2 brief lists each dropped Tools line with the description that carries it.
- Task 3 cuts a description sentence only if the same rule is reachable in `core + guide` after Task 2. A sentence that is reachable nowhere else stays.
- The Task 3 commit message carries a table: the cut sentence, then where it lives now (a core section or a topic). The task reviewer checks every row against the v30 core and the topics.

Files:
- `internal/tools/workbenches.go` (the `workbench_id` text, ~line 106)
- the files of `ask_owner`, `update_target`, `search_knowledge`, `create_targets`, `propose_tuning_edit`, `annotate_changes`, `start_session`, `suggest_workbench_folder`, `list_coach_proposals`, `finish_session`
- the pin tests the spec names

Steps:
1. `workbench_id` becomes "The workbench id (list_workbenches); omit it in a workbench session or a chat bound to a workbench."
2. Cut guidance the skill already teaches from the ten descriptions and their longest property descriptions. Keep:
   - what the tool does, its limits and refusals,
   - `Applied immediately.`, `this session`, `this session's folder` (the `chatWording` replacer and `registry_workbench_test`),
   - `a chat bound to a workbench` (`chat_workbench_test`),
   - `kb.MediaReaderLine` on `search_knowledge`.
3. A scratch measuring script, which is not committed, dumps `tools/list` of `watchtower mcp --workbench` built from the branch and sums the description chars. Goal: ≤ 30,000 (from 42,325).
4. Pin tests: `workbench_asks_test.go` keeps `Equal` on the new strings. The others listed in the spec run unchanged. Run `go test ./internal/tools` and `go test ./cmd -run 'TestActionsRegistry'`.
5. Failure paths: strings only. Names, schemas and required lists do not change, so no client-side contract moves. `TestToolSchemasUnchanged` is new. It compares names, property names, types and required lists against a golden file. The golden file is made in the first commit of Task 3, on the umbrella head that already holds Task 1 and `workbench_guide`, before any description edit. Each later commit is checked against it unchanged, and regenerating it inside Task 3 is not allowed.

## Task 4 — docs, inventory and the measurement

**Depends on:** Tasks 1–3. The order is 1 → 2 → 3 → 4, with no parallel lane: Task 2 needs Task 1's topics, Task 3 needs Task 2's core, and Task 3's golden file needs Task 1's tool.

Files: `docs/features/workbench.md`, `docs/features/README.md` (the summary line), `docs/inventory/dev-surface.md`, `docs/inventory/workbench.md`.

Steps:
1. `workbench.md`: a "Lean core and the guide" part covering the topics, the trigger lines, `workbench_guide`, pack v30, and why MCP and not extra files.
2. Inventory: a dated note on the new read tool and pack v30, saying no guard was relaxed or renamed.
3. Measurement table for the PR body: core, flow and `tools/list` description chars, before and after.
4. The manual check from the spec, after the release (it needs the released binary): one workbench session on the new core runs `/compact`, files a spec review and finishes. Its JSONL transcript must show `load_skill` calls with a `section` before `finish_session` and after the findings line (`agent_log_events` keeps the findings line as a bare `owner_turn`, `get_agent_session` has totals only). A follow-up target tracks it; the result goes into the done summary of #3123.
5. After the release, the behaviour check. It compares the week before with the week after through `get_agent_report` and the `agent_log_events` rows of root workbench sessions, on four numbers:
   1. `load_skill` calls with a `section`, per section and per session, read from the session transcripts (the analytics rows do not keep the section).
   2. `finish_session` refusals (`outcome = error`) per finished session.
   3. ask-guard Stop bounces per session.
   4. `ask_owner` refusals for review order or loop timing.

   A rise in 2, 3 or 4 of more than half (×1.5) against the week before is a regression. The fix is a follow-up target that moves the trigger text of the topic in question back into the core. The four numbers, and the follow-up if there is one, go into the done summary of #3123.

## Gate and delivery

- Each task: the review (Claude reviewer + `codex-review` in parallel), then the full local CI jobs of `.github/workflows/*.yml` on the task branch, then `git merge` into the umbrella.
- The umbrella: the full gate once more, then one PR into `main`. Merge it after the review converges and CI is green.
