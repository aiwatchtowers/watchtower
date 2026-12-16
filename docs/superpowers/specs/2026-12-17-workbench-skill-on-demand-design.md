# Workbench skill: a short body, rare sections on demand

**Target:** #3174 (owner approved the idea in ask #2706). **Research:** #3169 (compaction section).

## Problem

Every client folder gets `watchtower-workbench/SKILL.md` (34 290 bytes, pack v29) and
`watchtower-flow/SKILL.md` (6 966 bytes). After every compaction Claude Code puts the
body of each invoked skill back into the context, so a long session pays ~10k tokens
per compaction for the workbench skill alone, most of it for sections a session rarely
needs (setup, the annotated tool list, the spec review loop, review rounds, the git
drift rules, images).

## Design

1. **The body keeps what almost every session needs:** the intro, the folder rules,
   working a target, asking the owner (levels, when/what not to ask, collecting
   decisions, after filing, the answer, withdraw, board status), decisions, finishing a
   session (cleanup included), blocked, board language, your replies, rules. Text that
   stays is not reworded.
2. **Rare sections move out verbatim** into embedded Markdown parts
   (`internal/devpack/workbenchguide/<topic>.md`, each starting with the section's
   original `## ` heading):

   | topic | what moves | bytes |
   |---|---|---|
   | `tools` | the annotated Tools list (every entry, as today) | ~7 100 |
   | `setup` | Setup | ~2 000 |
   | `review-loops` | from Asking the owner: design → spec → plan order, the spec/plan author loop, a question from the owner's review thread, a review re-round, withdrawn means withdrawn, raised from chat | ~4 000 |
   | `review-rounds` | Review rounds | ~1 900 |
   | `git` | Keeping the board in step with git | ~2 500 |
   | `images` | Images | ~780 |

3. **The body points at each part where its trigger is:** a `## Tools` section with the
   MCP prefix, "every tool's description carries its arguments" and the bare names of all
   workbench tools; one line per moved section saying when to read it (the first-run
   prompt or an empty description → `setup`; a `Spec review of ask #N` /
   `Owner's thread on spec review` line, a design/spec/plan order or a refused re-round →
   `review-loops`; a `Review round #N sent/approved` line → `review-rounds`; a Stop-hook
   drift list → `git`; an image from the owner → `images`). A short `## Board and git`
   section keeps the two rules every session uses: start → `in_progress` + `branch`,
   after a merge → `done`.
4. **Delivery: a new read-only MCP tool `workbench_guide(topic)`** on the workbench
   server (Claude Code and Codex alike): returns `{topic, text}` from the binary's
   embedded part; an unknown topic is a validation error that lists the topics. No
   install change: the folder still gets one `SKILL.md`, the parts live in the binary
   that serves the MCP server, so the part always matches the installed skill's version
   (the same binary writes both).
5. **Pack v30** for the core skill. DEV-04 upgrade as always: an unedited v1..v29 copy is
   replaced, an edited one is kept (it keeps its full old text and still works).
6. **Stop hook text** (`cmd/workbench_check.go` `stopHookReason`) names
   `workbench_guide` topic `git` instead of the skill's section.
7. **`watchtower-flow` stays as is.** 7 KB, its sections are guarded verbatim against v8
   and every one is used when a feature or plan runs; cutting it saves <2 KB.

**Expected size:** body ~17 000 bytes (from 34 290, about −50 %).

## Failure modes

- **MCP server not connected / old server:** the tools are already unusable then (the
  whole skill is MCP); `workbench_guide` adds no new dependency. A server older than the
  skill cannot happen — the same binary installs the skill and serves the MCP.
- **The agent never reads a part it needs:** the body names the trigger lines verbatim
  (the lines Watchtower types in), and the typed lines themselves already carry the next
  tool (`get_spec_review`, `get_review`). Test: every pointer in the body names an
  existing topic, every topic is named by a pointer.
- **Edited old copy in a folder:** keeps its full text (DEV-04), unaffected.
- **Writers:** only the binary (embedded, read-only); no data written, no race.

## Guard tests

Every phrase a guard checks stays in the skill as delivered (body ∪ parts), word for
word. The guards that read a moved section change **only their source**: they read the
body for what stays, and the named part for what moved, with the same assertions. This
is the owner decision asked for in the review (CLAUDE.md: a phrase leaving the body).

| guard | falls? | change |
|---|---|---|
| `TestWorkbenchSkill_NamesOnlyCurrentToolsAndServer` | yes (entries leave the body's Tools) | parses the `tools` part; plus: the body's Tools names every workbench tool |
| `TestProjectSkillTeachesEveryProjectTool`, `…TeachesSetSessionTarget`, `…TeachesAnswerReviewQuestion`, `…TeachesTheMultiFolderBench`, `…AsksReplaceDocuments` (tool-entry phrases) | yes | the tool-entry phrases read from `tools` |
| `TestWorkbenchSkill_CoreSectionsUnchangedFromV8` (Setup, Images, git) | yes | the same verbatim equality against the part; Blocked, Board language stay in the body |
| `TestProjectSkillTeachesEveryFlow` (setup phrases) | yes for "Only after the owner agrees" | reads `setup` |
| `TestWorkbenchSkill_TeachesTheSpecReviewAuthorLoop`, `…V29_DesignSpecPlanOrder`, `…AskingTheOwnerTeachesLevelsAndDiscipline` (withdrawn, raised from chat) | yes | the moved bullets read from `review-loops`; the rest from the body |
| `TestWorkbenchSkill_ApprovedReviewRoundMeansFinish`, `…WatchmanMergeRule` | yes | read `review-rounds` |
| `TestFlowSkill_SpecReviewRules`, `TestWorkbenchSkill_FolderRulesAndConditionalChecks` | only the `in_review` Tools entry | that one phrase from `tools` |
| `TestSkillText_NamesBothToolSpellings` (pasted image phrase) | yes | reads `images` |
| `TestProjectSkillShipsWithMarkerAndName` | yes (v29 → v30) | marker v30, `testdata/watchtower-workbench-v29.md` added |
| `TestWorkbenchSkill_UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne` (DEV-04) | no | runs over v1..v29 |
| `cmd/workbench_check_test.go` stop-hook reason | yes | expects the `workbench_guide` topic `git` |
| `TestInstallCodex_SkillBytesEqualClaudeCopy`, group prompt, finishing, cleanup, replies, folder rules, board columns, decisions | no | — |

New tests: every topic serves its embedded text; an unknown topic is refused with the
list; body ∪ parts holds each v29 section's text (nothing lost); every body pointer names
a topic and every topic is pointed at; the body is at most 18 000 bytes.

## Decisions

- Delivery through an MCP tool, not supporting files in the skill folder — ask #2706 / the parent session's brief ("отдаются по запросу через MCP").
- Guards keep their assertions, only their source moves to the part — this review.
- `watchtower-flow` is not cut — this review.
