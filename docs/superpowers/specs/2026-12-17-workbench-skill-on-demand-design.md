# Workbench skill: a short body, rare sections on demand

**Target:** #3174 (owner approved the idea in ask #2706). **Research:** #3169 (compaction section).

## Problem

Every client folder gets `watchtower-workbench/SKILL.md` (34 290 bytes, pack v29) and
`watchtower-flow/SKILL.md` (6 966 bytes). After every compaction Claude Code puts the
body of each invoked skill back into the context, so a long session pays ~9k tokens per
compaction for the workbench skill alone, part of it for sections a session rarely
needs: setup, the full tool reference, the design/spec/plan review rules, the git drift
rules, images.

## Design

1. **The body keeps what most sessions use, word for word:** the intro, the folder
   rules, working a target, asking the owner (levels; when and what not to ask;
   collecting decisions; after filing; the answer; withdraw; board status), decisions,
   **review rounds** (whole), finishing a session (cleanup and the overview included),
   blocked, board language, your replies, rules.
2. **Rare sections move out verbatim** into one embedded file,
   `internal/devpack/workbenchguide/watchtower-workbench.md` (not installed into
   folders), each under its own `## ` heading:

   | section | what moves | body before → after |
   |---|---|---|
   | `Tool reference` | today's annotated Tools list, every entry as is | 7 140 → ~2 600 |
   | `Setup` | Setup | 2 005 → ~300 |
   | `Design, spec and plan reviews` | from Asking the owner: the design → spec → plan order, the spec/plan author loop, a question from the owner's review thread, a review re-round, withdrawn means withdrawn, raised from chat | ~4 000 → ~350 |
   | `Keeping the board in step with git` | the whole section | 2 485 → ~600 |
   | `Images` | Images | 776 → ~150 |

3. **The body's `## Tools` keeps a "when" hint for every tool** (finding da:ac38b6843c80):
   one line per tool, its name and a few words on when to call it (e.g.
   "`get_spec_review` — read the reviewer's findings when the findings line arrives");
   the arguments come from each tool's own MCP description, which already carries them,
   and the full annotated text is the `Tool reference` section.
4. **Each moved section has a pointer in the body at the moment it is needed, on a step
   the agent takes itself or on the line Watchtower types in** (findings da:f4013ee44dd3,
   bs:20feb7dabfee): "before you file a review with `doc_type` design, spec or plan,
   **and whenever a `Spec review of ask #N` or `Owner's thread on spec review` line
   arrives**, `ask_owner` refuses a document for its order or a round without `changes`,
   or an ask carries `origin: chat`, load `Design, spec and plan reviews`" — a section
   loaded before a compaction may be gone after it (it was a tool result), so the pointer
   fires again on each arriving line, not only before filing; "on the
   first-run prompt or an empty description, load `Setup`"; "when the Stop hook lists
   drift, load `Keeping the board in step with git`"; "when the owner shared an image for
   a target, load `Images`". A short `## Board and git` section keeps the two rules every
   session uses: start → `in_progress` + `branch`; after a merge → `done`. The review
   rounds stay whole in the body: they are frequent (the same finding).
5. **Delivery through the existing `load_skill`, with a new optional `section`**
   (finding ag:d07be64bde7e). `load_skill` is already mounted on every `watchtower mcp`
   server — the workbench session's, Claude Code's and Codex's alike (`internal/mcp`
   registers it through `tools.DependentReadTools` whatever the mode, "the tool set must
   not vary between sessions"). The change:
   - `section` given → the text of that `## ` heading, from the heading to the next `## `.
   - `name: watchtower-workbench` with a `section` → the section from the embedded
     guide file first, then from the embedded body; it is served even when the server
     has no skills directory. Without `section` the name behaves as today.
   - Any other skill with a `section` → that section of its body (persona skills).
   - An unknown section → a validation error listing the skill's sections.
   - The tool's description and argument schema say so (finding bs:d9eab7f4c211):
     "Load one skill by name … pass `section` for only the part under that `## `
     heading; the `watchtower-workbench` skill names the sections to load this way",
     and `section` is in the schema with its own description.
   `get_skill` is not used: it is the tuning coach's read (an edit budget, the coach
   environment, the owner's skill files) and is not about delivering instructions.
6. **No new tool, no new permission** (findings bs:26a8db0cf606, bs:375922f8dfda): the
   DEV-06 tool list does not change; `load_skill` stays a pure read
   (`AccessRead`, no row written); the folder's Claude Code settings do not change (the
   agent already calls `load_skill` and the other workbench reads); Codex runs the server
   with `default_tools_approval_mode="approve"`.
