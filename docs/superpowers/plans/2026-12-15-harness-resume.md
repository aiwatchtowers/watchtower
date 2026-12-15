# Harness modules — pause point and restart plan (#2850)

Paused by the owner on 2026-12-15 to cut resource use. Nothing was merged into the umbrella during the pause; every branch below is pushed to origin and its worktree is clean.

## Where things stand

| Track | Board | Branch (origin) | Head | State |
|---|---|---|---|---|
| Umbrella | #2850 | `feature/harness-modules` | `23ea8895f` | Phase 0 T1–T9 merged (T9 last). |
| Phase 0 T10 — Swift data-driven | #2977 | `wt/harness-t10-swift` | `90cd83991` | Lanes A–D merged into the task branch and reviewed. Merge-D fix round 7 committed (`df60968f5`, `ba554a611`, `b3e31f33b`); its verify review did not finish. Lane E is WIP, unverified (`90cd83991`). |
| Phase 0 T11 — strict guard to zero | #2978 | — | — | Not started; needs T10 (and T5) in the umbrella. |
| Claude code into the module | #3000 | `wt/3000-claude-module` (T1–T3 merged), `wt/3000-t4` (T4 steps 1–2) | `9ba6c8865`, `2e4f465dd` | T4 blocked on ask #2648. |
| OpenCode | #3013 | `wt/harness-opencode` | `ceb432481` | Spec approved (ask #2637). Plan in review round 3 (ask #2644). L0 signed-out captures done. No code. |
| agy | #3033 | `wt/harness-agy` | `0889bd06f` | Plan approved (ask #2632). L0 mostly captured. Rest waits on ask #2641. No code. |
| Copilot CLI | #3035 | `wt/harness-copilot` | `52845b2b3` | C0–C6 done on the track branch. C7 waits on OpenCode K1–K4 (`acpkit`). |
| Pi | #2998 | — (spec merged into the umbrella, `40f82f6e5`) | — | Spec and mockup approved (ask #2556). No implementation plan, no code. Part of #2850; its implementation was held back only by the one-thread mode. |
| Desktop config parity | #3115 | — | — | Old Yams/yaml.v3 divergences split out of T10. Start only when nothing else is in work. |

Open asks the restart depends on: #2641 (agy first-run wizard consent), #2644 (OpenCode plan round 3), #2648 (`ident claude` baseline 7→8 and `TestHARNESS03_BaselineNoWiderThanBase`), #2651, #2652, #2655 (Copilot), #2658 (T10 pause point).

## Restart order (one task at a time, the next only after the previous merges)

1. **T10 (#2977)** on `wt/harness-t10-swift`, existing worktree `2977-t10-swift`.
   - Re-run the merge-D verify review on `7553b4397..b3e31f33b` (prosecutor + codex) — only the round-7 points and regressions; new Yams/yaml.v3 corners go to #3115.
   - Finish lane E from `90cd83991`: `HarnessNameGuardTests`, the `harness_allow_swift.txt` baseline, the unknown-agent shot fixture; prove red/green.
   - "After" desktop shots against the "before" set (plan Task 10 Step 1a).
   - Full gate once, `git merge` into `feature/harness-modules`, push the umbrella.
   - Pause notes: the T10 SDD ledger `harness-track-f.md` (kept outside the repo), comment #1583 on #2977, ask #2658.
2. **#3000 Task 4** on `wt/3000-t4` once ask #2648 is answered: steps 3+, folding in the open review remarks — M1 (no test for the gateway's process dying mid-wait), M2 (streaming writer on closed input / write error), M3 (the spec must say the writer interface also signals a process change and emits events), and a comment that `procGone`'s `==` needs pointer implementations. Then Task 5 (gate, merge into the umbrella).
3. **T11 (#2978)** after T10 and #3000 are in the umbrella: guard to zero, delete the baselines, full gate, umbrella PR into `main` (debate-review + codex-review on the umbrella diff).
4. **OpenCode (#3013)** after phase 0 lands and ask #2644 approves the plan: S1 first; K1–K4 (`acpkit`) early, since Copilot C7 and agy L1 need it. Still missing: signed-in `auth list` capture.
5. **Copilot C7** after OpenCode K1–K4; then C5, C6, C8, C9.
6. **agy (#3033)** after ask #2641: finish L0-2/4/5/6 (hooks, deny, `-r`, Stop continue, input keys), then S1. A broken deny/continue/isolation promise means a spec round first. Migration `00236` (`terminal_sessions.agent_tool_open_at`) is renumbered by whichever branch merges into the umbrella later.
7. **Pi (#2998)** after OpenCode and only on the owner's go: write the implementation plan from the merged spec (native `pi --mode rpc`, ask #2489), file it for review, then code task by task.
8. **#3115** last, when nothing else is in work.

## How to restart without the resource burn

- One sub-session at a time; never fan out lanes during the restart.
- Before starting, check that no `claude --resume <id>` copy of a stopped session is still running in the task's worktree: on 2026-12-15 every sub-session had a second copy resumed by an older session host, both working in the same worktree (#480 saw edits it did not make).
- Briefs name the open review remarks inline; a restarted session reads the logs of background commands it did not start.
