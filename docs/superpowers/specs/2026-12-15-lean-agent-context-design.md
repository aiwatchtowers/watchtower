# Lean agent context: a short workbench skill core and the guide on demand

**Target:** #3123. **Status:** approved (ask #2677); delivery changed on 2026-12-21 (ask #2736).

> **Superseded in part (ask #2736).** While this work was on its umbrella, main shipped its own on-demand mechanism: `load_skill` with `section` (#3174, `2026-12-17-workbench-skill-on-demand-design.md`). The owner chose to keep one mechanism: this spec's short core, delivered through main's. So the `workbench_guide` tool, the `internal/workbenchguide` package and the `topic:<name>` analytics target below were not shipped; the topics are sections of `internal/devpack/workbenchguide/watchtower-workbench.md`, and the pack is v32. The core budget (14,000 characters), the hard rules in the core, the shorter tool descriptions and the schema guard stand as written. What shipped is described under "Lean core" in `docs/features/workbench.md`.

## Why

The 7-day transcript analysis behind target #508 attributes about 19% of Claude Code spend in this workbench to instructions. About 9% is skills that Claude Code re-injects after every compaction, and about 14% is tooling (tool schemas, ToolSearch loads, lists). Nearly all of the cost comes from cache reads and cache writes of that text, not from model output.

Watchtower's own share of that text is in root sessions only (subagents get neither the skills nor the workbench MCP):

| Piece | Size today (chars) | When it is paid |
| --- | ---: | --- |
| `watchtower-workbench` SKILL.md (pack v29) | 34,290 bytes (34,054 characters) | on invoke, then re-injected after every compaction |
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
| Folder rules | 1,283 | condensed | — |
| Working a target | 1,550 | condensed | — |
| Asking the owner | 8,164 | levels (Chat/Quick/Full), the ask-guard modes, when to ask, what not to ask, collect decisions, after filing, the answer, `ask #<id>` naming, **and the review rules agents need often, in short form:** the design → spec → plan order, the spec review author loop (wait for the findings line, `get_spec_review`, fix or disagree, re-round with `previous_ask_id` + `review_replies`), a re-round after every revision | `asks`: the long wording of the loop (refusals, the 3-round and 30-minute ends, `spec_loop` state), the owner's review-thread question, withdraw rules, raised-from-chat |
| Decisions | 380 | condensed | — |
| Review rounds | 1,898 | one line: before you hand work back, and when a `Review round #N` line arrives, read topic `review-rounds` | `review-rounds` (verbatim, with the Watchman merge rule, decision #219) |
| Finishing a session | 3,700 | when to finish, "the work is the whole ticket", the finish check, and "read topic `finishing` before you call `finish_session`" | `finishing`: the overview check, cleanup steps, the summary format |
| Images | 776 | one line: when the owner shared an image, read topic `images` | `images` (verbatim) |
| Keeping the board in step with git | 2,485 | the heading (cited by `workbench check`), the start/merge rules and "when the hook reports drift, read topic `git`" | `git`: partial merges, `done_but_unmerged`, `stale` |
| Blocked, Board language, Your replies, Rules | 3,190 | condensed (Rules kept as hard rules) | — |

The text that moves is moved word for word, so the guards that pin it keep pinning the same sentences (see "Guard tests").

What breaks if an agent skips a topic, and what catches it:
- `finishing` — `finish_session` already refuses without the overview and with open leaves, and its refusal names the command (finish check). A skipped topic is caught by the server, not left to the agent.
- `asks` — the core keeps the review order and the loop's steps, and `ask_owner` refuses a wrong order or a reply sent at the wrong time. Only the rare cases (a review-thread question, a withdrawn ask, raised-from-chat) depend on the topic. Each arrives as a typed line or a refusal, and the core tells the agent to read `asks` when one comes.
- `review-rounds` — the trigger is the typed `Review round #N` line, and the core tells the agent to read the topic on that line.
- `git` — the Stop hook hands the agent its drift list and points at the topic.
- `setup`, `images` — rare. A miss costs one wrong step that the owner sees on the board.

`watchtower-flow` (6,966 chars) stays as it is. Its sections are pinned verbatim against v8, and nearly all of it is used on every planned feature (specs, groups, plans, comments). The only section that could move, "Running a plan" (1,130 chars), would save about 3% of what the core cut saves.

### 2. The guide is served by the workbench MCP server

A new read tool `workbench_guide` on the workbench MCP server returns one topic: `{topic}` → `{topic, text}`. Without a topic, or with an unknown one, it returns the list of topics with a one-line "read it when" for each. The topic texts are Markdown files embedded in a new package `internal/workbenchguide` (`//go:embed topics/*.md`). Both `internal/tools` and the devpack tests can import that package; `internal/tools` cannot import `internal/devpack`.

Why MCP and not files beside SKILL.md:
- The skill installer handles one SKILL.md per skill: sidecar digest, drift detection, owner edits, overlays, the Codex copy, the cleanup judge and the remove path. More files would mean reworking all of these.
- The text comes from the binary that serves the session, so the guide always matches it, and Codex sessions get the same text through the same server.
- Whatever an agent read from the guide is not re-injected after compaction. Only the core is.

This adds one tool to the set. It does not merge or drop tools (ask #2673 forbids only that). Owner check: question 1 of the review.

### 3. Shorter tool descriptions

These edit only `Description` strings and `jsonschema` property descriptions. Names, parameters, types and the required lists do not change.
- `workbench_id` (on 19 tools, 197 chars each) becomes about 90 chars: "The workbench id (list_workbenches); omit it in a workbench session or a chat bound to a workbench."
- The ten longest tool descriptions and the longest property descriptions (`ask_owner`, `update_target`, `search_knowledge`, `create_targets`, `propose_tuning_edit`, `annotate_changes`, `start_session`, `suggest_workbench_folder`, `list_coach_proposals`, `finish_session`) lose the guidance the skill already teaches. A description keeps what the tool does, its limits and its refusals.
- Goal: from 42.3k to about 30k description chars (−25%).
- Outcome: the goal was not met. The descriptions went from 43,401 to 34,326 chars over 75 tools, counting the two tools added meanwhile (decision #226): the rest is facts found nowhere else (limits, refusals, the meaning of fields and enum values).
- Chat-surface rule: a tool mounted in a chat bound to a workbench keeps its hard facts in its own text, because that chat never loads the core or the guide. Only methodology may lean on them.

### 4. Pack version and upgrade

- The core becomes pack v30. `testdata/watchtower-workbench-v29.md` and `v29CoreSHA256` are added, so an unedited v29 copy is upgraded and an edited one is kept (DEV-04, the same path as v10…v28).
- Outcome: the agent bus took v30 on main first, so the lean core shipped as pack **v31**, and main's v30 text joined the adopt list too (`testdata/watchtower-workbench-v30.md`, `v30CoreSHA256`). To stay within the budget with v30's "Other agents of this workbench" section, the bus explanation moved to an `agents` topic, its hard rules staying in the core. The long Blocked and Board language text moved to the `blocked` and `board-language` topics; after review their hard rules stay condensed in the core, as §1 approved (a decision is an `ask_owner`, never a comment; `blocked` only when nothing on the target can proceed; the board in the session's language, keys and plan references exactly as they are, nothing translated or rewritten). Other core wording was trimmed to make room, no hard rule dropped. The core measured 13,989 characters (runes) after the merge and its review round.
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

Durable numbers come from Watchtower's own agent analytics, which do not depend on the temporary `tokcat.py`:
- `agent_log_context_parts`: the skills and MCP bytes of each session's first call.
- compaction rows with `pre_tokens`/`post_tokens`.
- tool events by name with `result_bytes` and `error_class`.

The owner reads the context and compaction figures through `get_agent_report`. It does not give `workbench_guide` counts per topic: its `top_sources` are the 10 largest sources by tokens, and its context analysis is not measured for Codex sessions. Per-topic and per-session guide counts come from a query over `agent_log_events` (`kind = 'tool'`, the `workbench_guide` tool, `target` = `topic:<name>`, logged for Claude Code and Codex alike), grouped by `target` and `session_uuid`.

**Behaviour check (does it still work).** Compare two weeks of root workbench sessions, the one before the release and the one after:
1. `workbench_guide` calls per topic and per session (the `agent_log_events` query above), which shows that the topics are read.
2. `finish_session` refusals per finished session.
3. ask-guard Stop bounces per session.
4. `ask_owner` refusals for review order or loop timing.

A rise in 2–4 by more than half against the week before marks a regression. The fix is to move the topic's trigger text back into the core. The comparison is written to the target as its done summary.

After the release (the installed app serves the old binary until then, and a repo-built CLI must not touch the live database), one real workbench session runs on the new core through a manual `/compact`, files a spec review and finishes. Its JSONL transcript must show `workbench_guide` reads before `finish_session` and after the findings line. `agent_log_events` can order the tool calls but stores the findings line as a bare `owner_turn` (AGENTLOG-01), and `get_agent_session` gives totals only, so neither proves the second part. A follow-up target on the board tracks the run.

Before (first measurement on 2026-12-15): core 34,290 bytes (34,054 characters), flow 6,966, workbench `tools/list` 68,938 JSON (42,325 description chars over 73 tools; 43,401 over the 75 tools once `workbench_guide` and `set_cache_folder` count, the like-for-like baseline for the 34,326 after).

After: the same three numbers from the built binary and the shipped files, put in the PR body. The weekly effect is estimated as Δchars × compactions per week (from the #508 analysis) plus Δ description chars × ToolSearch loads. Agent analytics on the week after the release confirm it (skills bytes per session, ToolSearch result bytes). `tokcat.py`, if it still exists, is only a cross-check.

## Guard tests

Each grep hit that reads the touched text, whether it fails, and how it is fixed. The rule throughout: no assertion is dropped. A phrase that moves is then checked in `core + guide` (the text the agent can reach), and a phrase that must stay in the core stays checked there.

| Test | Fails? | Fix |
| --- | --- | --- |
| `workbench_test.go` `TestProjectSkillTeachesEveryProjectTool` | no (tools stay named in the core) | — |
| `TestProjectSkillTeachesEveryFlow` | yes, for `empty description`, `Set up this Watchtower workbench`, `Only after the owner agrees`, `previous_ask_id … changes`, `## Setup` | reads `core + flow + guide`, and the core must still name topic `setup` |
| `TestWorkbenchSkill_AsksReplaceDocuments`, `…AskingTheOwnerTeachesLevelsAndDiscipline`, `…TeachesTheSpecReviewAuthorLoop`, `…TeachesAnswerReviewQuestion`, `…V27_DecisionWithLongContext`, `…V29_DesignSpecPlanOrder` | partly (loop, thread, order and re-round phrases move to `asks`) | each moved phrase is checked in core+guide; the level, guard-mode and naming phrases stay core-only |
| `…TeachesFinishingASession`, `…FinishingSectionNamesTheCleanupStep`, `…TeachesTheBigBranchOverview` | yes | checked in core "Finishing" + topic `finishing` |
| `…ApprovedReviewRoundMeansFinish` | yes | checked in topic `review-rounds` |
| `…TeachesBoardColumns`, `…TeachesSetSessionTarget`, `…TeachesTheMultiFolderBench`, `…WatchmanMergeRule`, `…V26_GistOfAReplyInBold`, `…InProgressFromTheFirstPrompt` | no (Rules, Working a target and Replies stay, condensed); `…WatchmanMergeRule` reads `core + guide` since the rule moved to `review-rounds` (decision #219) | re-run; any phrase that came from the Tools section moves to its one-line tool family |
| `…UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne` | no | add the v29 fixture |
| `workbench_flow_skill_test.go` `TestWorkbenchSkill_CoreSectionsUnchangedFromV8` | yes (Setup, Images, git move) | compare v8's section with the same heading in the core **or** the guide topic it moved to, still byte for byte; the "methodology lives in the preset" negatives stay on the core |
| `TestWorkbenchSkill_FolderRulesAndConditionalChecks` | the `Tools` "`in_review` (the work is being reviewed)" phrase is at risk | the tool-family line keeps that phrase |
| `TestFlowSkill_*` | no | — |
| `workbench_skill_tools_test.go` `TestWorkbenchSkill_NamesOnlyCurrentToolsAndServer` | yes, until `workbench_guide` is listed | list it in the Tools section |
| `workbench_methodology_test.go` `TestShippedCoreDigestsAreTheFixtures` | yes | add `v29CoreSHA256` and the fixture |
| `workbench_group_prompt_test.go`, `cleanup_judge_test.go`, `skill_symlink_test.go`, `overlay_test.go`, `codex_install_test.go` | no (they read the shipped bytes, whatever they are) | re-run |
| `cmd/workbench_check_test.go` (cites "Keeping the board in step with git") | no (the core keeps the heading) | — |
| `cmd/workbench_brief_method_test.go`, `cmd/workbench_preset_install_test.go`, `cmd/integrate_overlays_test.go`, `internal/sessioncleanup/ignored_test.go`, `internal/tuning/tools_skills_test.go` | no (version-agnostic) | re-run |
| `internal/tools/workbench_asks_test.go` (line ~208: every `ask_owner` property description `Equal`; ~215: the whole `ask_owner` description `Equal`) | yes, for each shortened text | the pinned strings are replaced by the new text in the same `Equal` form, no `Contains` relaxation |
| `internal/tools/registry_workbench_test.go` (~440–475: `Applied immediately`, `this session`, `this session's folder`, the chat copy's `records a proposal`) | yes, if a shortened text loses those phrases | every shortened text keeps them; the `chatWording` replacer depends on them |
| `internal/tools/chat_workbench_test.go` (~258: `a chat bound to a workbench` in each workbench-tool description) | yes, if `workbench_id`'s wording drops it | the new `workbench_id` text keeps "a chat bound to a workbench" |
| `internal/tools/knowledge_test.go` (~121: `search_knowledge` carries `kb.MediaReaderLine`) | no | the line stays in the description |
| `internal/devpack/workbench_media_skill_test.go` (the core carries `kb.MediaReaderLine`) | no | the core's `search_knowledge` tool line keeps the reader line |
| `internal/tools/confluence_page_test.go` (~158–160) | no (Confluence tools are not on the workbench surface's cut list) | — |

The inventory (`docs/inventory/dev-surface.md` DEV-04 and the tool list, `docs/inventory/workbench.md`) gets a dated note: a new read tool and pack v30, no guard relaxed or renamed.

## Delivery

An umbrella branch `feature/3123-lean-agent-context` off main. Each task gets its own branch off the umbrella and is merged into it locally after the local CI run, as the owner's target procedure (returned by `update_target` for #3123) says. One PR goes from the umbrella into main.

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
- The core keeps the review order and the author loop in short form; only their rare cases go to the guide. — spec review round 1
- Delivery: umbrella `feature/3123-lean-agent-context`, one PR into main. — the owner's target procedure that `update_target` returned when #3123 went `in_progress` ("each target in its own worktree, branch off the umbrella; merge into the umbrella locally; one PR from the umbrella into main"); not covered by ask #2673
- The measurement uses agent analytics, not `tokcat.py`. — spec review round 1