7. **Pack v31** for the core skill (main's agent bus, #2965, shipped v30 while this branch was open). DEV-04 upgrade as always: an unedited v1..v30 copy is
   replaced, an edited one is kept and keeps working with its full old text.
8. **Stop hook text** (`cmd/workbench_check.go` `stopHookReason`) says
   `(update_target; load_skill watchtower-workbench, section "Keeping the board in step with git")`.
9. **`watchtower-flow` stays as is.** 7 KB; its sections are guarded verbatim against v8
   and each one is used whenever a feature or a plan runs; cutting it saves < 2 KB.

**Size (measured on the branch):** body 26 398 bytes (from v30's 37 519, −30 %; before the agent bus
landed it was 23 474 from v29's 34 290). The agent bus's "Other agents of this workbench" stays in the
body: `TestWorkbenchSkill_TeachesChannelsAndClaims` reads it there. Keeping the review rounds and the tool hints in the body (ask #2708)
costs the rest of the −50 % goal; a later cut is possible if the owner wants it.

## Contracts in `docs/inventory` (findings ag:095cfc566cbc, ck:124eec368bfa)

- **DEV-04** (`dev-surface.md`, `workbench.md` "follows DEV-04"): unchanged rule; the
  skill goes v30 → v31, a changelog line in `dev-surface.md`.
- **DEV-06** (`dev-surface.md`, the workbench surface's tool list): no tool added or
  removed; `load_skill`'s entry (slice 2b, `internal/tools/skills.go`, AccessRead) gains
  "an optional `section`; `watchtower-workbench` sections come from the binary" in a
  changelog line.
- **workbench.md install section** ("the install writes two skills into `.claude/skills`
  and `.agents/skills`"): unchanged — still one `SKILL.md` per skill; the guide file is
  never written into a folder; the version note says v31.
- **Codex copy** (`TestInstallCodex_SkillBytesEqualClaudeCopy`, `workbench.md` "the same
  bytes"): unchanged, the same file.

## What changes for an agent (finding ck:fba4c15c38c5)

An agent used to have the full tool notes and the spec review rules in context from the
start; now it has the tool hints and a pointer, and loads the rules on the step that
needs them. The risk: it skips the pointer. Mitigations: the pointers sit on steps the
agent takes itself (filing the review, the first prompt, the Stop hook's list) and on
  every line Watchtower types in for a review (findings, owner's thread), so a section
  lost to a compaction is loaded again when it is next needed (finding ck:8da19377246a); the
ask_owner tool's own description and its `spec_review: "author_loop"` result and the
typed findings line already name the next tool; a test makes every pointer name a real
section and every moved section have a pointer.

## Failure modes

- **MCP server down:** every workbench tool is down too; nothing new.
- **Server without a skills directory:** the `watchtower-workbench` sections are still
  served (embedded), test below.
- **Old server, new skill:** at install the same binary writes the skill and serves
  `load_skill`. A session started before an app update keeps its old `watchtower mcp`
  process, whose `load_skill` has no `section`; if that session reads the new v31 body (or
  gets the new Stop hook text) the section loads fail until the session restarts. v1 limit,
  accepted: the Stop hook text still lists each finding and names `update_target`, and a
  restarted session gets the matching server. **New server, old (edited) skill:** the old skill never asks for a section.
- **Section renamed later:** the pointer test fails the build.
- **Section lost to a compaction, then a findings or thread line arrives:** the body (put
  back after every compaction) names that line as a trigger, so the agent loads the
  section again before it acts. Test: `TestWorkbenchSkill_ReviewPointerFiresOnTheTypedLines`
  builds the real lines with `asks.SpecReviewLine(7, 1, 2)` and
  `asks.SpecReviewQuestionLine(7, 3, "q")`, takes each line's text up to the first `#`
  (`Spec review of ask #`, `Owner's thread on spec review ask #`), and requires the body's
  pointer bullet for `Design, spec and plan reviews` — the same bullet, not anywhere in
  the body — to contain each prefix. A reworded line or a pointer that drops a trigger
  fails it. What the test cannot prove is that a model obeys the text; that is the same
  for every rule in the skill.
- **Board drift after a compaction:** the Stop hook's own text names the section
  (`TestStopHookReason_NamesTheBoardSection` in `cmd`), and the body's `Board and git`
  pointer names every kind the hook prints — the blocking ones: `merged_but_open`,
  `branch_missing`, `pr_closed_unmerged` (finding bs:6c1d43ead359) — and the brief-only
  ones (`done_but_unmerged`, `stale`) as the brief's.
  `TestWorkbenchSkill_BoardPointerNamesTheDriftKinds` collects every `Kind*` string
  constant of package `workbenchcheck` by parsing its sources with `go/parser` (the files
  of `../workbenchcheck`, found from the test's working directory, tests excluded) — no
  hand-kept list, so a new kind is seen the day it is added (finding bs:fa54c2c0adb1) — and, for each where `workbenchcheck.Finding{Kind: k}.Blocking()` is true,
  requires the pointer bullet to name it; the blocking set comes from `Blocking()`, not
  a copied list, so a kind that starts blocking fails the test until the pointer names it.
- **Writers:** none; the guide is embedded and read-only, no race.

## Guard tests

Every phrase a guard checks stays in the skill as delivered (body ∪ guide), word for
word. A guard that reads a moved section changes **only its source**: the guide's section
instead of the body's, with the same assertions. This is the owner decision asked for.

| guard | falls? | change |
|---|---|---|
| `TestWorkbenchSkill_NamesOnlyCurrentToolsAndServer` | yes | the entry parse reads `Tool reference`; also the body's `## Tools` names every workbench tool |
| `TestProjectSkillTeachesEveryProjectTool`, `…TeachesSetSessionTarget`, `…TeachesAnswerReviewQuestion`, `…TeachesTheMultiFolderBench`, `…AsksReplaceDocuments` (their tool-entry phrases) | yes | those phrases from `Tool reference`; the rest unchanged |
| `TestWorkbenchSkill_CoreSectionsUnchangedFromV8` (Setup, Images, git) | yes | the same verbatim equality against the guide's sections; Blocked and Board language stay in the body |
| `TestProjectSkillTeachesEveryFlow` | yes for "Only after the owner agrees" | that phrase from `Setup` |
| `TestWorkbenchSkill_TeachesTheSpecReviewAuthorLoop`, `…TeachesAnswerReviewQuestion`, `…V29_DesignSpecPlanOrder`, `…AskingTheOwnerTeachesLevelsAndDiscipline` (withdrawn, raised from chat) | yes | the moved bullets from `Design, spec and plan reviews`; the rest from the body |
| `TestFlowSkill_SpecReviewRules`, `TestWorkbenchSkill_FolderRulesAndConditionalChecks` | only the `in_review` tool entry | that phrase from `Tool reference` |
| `TestSkillText_NamesBothToolSpellings` (the pasted-image phrase) | yes | from `Images` |
| `TestProjectSkillShipsWithMarkerAndName` | yes (v30 → v31) | marker v31, `testdata/watchtower-workbench-v30.md` added |
| `TestWorkbenchSkill_TeachesChannelsAndClaims` (agent bus, v30) | yes: it cut Tools at `## Setup`, which left the body | Tools cut at `## Other agents of this workbench`; every assertion kept, the section stays in the body |
| `TestWorkbenchSkill_UpgradesAnUneditedPreviousVersionAndKeepsAnEditedOne` (DEV-04) | no | runs over v1..v30 |
| `cmd/workbench_check_test.go` (the stop-hook reason) | yes | expects the `load_skill` wording |
| review rounds, Watchman merge, group prompt, finishing, cleanup, overview, replies, folder rules, board columns, decisions, the Codex copy | no | — |

## New tests

| promise | test |
|---|---|
| `load_skill` serves a section of `watchtower-workbench` from the guide, also with no skills directory | `internal/tools/skills_test.go` |
| a section of a persona skill; an unknown section lists the sections | `internal/tools/skills_test.go` |
| body ∪ guide holds every v29 section's text (nothing lost) | `internal/devpack` |
| every pointer in the body names a guide section, every guide section has a pointer | `internal/devpack` |
| the review pointer fires on the typed lines (see Failure modes: `TestWorkbenchSkill_ReviewPointerFiresOnTheTypedLines`), and also names `origin: chat` and the filing step (`doc_type` `design`, `spec` or `plan`) (finding ck:8627446cbf87) | `internal/devpack` |
| the Stop hook text names `Keeping the board in step with git`; the board pointer names every kind `Finding.Blocking()` lets through (`TestWorkbenchSkill_BoardPointerNamesTheDriftKinds`) | `cmd`, `internal/devpack` |
| the body is at most 27 000 bytes | `internal/devpack` |

## User guide

`docs/guide/features/workbench/methodology.md` gets one paragraph: the core skill stays
short and the agent reads its rare sections (setup, the tool reference, the design/spec/
plan review rules, git drift, images) on demand through `load_skill`; an edited skill
keeps its old full text. The Stop hook line names `load_skill` (no guide page quotes it).

## Decisions

- Delivery through the existing `load_skill` with `section`, not a new tool — ask #2708 (reviewer finding).
- Review rounds and per-tool "when" hints stay in the body — ask #2708.
- The typed lines (`asks.SpecReviewLine`, `SpecReviewQuestionLine`) are not changed to name the section themselves (finding da:a5eab5d58d6b — owner to confirm in this review; the alternative is a line ending "… using the watchtower-workbench skill, section Design, spec and plan reviews", a Go+Swift change with its golden files): they have a Swift twin pinned by golden testdata and a dozen Go/Swift tests; the pointer in the body plus the test on the real lines covers the case without that churn.
- The cut is −32 %, not −50 %: the price of the line above — ask #2708 (finding ag:74ac933692dd).
- The spec/plan author loop moves to the guide, with a pointer on filing and on every arriving findings / owner-thread line (finding da:081ffc8fab5a) — owner to confirm in this review; the alternative is keeping its bullet (~1 600 bytes) in the body.
- Guards keep their assertions, only their source moves to the guide — this review.
- `watchtower-flow` is not cut — this review.
