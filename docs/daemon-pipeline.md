# Daemon Pipeline — Data Collection and Analysis Cycle

The Watchtower daemon is a background process that runs a full cycle every 15 minutes: fetch new data from Slack, analyze it with AI, enrich context for the user. The same flow works both on the first run (empty DB) and on every subsequent one — the only difference is how much data has already been accumulated.

---

## Full Stage Map

A single daemon cycle consists of **12 stages**:

```
│
├─ Stage 1.  Sync: Workspace Info
├─ Stage 2.  Sync: Custom Emojis
├─ Stage 3.  Sync: Messages (search or full)
├─ Stage 4.  Sync: Channel Read State
├─ Stage 5.  Sync: User Profiles
├─ Stage 6.  Save Sync Result
│
├─ Stage 7.  Inbox (parallel, does not block others) ────────────┐
│                                                                  │
├─ Stage 8.  Channel Digests (MAP)                                 │
├─ Stage 9.  Unsnooze (tasks + inbox)                             │
│                                                                  │
├─ Parallel Group A:                                               │
│   ├─ Stage 10a. Tracks                                          │
│   ├─ Stage 10b. Track Context Injection into Rollups            │
│   └─ Stage 10c. Rollups (Daily/Weekly)                          │
│                                                                  │
├─ Parallel Group B (concurrent with A):                           │
│   └─ Stage 11.  People Cards (once per 24h)                     │
│                                                               ◄──┘
├─ (wait for Groups A + B to complete)
├─ Auto-Mark Read (digests + rollups + tracks — single pass)
│
└─ Stage 12. Daily Briefing (once per day)
```

### Cycle Triggers

- **On daemon start** — immediately
- **On timer** — every 15 minutes (`sync.poll_interval`)
- **On computer wake** — if `sync.sync_on_wake` is enabled (default: yes). The timer resets so the next tick is a full interval away

### Error Resilience

If sync (stages 1-6) completed with a partial error (rate limit, inaccessible channel), all analysis stages **still run** — the database already has data to process. The cycle is interrupted only on shutdown (context cancellation).

### Adaptive Behavior (Empty DB vs. Accumulated Data)

There is no separate "first run" flow in the code. Each stage checks what already exists in the database and adapts:
- No workspace → API call. Exists → cache.
- No watermark → wide window. Exists → incremental.
- No running summary → prompt works without context. Exists → injected.
- No existing tracks → everything is new. Exists → merge and dedup.

---

## Stage 1. Sync: Workspace Info

**What it does:** identifies the Slack workspace and current user.

Checks for workspace in DB:
- **No record** → two API calls: `team.info` (ID, name, domain) + `auth.test` (current_user_id — token owner)
- **Record exists** → uses cache. Only exception: if `current_user_id` is empty (previous `auth.test` failed), retries

**Why it matters:** without `current_user_id` it's impossible to determine which messages are addressed to the user. Inbox, Tracks, Briefing — all depend on this ID.

---

## Stage 2. Sync: Custom Emojis

**What it does:** loads workspace custom emojis (`emoji.list` — one API call).

**Non-fatal:** failure → logged, sync continues. Needed for correct message rendering and text formatting for AI.

---

## Stage 3. Sync: Messages

The core of data collection — everything else operates on these messages.

### Incremental Mode (default)

Uses the Slack API method `search.messages` with paginated loading (up to 100 results per page). Results are sorted **from oldest to newest** (asc) — this ensures progressive catchup with large data volumes.

1. **Start date determination.** The system stores a `search_last_date` watermark:
   - Watermark exists → goes back **2 days** (compensates for Slack indexing delay)
   - Watermark empty → goes back `initial_history_days` (default 2 days)

2. **Search.** Query `search.messages after:YYYY-MM-DD`. Each page is a separate API call. From each result:
   - Channel — if new, a record is created (type auto-detected: public/private/DM/group DM)
   - User — if new, a record is created
   - Message — text, author, timestamp, channel, permalink
   - Thread TS — extracted from permalink for thread association

3. **Saving.** Batch upsert in transactions (one transaction per page)

4. **Watermark.** If all pages processed → watermark = today. If page limit hit (200) → watermark = date of the **newest** retrieved message. Since results go from oldest to newest, all messages up to this date are already loaded — the next cycle will continue from this point.

**Progressive catchup:** with large volumes (first run, long downtime), the system doesn't try to load everything in one cycle. It loads a batch of the oldest messages, advances the watermark, and picks up the next batch on the next cycle. Over several cycles (every 15 min) it catches up to the present.

