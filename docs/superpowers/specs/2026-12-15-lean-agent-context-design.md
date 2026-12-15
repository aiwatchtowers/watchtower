# Lean agent context: a short workbench skill core and the guide on demand

**Target:** #3123. **Status:** draft for the owner's review.

## Why

The 7-day transcript analysis behind target #508 attributes about 19% of Claude Code spend in this workbench to instructions. About 9% (about $470 a week) is skills that Claude Code re-injects after every compaction (1413 compactions that week), and about 14% is tooling (tool schemas, ToolSearch loads, lists). Nearly all of the cost comes from cache reads and cache writes of that text, not from model output.

Watchtower's own share of that text is in root sessions only (subagents get neither the skills nor the workbench MCP):

| Piece | Size today (chars) | When it is paid |
| --- | ---: | --- |
| `watchtower-workbench` SKILL.md (pack v29) | 34,290 | on invoke, then re-injected after every compaction |
| `watchtower-flow` SKILL.md | 6,966 | the same |
| workbench MCP tools (73 tools, `tools/list` of `watchtower mcp --workbench`) | 68,938 JSON, of which 21,404 tool descriptions and 20,921 property descriptions | each ToolSearch load of a tool |
| SessionStart brief (also on compact) | varies | each start and compaction (out of scope, ask #2673) |

## Scope

Product only (ask #2673). No change to the repository's CLAUDE.md, memory or superpowers. The SessionStart/compact hook stays as it is. Tools are not merged or dropped; only their descriptions get shorter.

## Design

### 1. The core skill keeps only what every turn needs

`watchtower-workbench` SKILL.md becomes a core of about 12–14k chars (from 34k): the rules an agent must follow at any moment without looking anything up. The detail used only at a particular step moves into **guide topics**, which the agent reads right before that step.

Per section:

| Section today | Chars | Core keeps | Moves to guide topic |
| --- | ---: | --- | --- |
| intro | ~1,100 | all, lightly trimmed | — |
| Tools | 7,140 | one line per tool family, every tool named in the `- \`a\` / \`b\` — …` form (the tool's own description carries the parameters) | — (schemas already carry it) |
| Setup | 2,005 | one line: on the setup prompt or an empty description, read topic `setup` | `setup` (verbatim) |
| Folder rules | 1,283 | all | — |
| Working a target | 1,550 | all | — |
| Asking the owner | 8,164 | levels (Chat/Quick/Full), the ask-guard modes, when to ask, what not to ask, collect decisions, after filing, the answer, `ask #<id>` naming | `asks`: the design/spec/plan order, the spec review author loop, the owner's review-thread question, re-rounds, withdraw rules, raised-from-chat |
| Decisions | 380 | all | — |
| Review rounds | 1,898 | one line: before you hand work back, and when a `Review round #N` line arrives, read topic `review-rounds` | `review-rounds` (verbatim) |
| Finishing a session | 3,700 | when to finish, "the work is the whole ticket", the finish check, and "read topic `finishing` before you call `finish_session`" | `finishing`: the overview check, cleanup steps, the summary format |
| Images | 776 | one line: when the owner shared an image, read topic `images` | `images` (verbatim) |
| Keeping the board in step with git | 2,485 | the heading (cited by `workbench check`), the start/merge rules and "when the hook reports drift, read topic `git`" | `git`: partial merges, `done_but_unmerged`, `stale` |
| Blocked, Board language, Your replies, Rules | 3,190 | all | — |

The text that moves is moved word for word, so the guards that pin it keep pinning the same sentences (see "Guard tests").

`watchtower-flow` (6,966 chars) stays as it is: its sections are pinned verbatim against v8, and cutting it would save little.

### 2. The guide is served by the workbench MCP server

A new read tool `workbench_guide` on the workbench MCP server returns one topic: `{topic}` → `{topic, text}`. Without a topic, or with an unknown one, it returns the list of topics with a one-line "read it when" for each. The topic texts are Markdown files embedded in a new package `internal/workbenchguide` (`//go:embed topics/*.md`). Both `internal/tools` and the devpack tests can import that package; `internal/tools` cannot import `internal/devpack`.

Why MCP and not files beside SKILL.md:
- The skill installer handles one SKILL.md per skill: sidecar digest, drift detection, owner edits, overlays, the Codex copy, the cleanup judge and the remove path. More files would mean reworking all of these.
- The text comes from the binary that serves the session, so the guide always matches it, and Codex sessions get the same text through the same server.
- Whatever an agent read from the guide is not re-injected after compaction. Only the core is.

This adds one tool to the set. It does not merge or drop tools (ask #2673 forbids only that). Owner check: question 1 of the review.

### 3. Shorter tool descriptions

These edit only `Description` strings and `jsonschema` property descriptions. Names, parameters, types and the required lists do not change.
- `workbench_id` (on 19 tools, 197 chars each) becomes about 70 chars: "The workbench id (list_workbenches); omit in a workbench session or a bound chat."
- The ten longest tool descriptions and the longest property descriptions (`ask_owner`, `update_target`, `search_knowledge`, `create_targets`, `propose_tuning_edit`, `annotate_changes`, `start_session`, `suggest_workbench_folder`, `list_coach_proposals`, `finish_session`) lose the guidance the skill already teaches. A description keeps what the tool does, its limits and its refusals.
- Goal: from 42.3k to about 30k description chars (−25%).

### 4. Pack version and upgrade

- The core becomes pack v30. `testdata/watchtower-workbench-v29.md` and `v29CoreSHA256` are added, so an unedited v29 copy is upgraded and an edited one is kept (DEV-04, the same path as v10…v28).
- The flow preset does not change.
- Overlays are rendered after the frontmatter as before, so nothing changes for them.

## Failures

| Case | What happens | Test |
| --- | --- | --- |
| The MCP server is down when the agent needs a topic | The core still holds every hard rule (Rules, asks, board), and the agent says the guide failed. Nothing is lost that a down server does not already break (every board tool is MCP). | `TestWorkbenchSkill_CoreKeepsHardRules` (core-only phrases) |
| Unknown topic | The tool returns the topic list, not an error. | `TestWorkbenchGuide_UnknownTopicListsTopics` |
| Compaction | Claude Code re-injects the core; guide text from before is gone. The core's trigger lines say which topic to read before which step. | `TestWorkbenchSkill_CoreNamesEveryGuideTopic` (every topic named in the core with its trigger, every embedded topic reachable) |
| Owner-edited v29 copy and the new binary | The copy is kept (drift). The guide tool works and only repeats text the copy already has. | existing `TestWorkbenchSkill_UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne` with the v29 fixture |
| Install killed mid-write | Unchanged installer path: same sidecar and adopt rules, one file. | existing `TestInstallWorkbench_AdoptsTheShippedSingleFileWithoutASidecar` with v29 |
| A topic text drifts from the core's wording | Caught by the verbatim guards, which read core and guide. | the guards below |

**Writers of the same data.** SKILL.md has the same writers as today: the installer (integrate, workbench setup), the overlay re-render on a coach Accept or Rollback, and the owner by hand. The existing DEV-04 rules decide a race: a hand-edited copy wins, and the installer writes only its own unedited copy. The guide text has a single writer, the build. It is read-only at run time.

## Measurement

Before (measured on 2026-12-15): core 34,290 chars, flow 6,966, workbench `tools/list` 68,938 JSON (42,325 description chars).

After: the same three numbers from the built binary and the shipped files, put in the PR body. The weekly effect is estimated as Δchars × 1413 compactions (the #508 week) plus Δ description chars × ToolSearch loads, both priced like the #508 analysis (`tokcat.py` method). A rerun of `tokcat.py` on the week after the release confirms it.

## Guard tests

Each grep hit that reads the touched text, whether it fails, and how it is fixed. The rule throughout: no assertion is dropped. A phrase that moves is then checked in `core + guide` (the text the agent can reach), and a phrase that must stay in the core stays checked there.

| Test | Fails? | Fix |
| --- | --- | --- |
| `workbench_test.go` `TestProjectSkillTeachesEveryProjectTool` | no (tools stay named in the core) | — |
| `TestProjectSkillTeachesEveryFlow` | yes, for `empty description`, `Set up this Watchtower workbench`, `Only after the owner agrees`, `previous_ask_id … changes`, `## Setup` | reads `core + flow + guide`, and the core must still name topic `setup` |
| `TestWorkbenchSkill_AsksReplaceDocuments`, `…AskingTheOwnerTeachesLevelsAndDiscipline`, `…TeachesTheSpecReviewAuthorLoop`, `…TeachesAnswerReviewQuestion`, `…V27_DecisionWithLongContext`, `…V29_DesignSpecPlanOrder` | partly (loop, thread, order and re-round phrases move to `asks`) | each moved phrase is checked in core+guide; the level, guard-mode and naming phrases stay core-only |
| `…TeachesFinishingASession`, `…FinishingSectionNamesTheCleanupStep`, `…TeachesTheBigBranchOverview` | yes | checked in core "Finishing" + topic `finishing` |
| `…ApprovedReviewRoundMeansFinish` | yes | checked in topic `review-rounds` |
| `…TeachesBoardColumns`, `…TeachesSetSessionTarget`, `…TeachesTheMultiFolderBench`, `…WatchmanMergeRule`, `…V26_GistOfAReplyInBold`, `…InProgressFromTheFirstPrompt` | no (Rules, Working a target and Replies stay) | re-run; any phrase that came from the Tools section moves to its one-line tool family |
| `…UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne` | no | add the v29 fixture |
| `workbench_flow_skill_test.go` `TestWorkbenchSkill_CoreSectionsUnchangedFromV8` | yes (Setup, Images, git move) | compare v8's section with the same heading in the core **or** the guide topic it moved to, still byte for byte; the "methodology lives in the preset" negatives stay on the core |
| `TestWorkbenchSkill_FolderRulesAndConditionalChecks` | the `Tools` "`in_review` (the work is being reviewed)" phrase is at risk | the tool-family line keeps that phrase |
| `TestFlowSkill_*` | no | — |
| `workbench_skill_tools_test.go` `TestWorkbenchSkill_NamesOnlyCurrentToolsAndServer` | yes, until `workbench_guide` is listed | list it in the Tools section |
| `workbench_methodology_test.go` `TestShippedCoreDigestsAreTheFixtures` | yes | add `v29CoreSHA256` and the fixture |
| `workbench_media_skill_test.go` | to check: reads the reader line for AI-described images | moved phrase checked in core+guide |
| `workbench_group_prompt_test.go`, `cleanup_judge_test.go`, `skill_symlink_test.go`, `overlay_test.go`, `codex_install_test.go` | no (they read the shipped bytes, whatever they are) | re-run |
| `cmd/workbench_check_test.go` (cites "Keeping the board in step with git") | no (the core keeps the heading) | — |
| `cmd/workbench_brief_method_test.go`, `cmd/workbench_preset_install_test.go`, `cmd/integrate_overlays_test.go`, `internal/sessioncleanup/ignored_test.go`, `internal/tuning/tools_skills_test.go` | no (version-agnostic) | re-run |
| `internal/tools/*_test.go` description pins | to check per tool in the plan | a test that pins a removed sentence is updated only where the sentence was guidance; refusal wording stays |

The inventory (`docs/inventory/dev-surface.md` DEV-04 and the tool list, `docs/inventory/workbench.md`) gets a dated note: a new read tool and pack v30, no guard relaxed or renamed.

## Tasks (for the plan)

1. `internal/workbenchguide` with its topics (moved text) and `workbench_guide` in `internal/tools`, with tests.
2. Core v30 SKILL.md, the v29 fixture and digest, and the guard repairs above.
3. Shorter tool descriptions and their pin tests.
4. Docs (`docs/features/workbench.md`, inventory notes) and the before/after measurement in the PR.

## Decisions

- Scope is product only: the skills, the hook and the workbench MCP. — ask #2673
- Skills become a short core plus parts on demand, and the guard tests are repaired. — ask #2673
- The SessionStart/compact hook stays as it is. — ask #2673
- Tools are not merged or dropped; only descriptions change. — ask #2673
- The on-demand parts come from an MCP read tool, not from files beside SKILL.md. — this spec, owner check in the review
- `watchtower-flow` stays unchanged. — this spec, owner check in the review
