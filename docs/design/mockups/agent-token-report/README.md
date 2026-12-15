# Agent analytics — where the tokens go (design, target #3124)

**Mockup:** https://claude.ai/artifact/2mqSXDx92W2MDatGsGiYXT (source: [`index.html`](index.html), every number made up).
It has two screens, switched by the tabs at the top.

## Screen 1 — the Analytics pane, a new block under the Statistics tiles

- **Where the tokens go.** A lead sentence names the biggest item. Below it:
  - one stacked bar in four groups: Work, Instructions, Tooling and Output;
  - detail rows by category (code read with bash or Read, subagent results, CLAUDE.md and memory, system notes mid-session, tool schemas loaded mid-session or at the start, thinking, tool calls, code written, subagent briefs, unmatched);
  - the top 9 rows are shown, the rest sit under a disclosure.
  - Costing: each part's tokens are billed at the rate they were charged — cache read first, then cache write, then fresh input. The block's total equals the Cost tile.
- **Why the cache was written again.** The cache writes by reason: new content, after a compaction, a pause over 5 min, a subagent start, a pause over 1 h.
- **Subagents by role.** Implementer, fix round, reviewer, codex wrapper, explore/research and other. For each role: the number of agents, the cost and the cost per agent.
- **What Watchtower itself costs.** The owner asked for this ("show how much Watchtower eats, to be honest"). It has three rows:
  1. Workbench MCP results and schemas inside agent sessions.
  2. The session brief, hooks and Watchtower skills inside agent sessions.
  3. Watchtower's own AI calls, from the LLM usage ledger. This row is added on top of the agents' total.
- **What would save the most.** Each fix comes with:
  - a text;
  - a ≈ $/week estimate;
  - the evidence;
  - the basis of the estimate.
- The existing blocks follow unchanged.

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