**Volume:** during regular operation — typically 1-5 search pages + emoji.list + auth.test + users.info for new users. Total ~8-10 API calls. During catchup — up to 200 pages per cycle.

**Fallback:** if search found 0 channels (no `search:read` scope) and DB is empty → automatic switch to full sync.

### Full Mode (explicit request)

Triggered via `watchtower sync --full` or `--channels`:

1. **Metadata** — `conversations.list` + `users.list` → full list of channels and users
2. **Messages** — `conversations.history` for each channel (200 messages/page, worker pool). If `sync_threads` is enabled, thread replies are loaded inline for each message with reply_count > 0
3. **User profiles** — `users.info` for each unknown user

**Volume:** ~50+ API calls. For workspaces with hundreds of channels, may take hours.

### Slack Error Handling

| Error | Fatal? | Behavior |
|-------|--------|----------|
| `channel_not_found` | No | Skipped |
| `is_archived` | No | Skipped |
| `not_in_channel` | No | Skipped |
| `missing_scope` | No | Logged |
| `access_denied` | No | Logged |
| Rate limit | No | Next sync continues from cursor |
| Network error | Yes | Sync aborted |

---

## Stage 4. Sync: Channel Read State

**What it does:** loads read cursors from Slack — how far the user has read each channel.

**Optimization:** `conversations.info` is only requested for channels with **unread digests**. No unread digests → stage is skipped.

**Why:** cursors are used in Stage 9 (Auto-Mark Read) to automatically mark digests as read.

---

## Stage 5. Sync: User Profiles

**What it does:** fetches full profiles (`users.info`) for users discovered through search who don't yet have a full profile.

Search returns only `user_id` + `username`, but AI analysis needs: display_name, real_name, email, is_bot. Loading is lazy — only for unknown user_ids.

---

## Stage 6. Save Sync Result

- Logs API call statistics (by tier, retry count)
- Auto-marks digests as read based on Slack read cursors
- Updates `synced_at` in workspace (desktop shows "last sync")
- Saves `last_sync.json` to disk (available via `watchtower status`)

---

## Stage 7. Inbox — Detecting Messages Awaiting Response

**Parallel.** Runs in a separate goroutine, does not block any other stage.

### Step 1. Detection

Searches new messages (from `inbox_last_processed_ts`; watermark empty → 7 days back):

- **@-mentions** of the user
- **Incoming DMs**
- **Replies in threads** where the user participated (posted any message)
- **Reaction requests** (👀, 🔍)

Text is cleaned of Slack markup: `<@U123>` → `@Ivan`, `<#C456|backend>` → `#backend`. For each item, context is loaded — up to 10 messages from the thread or 5 preceding channel messages.

### Step 2. Auto-resolve

For each pending item: checks whether the user has responded. If yes → candidate for closure.

### Step 3. AI Prioritization

Batches of 50 items → Claude. AI receives: sender name and role, channel, message age, thread reply count, conversation context. Returns: priority (high/medium/low), reason, closure decision.

---

## Stage 8. Channel Digests (MAP Phase)

Transforms each channel's message stream into a structured digest. This is the **MAP** in the MAP-REDUCE architecture: each channel independently, results then used in Tracks, Rollups, People Cards.

### Channel Selection and Grouping

1. Channels with new messages since their own last digest (no digest yet → from `initial_history_days` back). The window has no maximum length, on purpose: a channel that was silent for weeks gets a window of weeks, because a cap would drop its undigested messages. `digest generate --since` overrides the window of every channel alike
2. Muted channels are excluded
3. **1:1 DMs** are excluded — private conversations aren't needed in digests. Group DMs are kept (often contain team discussions)
4. **Bot-heavy channels** (≥90% messages from bots): if there are no human messages — skipped. If a human responded — only their messages + context are extracted:
   - Entire thread if reply is in a thread (parent + all replies)
   - 3 neighboring messages before and after (context window)
   - Remaining bot alerts are discarded
5. Only "visible" messages (with text, not deleted)
4. **Tiered batching** — channels are grouped by activity level:

| Tier | Visible msgs | Channels per batch | Logic |
|------|-------------|-------------------|-------|
| High | >50 | 1 (individual prompt) | High-quality individual analysis |
| Medium | 10-50 | up to `batch_max_channels` (10) | Standard grouping |
| Low | <10 | up to `batch_max_channels × 2` (20) | Aggressive grouping, saves AI calls |

