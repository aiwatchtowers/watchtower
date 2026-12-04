# Session decisions — mockups

Board #2640, spec `docs/superpowers/specs/2026-12-04-session-decisions-design.md`. Design-only shots from `SessionDecisionsMockShotFixtures.swift` (DesignShotCatalog), light and dark; sample data only. Each row carries who decided (You / Watchman / Agent), the decision on one line, a muted "why · if wrong" line, the source (**ask #N** in the link colour, or the owner's words in quotes), the time, the target chip and a quiet **Discuss**. The filter chips are **All** · **With you** · **Watchman** · **Agent itself**, each with a count.

## Session tab

The session report gains one line, **Decisions: 6 — agent 3**, above "On you"; it opens the session's list, shown here below it as a **Decisions** section with the filter chips and the rows.

| Light | Dark |
|---|---|
| ![](session-decisions-session-light.png) | ![](session-decisions-session-dark.png) |

## Target panel

The same list on a target's panel, scoped to that target: no target chip on the rows (the panel already is the target).

| Light | Dark |
|---|---|
| ![](session-decisions-target-light.png) | ![](session-decisions-target-dark.png) |

## Workbench-wide list

The **Decisions** entry on the workbench page: a session picker (**All sessions**) next to the title, the filter chips, and every row naming its session. A row whose session was deleted reads **session removed** instead of the name.

| Light | Dark |
|---|---|
| ![](session-decisions-workbench-light.png) | ![](session-decisions-workbench-dark.png) |

## Empty

No decisions yet: a quiet empty state saying what will appear here.

| Light | Dark |
|---|---|
| ![](session-decisions-empty-light.png) | ![](session-decisions-empty-dark.png) |

## Discuss

**Discuss** opens the embedded chat on one decision, as "Not clear?" does on an ask item (`docs/design/mockups/ask-explain-per-item/`): **Back to decisions** on top, a compact card of the decision pinned under it, then a short chat that starts with the plain-words explanation and takes follow-ups.

| Light | Dark |
|---|---|
| ![](session-decisions-discuss-light.png) | ![](session-decisions-discuss-dark.png) |
