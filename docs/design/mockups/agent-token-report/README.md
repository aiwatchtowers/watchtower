# Agent analytics — where the tokens go (design, target #3124)

**Mockup:** https://claude.ai/artifact/2mqSXDx92W2MDatGsGiYXT (source: [`index.html`](index.html), every number made up).
It has two screens, switched by the tabs at the top.

**Status:** approved by the owner on 2026-12-15, after the rounds of asks #2678, #2684 and #2685 and the comments on the artifact.

## Screen 1 — today's Analytics pane, extended (nothing removed)

Drawn from the app's `analytics-statistics` design shot. Every existing block stays in its place, unchanged. A small amber dot marks each addition. Each new card uses its own chart form, so the pane stops being a wall of horizontal bars:

- **Tiles card:** a "History…" button that opens screen 2.
- **Context:**
  - a Tokens / Cost switch in the block header flips every number of the block to dollars, instead of adding $ columns;
  - the Bash growth row expands into "code read with cat/sed/grep" and "tests, builds, git".
- **Where the money goes** (new, beside the next card): a donut of Work / Output / Instructions / Tooling, with the total in the middle, adding up to the Cost tile.
- **Cache written again** (new, side by side with the donut): columns by reason (new content, after a compaction, a pause over 5 min, a subagent start, a pause over 1 h), with a hover tooltip that gives the count of writes.
- **What Watchtower itself costs** (new, after Trouble):
  - its total and its share of all AI spend;
  - a line of that share over the last 8 weeks;
  - three parts: workbench tools in sessions, the brief / hooks / skills, and its own AI calls from the LLM usage ledger, added on top of the Cost tile.
- **What else would save:** the new fix hints join the existing list and rank by the same estimate, so the top one can become "The main thing".

## Screen 2 — History (opened by "History…" in the Statistics header)

- **Pickers.** Day / Week / Month, plus the existing agent picker.
- **Tiles.** Agents' cost, Watchtower's own AI, the average per bucket and the work share.
- **Type toggles.** Each type in the chart legend (Work, Instructions, Tooling, Output, Watchtower's own AI) switches on and off; the chart, the tooltip, the tiles and the scale follow what is shown.
- **Chart.** Stacked columns per bucket, in the same four groups plus Watchtower's own AI, with a hover tooltip.
- **Cost per session.** A line of spend divided by sessions per bucket, so a cheaper way of working shows even when the amount of work changes.
- **Did the tuning help?** Each change to CLAUDE.md, rules or skills, and each accepted coach edit, is a numbered marker on both charts. A table gives the cost per session in the 7 days before and after it, with the effect in %. With fewer than 5 sessions on either side the row says "too early to tell". This replaces the plain per-bucket table, which only repeated the chart's tooltip.
- **Storage.** The data is kept for good:
  - the daemon writes one row per finished day;
  - today is counted live;
  - so the history outlives the transcripts (deleted after about 30 days) and the ledger (kept 90 days).

## Colours

The categorical palette is validated for the dark surface: blue, orange, aqua, yellow and magenta, in a fixed order.