5. Within each tier: max `batch_max_messages` (800) messages per batch
6. Parallel processing: up to 5 workers

### What AI Generates

- **Summary** — brief description of activity
- **Topics** — each with:
  - Title and description
  - **Decisions** (who made it, importance, message reference)
  - **Action items** (assignee, status)
  - **Situations** — interpersonal dynamics: participants with roles (driver/reviewer/blocker), type (bottleneck/conflict/collaboration), outcome, red flags. **This is input data for People Cards (MAP phase)**
  - Key messages
- **Running summary** — compressed context for the next cycle

### Channel Memory (Running Context)

Compressed context (~2000 characters) is passed between cycles:
- Active topics (status, participants, since when)
- Recent decisions
- Channel dynamics
- Open questions

AI receives previous context → analyzes → generates updated context. This prevents topic duplication, tracks their development, notices closures.

| Condition | Behavior |
|-----------|----------|
| < 7 days | Used as-is |
| 7-30 days | Passed with "outdated" label |
| > 30 days | Not passed |
| None (first cycle or new channel) | Prompt works without it |
| Corrupted | Ignored with warning |
| **< 10 visible messages** | **Not passed** — context (~600 tokens) is heavier than the messages themselves |

Manual reset: `watchtower digest reset-context [channel]`.

### Protection Against Parallel Runs

File lock (`digest.lock`) prevents simultaneous CLI + daemon execution. Stale duplicates are cleaned up on start.

---

## Stage 9. Auto-Mark Read + Unsnooze

### Auto-Mark Read

Compares Slack read cursors (Stage 4) with digests: if the user has already read messages in Slack — the digest is marked as read in Watchtower.

Runs **once** after all AI stages complete (Groups A + B), when channel digests, rollups, and tracks are already generated.

### Unsnooze

- Tasks with expired `snooze_until` → from `snoozed` to `todo`
- Inbox items with expired `snooze_until` → from `snoozed` to `pending`

---

## Stage 10a. Tracks — Narrative Tracks

**Group A** (parallel with People Cards).

Combines scattered topics from digests into coherent narratives that track situation development across channels and over time.

### Time Window (Adaptive)

- No tracks in DB → `initial_history_days` (default 2 days)
- Tracks exist → incrementally from `period_to` of the last run (typically ~15 minutes of new data). Cap: if daemon was off >24h, window is trimmed to the last 24h to avoid reprocessing a week in one call

### Context for AI

Tracks operate on top of **channel digests (Stage 8)**, not raw messages — zero analysis duplication:

- **Channel digests** for the window: summary + topics (with decisions, action_items, situations, key_messages)
- **Existing tracks** — for updating, not duplicating
- **Tracks from other channels** — for cross-channel merging
- **Running summary** of the channel
- **User profile**

Channels are grouped into batches considering context budget (~200 tokens per topic, ~20,000 for overhead). Typical savings: 30-50% tokens compared to raw messages.

### What AI Generates

- **New tracks** — title, narrative (2-4 sentences), current status (1 sentence), participants (driver/reviewer/blocker), priority, tags
- **Updates to existing tracks** — new narrative, status, additional references

**Principle:** AI prefers **merging** with an existing track over creating a new one.

### Track Model

- Status `active` (main working status), updated via `status_hint` from AI
- Ownership: `mine` (on the user), `delegated` (on a report), `watching` (monitoring)
- Priority: `high` / `medium` / `low`, category (`code_review`, `task`, `decision_needed`, etc.)
- `ball_on` — user_id of whoever acts next
- `has_updates` + `read_at` — reading a track cascades to mark linked digests as read

---

## Stage 10b. Track Context Injection

Immediately after Tracks. Active track narratives are formatted into a text block and passed to the digest pipeline.

**Why:** without this, the rollup would retell topics already tracked in tracks. With track context — it references them: "Continues [Track #7: API Migration]".

---

## Stage 10c. Rollups (Daily/Weekly)

### Daily Rollup

Aggregates all channel digests for the day into a cross-channel summary. Uses running context (memory) and track context (Stage 10b). Does not duplicate tracked topics.

**Throttling (2026-09-13):** not regenerated on every cycle. If today's daily rollup already exists, it is only regenerated when a channel digest newer than that rollup's `created_at` has landed since — otherwise the cycle skips it without an AI call. A regeneration clears the rollup's `read_at` (so it surfaces as unread again); a skipped cycle leaves `read_at` untouched.

