# Agent analytics — where the tokens go (design, target #3124)

**Mockup:** https://claude.ai/artifact/2mqSXDx92W2MDatGsGiYXT (source: [`index.html`](index.html), every number made up).
It has two screens, switched by the tabs at the top.

## Screen 1 — today's Analytics pane, extended (nothing removed)

Drawn from the app's `analytics-statistics` design shot. Every existing block stays in its place, unchanged. The additions carry a NEW badge and a dashed outline:

- **Tiles card:** a "History…" button that opens screen 2.
- **Context:**
  - baseline parts and growth rows gain a $ column next to their tokens;
  - the Bash growth row splits into "code read with cat/sed/grep" and "tests, builds, git";
  - a new sub-block, "Cost by kind", is a stacked bar of Work / Instructions / Tooling / Output that adds up to the Cost tile, costing each token at the rate it was billed (cache read first, then cache write, then fresh input);
  - inside it, a "Cache written again" disclosure gives the reasons: new content, after a compaction, a pause over 5 min, a subagent start, a pause over 1 h.
- **Subagents** (new card, after Context): agents, cost and cost per agent by role.
- **What Watchtower itself costs** (new card, after Trouble):
  - workbench MCP results and schemas in sessions;
  - the brief, hooks and skills in sessions;
  - Watchtower's own AI calls from the LLM usage ledger, added on top of the Cost tile.
- **What else would save:** the new fix hints join the existing list and rank by the same estimate, so the top one can become "The main thing". They cover bash code reads, mid-session schema loads, cache expiry in pauses and implementer cost.

## Screen 2 — History (opened by "History…" in the Statistics header)

- **Pickers.** Day / Week / Month, plus the existing agent picker.
- **Tiles.** Agents' cost, Watchtower's own AI, the average per bucket and the work share.
- **Chart.** Stacked columns per bucket, in the same four groups plus Watchtower's own AI, with a hover tooltip.
- **Table.** One row per bucket, newest first.
- **Storage.** The data is kept for good:
  - the daemon writes one row per finished day;
  - today is counted live;
  - so the history outlives the transcripts (deleted after about 30 days) and the ledger (kept 90 days).

## Colours

The categorical palette is validated for the dark surface: blue, orange, aqua, yellow and magenta, in a fixed order.
