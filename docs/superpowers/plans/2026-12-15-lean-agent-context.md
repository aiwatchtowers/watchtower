# Lean agent context — plan

**Spec:** `docs/superpowers/specs/2026-12-15-lean-agent-context-design.md` (approved, ask #2677)
**Target:** #3123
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
   - `TestTopics_TextIsVerbatimFromV29`: each topic's paragraphs appear byte for byte in `testdata/watchtower-workbench-v29.md`. Task 1 adds that fixture, a copy of today's shipped SKILL.md.
   - `cmd` `-run 'TestActionsRegistry|TestPinProjectSurface'`, or the test names that hold `pinProjectSurface`.
5. Failure paths: the tool reads only embedded data. No disk, no DB and no network are touched, so a host close or a restart in the middle loses nothing. The test is that the tool works with a nil `*db.DB` (`TestWorkbenchGuide_NeedsNoDatabase`).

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

**Depends on:** none. It can run in parallel with Task 1. It touches only `internal/tools`; Task 1's files in `internal/tools` are new, and its one-line edit in `workbenches.go` is the `workbenchTools` list, away from line 106. Any conflict is a trivial one at umbrella merge.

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
5. Failure paths: strings only. Names, schemas and required lists do not change, so no client-side contract moves. `TestToolSchemasUnchanged` is new: it compares names, property names, types and required lists against a golden file made from main before the edit.

## Task 4 — docs, inventory and the measurement

**Depends on:** Tasks 1–3.

Files: `docs/features/workbench.md`, `docs/features/README.md` (the summary line), `docs/inventory/dev-surface.md`, `docs/inventory/workbench.md`.

Steps:
1. `workbench.md`: a "Lean core and the guide" part covering the topics, the trigger lines, `workbench_guide`, pack v30, and why MCP and not extra files.
2. Inventory: a dated note on the new read tool and pack v30, saying no guard was relaxed or renamed.
3. Measurement table for the PR body: core, flow and `tools/list` description chars, before and after.
4. The manual check from the spec: one workbench session on the new core runs `/compact`, files a spec review and finishes. The agent session report (`get_agent_session`) must show `workbench_guide` reads before `finish_session` and after the findings line. The run is recorded in the PR body.
5. After the release, the behaviour check: compare the week before and the week after through `get_agent_report`. The result is written as the done summary of #3123.

## Gate and delivery

- Each task: the review (Claude reviewer + `codex-review` in parallel), then the full local CI jobs of `.github/workflows/*.yml` on the task branch, then `git merge` into the umbrella.
- The umbrella: the full gate once more, then one PR into `main`. Merge it after the review converges and CI is green.