**Attempt budget (2026-09-14):** a real failure (the daemon's `RunRollups` call returning a non-nil error — the AI generate/parse/store step, or a DB read error — as opposed to one of the benign skips above, which return nil and cost nothing) counts against a 3-per-day budget, persisted to `rollup_attempts.txt` so it survives a daemon restart, mirroring the briefing/day-plan budgets. Deliberately keyed on the **UTC** calendar date, not local — `RunDailyRollup` itself generates for the UTC day, so keying the budget on the local date would let the two drift apart by hours outside UTC. Once the 3rd failure spends the day's budget, the daemon logs a one-time "giving up" line and stops trying until the next UTC calendar day. This budget lives only in the daemon's `phaseTrackMyThreads` phase (its rollup half) — the CLI `digest generate` path is unbudgeted, so a manual run always gets a real attempt.

### Weekly Rollup

Aggregates daily rollups for the week. Higher level of abstraction — trends and strategic observations.

---

## Stage 11. People Cards (REDUCE Phase)

**Group B** (parallel with Tracks+Rollups).

**Throttling:** no more than once per 24 hours. Timestamp on disk (`last_people.txt`).

Synthesizes observations about people from all channels into personal cards. This is the **REDUCE**: situations from channel digests (MAP, Stage 8) are grouped by user_id → AI generates a card.

### Skip Conditions

- < 24h since last run
- Cards for the given 7-day window already exist
- No situations from digests (digests haven't run yet or didn't produce situations)

**First cycle note:** on a fresh install the first cycles usually have no situations yet (digests have not run) or no users with enough messages, so the people pipeline skips. A no-data cycle does not start the 24h throttle, does not spend the daily attempt budget and writes no `pipeline_runs` row: the phase retries on the next cycle, and cards appear in the first cycle that has situations. Until that first stamped run the window ends now rather than at the start of today, so the first digests (which end now) count the same day. Only a run that reached the AI stage, or found every active user already covered for the window, stamps `last_people.txt`.

### Data Collection (7-Day Window)

1. User statistics (messages, channels, threads, average length)
2. Situations from `digest_participants`
3. Team norms (averages across all users for comparison)

### Classification and Processing

| Criterion | Processing |
|-----------|-----------|
| ≥ 3 situations **or** ≥ 10 messages in situations | Individual AI call (full card) |
| Below thresholds | Batch of 10 people per AI call, or `insufficient_data` |

For full card, AI receives: situations, statistics, team norms, relationship context (manager/report/peer), previous card (continuity), last 50 raw messages (grounding).

### Card Contents

**Analysis:** summary, communication style, decision role, red flags, highlights, accomplishments

**Guidance:** communication guide, decision style, tactics, relationship context

### Team Summary

Separate AI call across all cards → overall team health overview, areas of attention, recommendations.

---

## Stage 12. Daily Briefing

**Last stage.** Waits for both parallel groups to complete.

**Throttling:** once per day after `briefing.hour` (default 8:00). Conditions:
1. No briefing yet today (calendar-day check against `last_briefing.txt`)
2. Current hour ≥ configured hour
3. There is at least some data (digests, tracks, tasks, or inbox)
4. Briefing for this date doesn't yet exist (deduplication by user + date)

**First briefing on a fresh install (2026-10-14):** condition 2 is skipped while no briefing has ever been generated — no `last_briefing.txt` and no `briefings` row at all — so the first briefing comes in the first cycle that has data instead of waiting for `briefing.hour`. Once one exists (or if only the stamp file was lost and rows remain), the hour gate applies as usual. A no-data first run is a benign skip: it spends no budget and the next cycle tries again. The Desktop's readiness model mirrors this rule (`FeatureReadiness.swift`).

**Attempt budget (2026-09-13):** a real failure (the generate call itself erroring, not one of the conditions above skipping cleanly) counts against a 3-per-day budget, persisted to `briefing_attempts.txt` so it survives a daemon restart. Once the 3rd failure spends the day's budget, the daemon logs a one-time "giving up" line and stops trying until the next calendar day — it does not retry on every subsequent cycle.

### Data Collection from All Previous Stages

| Source | What it takes | From |
|--------|--------------|------|
| Tasks | Active (todo/in_progress/blocked), OVERDUE flag | Stage 9 + user input |
| Inbox | Pending items with priority and reason | Stage 7 |
| Tracks | Active with narrative and participants | Stage 10a |
| Channel Digests | From yesterday, with topics and decisions | Stage 8 |
| Daily Rollup | Latest cross-channel overview | Stage 10c |
| People Cards | Cards (style, red flags, highlights) | Stage 11 |
| Team Summary | Team health | Stage 11 |
| User Profile | Role, team, responsibilities | Onboarding |

Muted channels are excluded. `insufficient_data` cards are skipped.

### Role-Based Personalization

- **IC** — focus on technical tasks and blockers
- **Manager** — focus on team, processes, people
- **Direction Owner** — strategic decisions and cross-team coordination

### 5 Sections

1. **Attention** — what requires immediate attention. References the source (track, digest, inbox, task). May suggest creating a task.
2. **Your Day** — active tasks and tracks, by priority and deadline. Overdue items are highlighted.
3. **What Happened** — events from digests: decisions, discussions, new topics.
4. **Team Pulse** — signals about people: activity drops/spikes, red flags, conflicts, achievements.
5. **Coaching** — communication and process recommendations for specific people.

---

## How Context Accumulates Between Cycles

```
Cycle 1:  messages → digests (no context) → tracks → rollups → briefing
                      │
                      └─ running_summary₁ saved
                      └─ situations₁ saved

Cycle 2:  messages → digests (with running_summary₁) → tracks (merge with existing) → rollups (track-aware)
                      │                                                                  │
                      ├─ running_summary₂                                                └─ people cards (from situations₁ + ₂)
                      └─ situations₂

Cycle N:  messages → digests (with running_summaryₙ₋₁) → tracks (merge, dedup) → rollups
                      │
                      └─ context grows richer, AI becomes more accurate
```

With each cycle:
- Running summary accumulates channel history
- Tracks are updated and enriched, not created from scratch
- People Cards receive more situations for analysis
- Briefing sees a more complete picture

---

## Throttling and Resume Points

| Stage | Frequency | Resume Marker | What it stores |
|-------|-----------|--------------|----------------|
| Sync | Every 15 min | DB: `search_last_date` | Date of last message |
| Inbox | Every 15 min | DB: `inbox_last_processed_ts` | Unix timestamp of processing |
| Digests | Every 15 min | DB: UNIQUE(channel, type, period) | Window + file lock |
| Daily Rollup | Every 15 min, but skipped without a newer channel digest; capped at 3 real attempts/UTC day | DB: `digests.created_at` (today's daily row) + File: `rollup_attempts.txt` | Regenerates only on new/changed channel digests for the day; date,attempt-count |
| Tracks | Every 15 min | DB: `pipeline_runs.period_to` | End of last window |
| People Cards | Once per 24h | File: `last_people.txt` | Unix timestamp |
| Briefing | Once per day after `briefing.hour` (the first briefing on a fresh install — no stamp and no `briefings` row at all — skips the hour gate, mirrored in the Desktop's `FeatureReadiness.swift`), capped at 3 real attempts/day | File: `last_briefing.txt` + DB: UNIQUE(user, date) + File: `briefing_attempts.txt` | Unix timestamp + date,attempt-count |
| Day Plan | Once per day after `briefing.hour` (`day_plan.hour` is retired since C2: the Morning brief built-in makes the plan right after the brief, in one run; the first plan on a fresh install — no `day_plans` row at all — skips the hour gate, mirrored in the Desktop's `FeatureReadiness.swift`), capped at 3 real attempts/day; runs right after Briefing in the same cycle | DB: `day_plans` UNIQUE(user, date) + File: `day_plan_attempts.txt` | date,attempt-count |

Files `last_people.txt` and `last_briefing.txt` survive daemon restarts, as do `day_plan_attempts.txt`, `briefing_attempts.txt`, and `rollup_attempts.txt`.

---

## Error Handling

| Situation | What happens |
|-----------|-------------|
| Slack rate limit | Cursor saved, next cycle continues |
| Channel not found / no access | Logged, skipped |
| Slack authorization error | Sync stops |
| AI error on one channel | Channel skipped, others processed |
| AI error on one user (People) | `insufficient_data` card created |
| AI error in Tracks | Skipped, rollups work without track context |
| AI error in Briefing | Briefing not created today |
| Inbox error | Logged, does not block anything |
| Sync with partial errors | All AI stages still run |
| Shutdown (ctrl+C) | Each stage checks `ctx.Done` at every step |

---

## Token Usage & Cost Tracking

Each AI stage (Inbox, Digests, Tracks, People, Briefing) registers a pipeline run:
- Pipeline name and source (daemon/CLI)
- Model
- Number of processed items
- Input/output tokens and cost in USD
- Time window (period_from, period_to)
- Execution time
- Error (if any)

Data is available in the desktop app (Usage tab).

---

## Configuration

| Parameter | Default | Description |
|-----------|---------|-------------|
| **Sync** | | |
| `sync.poll_interval` | 15 min | Interval between cycles |
| `sync.initial_history_days` | 2 | Lookback depth when no watermark |
| `sync.sync_on_wake` | true | Sync on wake |
| `sync.sync_threads` | true | Load thread replies inline during full sync |
| **AI** | | |
| `ai.model` | claude-sonnet-4-6 | Default model |
| `ai.context_budget` | 150,000 | Token budget per request |
| `ai.workers` | 5 | Parallel AI calls |
| **Digests** | | |
| `digest.enabled` | true | Generate digests |
| `digest.model` | claude-haiku-4-5 | Model (cheap) |
| `digest.min_messages` | 5 | Minimum visible messages |
| `digest.language` | Russian | Output language |
| `digest.batch_max_channels` | 10 | Max channels per batch (medium tier; low tier = ×2) |
| `digest.batch_max_messages` | 800 | Max messages per batch |
| **Briefing** | | |
| `briefing.enabled` | true | Generate briefings |
| `briefing.hour` | 8 | Generation hour (0-23) |
| **Inbox** | | |
| `inbox.enabled` | true | Mention detection |
| `inbox.initial_lookback_days` | 7 | Lookback depth when no watermark |

---

## Data Paths

| Resource | Path |
|----------|------|
| Configuration | `~/.local/share/watchtower/{workspace}/config.yaml` |
| Database | `~/.local/share/watchtower/{workspace}/watchtower.db` |
| Daemon log (every line from the daemon's own logger, the stdlib default logger and the Jira sub-loggers; the detached daemon also points its stderr here and follows it across rotations, so **Go runtime panics land in `watchtower.log` or `watchtower.log.1`**; rotated past 20 MiB while the daemon runs, previous generation `watchtower.log.1`) | `~/.local/share/watchtower/{workspace}/watchtower.log` |
| Crash log (the detached child's raw stdout and stderr up to the moment its logger starts: the parent's rotation note and early start-up output; afterwards only fd 2 is redirected to `watchtower.log`, so raw stdout still goes here, and all of stderr, panics included, only when the stderr redirect failed — the log then says `stderr redirect: … (stderr stays on daemon.log)`; older installs may keep an unbounded file from before the redirect; rotated at daemon start) | `~/.local/share/watchtower/{workspace}/daemon.log` |
| Sync result | `~/.local/share/watchtower/{workspace}/last_sync.json` |
| People timestamp | `~/.local/share/watchtower/{workspace}/last_people.txt` |
| Briefing timestamp | `~/.local/share/watchtower/{workspace}/last_briefing.txt` |
| Day-plan attempt budget | `~/.local/share/watchtower/{workspace}/day_plan_attempts.txt` |
| Briefing attempt budget | `~/.local/share/watchtower/{workspace}/briefing_attempts.txt` |
| Daily-rollup attempt budget | `~/.local/share/watchtower/{workspace}/rollup_attempts.txt` |
| Daemon PID | `~/.local/share/watchtower/{workspace}/daemon.pid` |
| Digest lock | `~/.local/share/watchtower/{workspace}/digest.lock` |

`watchtower diagnostics` (Help → **Report a Problem…**) only reads these files: `watchtower.log`, `watchtower.log.1` and `daemon.log` (sizes, and a streamed crash scan under a 2 s budget), `daemon.pid` (through `daemon.PeekProcess`, which never removes a stale file), `last_sync.json` (the previous finished cycle) and `sync_progress.json` (the live heartbeat: while the daemon runs and it is fresh, the last cycle reads `running` with its age), the config file (`config.Load`) and the database (`db.OpenExistingContext`: `query_only`, no migration, no checkpoint on close). It changes none of them and never rewrites the config; the only file effects are SQLite's own `-shm`, and on a cleanly stopped install a new empty `-wal`/`-shm` pair. See [docs/features/report-a-problem.md](features/report-a-problem.md).
