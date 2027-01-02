# Linear: what reads the issues

Part of [linear.md](linear.md). How the briefing, the inbox, targets, reactions, ideas, memory, search and the Desktop use Linear issues beside Jira's. Spec: [Linear integration](../superpowers/specs/2026-10-15-linear-integration-design.md). Contracts named here are in [`docs/inventory/`](../inventory/README.md).

## Which trackers a reader covers

- The Jira feature switches govern both trackers, and each tracker counts only while it is enabled. `jira.TrackerScope(cfg)` and `TrackerFeatureScope(cfg, toggle)` return the scope (`jira`, `linear` or both) that a tracker-neutral reader passes as its filter. The stored rows of a switched-off tracker never show up, and Jira behaves the same with Linear off.
- Memory's Linear source runs behind `memory.sources.jira`.
- The Go API is `internal/db/tracker.go`: `ListTrackerIssues` with `TrackerIssueFilter`, `OwnerAssignedTrackerIssues`, `OwnerReportedActiveTrackerIssues`, `UnambiguousTrackerIssue`, `ActiveTrackerIterationStats`, `OwnerLinearIDs`, `LinearCommentsMentioning`, `LinearOwnComments`. `TrackerIssue.AsJiraIssue` feeds the shared formatter `jira.BuildIssueContext`. `TestTrackerConsumerQueries_UseIndexes` pins every hot read.
- **Who the owner is in Linear:** `Owner.TrackerUserIDs(tracker)` returns the Jira account id or every `Owner.LinearUserIDs` (OWNER-01). Without one, readers use the Slack id through the `*_slack_id` columns. With neither they return nothing, never a match on an empty key. The inbox also counts the ids that `linear_user_map` maps to the owner's Slack id (`OwnerLinearIDs`).

## Briefing, day plan, inbox, targets

- **Briefing** (`internal/briefing/jira.go`): each enabled tracker gets its sections, Jira first. The Jira block does not change with Linear on (`TestGatherJiraContext_JiraOutputUnchanged`). Linear's sections are `MY LINEAR ISSUES`, `AWAITING MY INPUT (LINEAR)`, `CYCLE PROGRESS` and `STALE/OVERDUE LINEAR ISSUES`. Awaiting lists reported open issues; blocked means an incoming `blocks` relation from an open issue. The toggles `my_issues`, `awaiting_input` and `iteration_progress` govern both trackers; stale and overdue are always on.
- **Day plan** (`internal/dayplan`): open assigned issues of Jira (always) and Linear (when `linear.enabled`) share the prompt's issues section, whose heading still says Jira. The model names an issue item `jira`; `issueSourceType` stores it under the tracker its key belongs to. A key that both trackers carry keeps the model's choice.
- **Inbox** (`internal/inbox/linear_detector.go`): the Jira rules applied to Linear, INBOX-02 and INBOX-09 in [`inbox-pulse.md`](../inventory/inbox-pulse.md). Trigger types are `linear_assigned` and `linear_comment_mention`. An item's `channel_id` and `sender_user_id` are the issue key, as for Jira.
- **Targets:** `CreateTargetFromTrackerIssue` allows one target per tracker and key and takes the priority from `priority_rank`. After a clean Linear pass `SyncLinearTargetStatuses` follows the rules of `SyncJiraTargetStatuses`: done → done, started → in_progress for a todo target, an ambiguous key is left alone. A moved key resolves through `previous_keys`. `linear:` is a valid external ref, and `watchtower targets` shows the issue's key and status.
- **The targets resolver** enriches `https://linear.app/<workspace>/issue/<KEY>` URLs from `tracker_issues`, with no live request. The URL's workspace picks between equal keys.

## Reaction commands

An emoji mapped to `create_jira_issue` or `create_linear_issue` (the seeded `:ticket:`) is routed before compose by `internal/reactioncmd/route.go`. Routing runs inside `dispatch`, so only a candidate that won a budget slot and its claim is routed.

- **What is matched:** the issue keys in the reacted message, its whole thread and the channel's 200 newest synced messages, against `db.ReactionTrackerPrefixes`, read once per run. Jira prefixes are `jira_sync_state` and `jira_issues.project_key`; Linear's are `linear_teams.key`. Only enabled, not removed accounts count, because a removed account keeps its rows. A prefix that both trackers own counts for neither.
- **The choice:** only Jira keys → `create_jira_issue`; only Linear keys → `create_linear_issue`; both → the dictionary's tool (logged); none → the one connected tracker, else the dictionary's tool. A routed tool that the reaction surface cannot dispatch, or any read error while routing, keeps the dictionary's tool.
- **Compose offers only the routed tracker's list:** Jira projects, or the selected Linear teams of enabled accounts (`db.ListReactionLinearTeams`, `KEY (account_id N)` for a key on several workspaces). This is deliberate: the two tools take different arguments, so the tracker is decided first and the model picks within it.
- The result is a pending External proposal (REACT-04, AGENT-03). The router reads the trackers' own tables, not the Slack link table.

## Slack links

- `issue_slack_links` holds links of both trackers in its `tracker` column (`jira` or `linear`); the identity of each kind of link (mention, track, decision) includes `tracker`.
- `internal/issuekey` finds the keys. A key matches when its prefix is a known Jira project key (`GetKnownProjectKeys`) or Linear team key (`GetKnownLinearTeamKeys`: synced teams plus the team key of every stored issue). A prefix known to both writes one link per tracker.
- Detection runs when `jira.enabled` or `linear.enabled`, with prefixes of the enabled trackers only. Each tracker's prefixes load on their own, so a failing table of one keeps the other's keys linking.
- Jira-only readers (`GetJiraIssuesFor*`, `GetJiraSlackLinksBy*`, the without-Jira reads and their Swift twin `JiraQueries`) filter `tracker = 'jira'`. The tracks has-ticket filter and the Slack purge cover both. `GetIssueSlackLinksByKeys(tracker, keys)` takes a Linear issue's current and previous keys.

## Ideas and Catch-Up

- `runLinearDigests` (part of `RunStreamDigests`) mines each enabled workspace's issues updated since `linear_accounts.ideas_floor`, with their new comments. It shares the Jira stream's render, floor and tie-drain code (IDEA-01) and the `ideas.digest_jira` prompt.
- A selected team whose latest sync failed holds the floor at its last successful sync (`OldestFailingLinearTeamSync`). An empty floor starts at now, with no backfill.
- Refs are bare keys and the consolidator makes mentions with source `linear`. A key rendered under both a Jira and a Linear stream keeps both sources (`validRefs`): the model's `source` picks one when it names one of them, else both sightings are recorded.
- Switching a feature on again stamps the Linear floors (stream digests) and watermarks (memory), so it starts from now.
- **Catch-Up** gathers `linear` rows next to `jira` ones under `EMAIL / JIRA / LINEAR STREAMS`. The Desktop labels the stream **Linear** with the ticket badge (`StreamDigest.sourceLabel`, `isTrackerStream`, `IdeaMention.Source.linear`).

## Memory and search

- **Memory:** `runLinearIngest`, right after the Jira builder and with no AI call, builds one episode per updated issue per workspace. The watermark is `linear_accounts.memory_last_extracted_ts`, the alias `linearissue:<account>:<uuid>`, so a team move retitles the same episode. Provenance is `linear:<KEY>`, resolved by `linearResolver` against the current key or `previous_keys` (MEM-12), with back-links to the team entity and the assignee's and creator's people. Project-key seeds and the exclusion set of the Slack-id migration include Linear team keys.
- **Knowledge search:** source `linear`, one document per issue with its comments, key `linear:<account>:<key>`, anchor `{account_id, key}`, link to the issue's page. A team move gives the document a new key. See [knowledge-search.md](knowledge-search.md).

## Meeting prep, people, developer tools, CLI

- **Meeting prep and people cards:** shared issues are keyed by tracker, account and key. Attendee load (`ListTrackerIssues`, open, by Slack id) and delivery stats (`GetTrackerDeliveryStats`, `GetTrackerResolvedIssuesForUser`) read `tracker_issues`. A Linear issue blocked by an open issue counts as blocked. Components are Jira only. The prompt sections keep their JIRA headers.
- **`get_task_context`:** Jira first (a key that both trackers carry resolves to Jira), then Linear by current or previous key (`GetLinearIssueDossier`): issue, comments, threads linked under any of its keys, meetings, decisions, people. There is no Confluence section for Linear.
- **`find_experts`** cites kind `linear` (weight 2.0) and maps commenters through `tracker_people`.
- **Tracks CLI:** the list badges and the detail view show linked Linear issues under `track_linking`.
- **Questions to SQL:** `ai.TrackerPromptSection()` documents the `tracker_*` views and `issue_slack_links` for ask and the REPL when either tracker is enabled.

## Desktop

- **Connections → Linear** (`LinearConnectionDetail`, `LinearAccountsViewModel` on `AppState`): the list comes from `linear accounts --json`, without removed accounts. **Add Linear Workspace** (`AddLinearAccountView`, shared with onboarding) runs `linear add --app-return` (Cancel ends it) or `linear add --api-key` with the key written to stdin, never to argv. **Re-login** is `linear login --account N --app-return`; for an API-key account it is a sheet that runs `login --api-key`.
- **Account changes** (`enable`, `disable`, `remove`, add) restart the daemon, because it builds its Linear syncers at start; during onboarding the restart is `.deferred`. The **Teams** checkboxes run `linear teams select|deselect --account N KEY` and need no restart: the syncer reads the selection in each pass.
- **Onboarding:** `OnboardingConnectSource.linear` follows Jira under Tasks & Jira. `SourceConnectPrompt` treats Linear as the tracker kind: a connected Linear fills the "+ Connect … Jira" slot and offers the Tasks & Jira features.
- **Sources:** `ConnectedSources.linear` is a `linear_accounts` row that is not removed; a paused one counts, like Jira. With `SidebarSource.linear`, Inbox and Catch-Up accept Linear; `ReadinessSource.anySource` counts it.
- **Readiness and Home:** `ReadinessFeature.linear` has no switch and no `pipeline_runs` row (`phaseLinearSync` writes none); its content table is `linear_issues`. Home shows a Linear card only once connected, and no Connect Linear row: the Jira row stays the one tracker prompt. The card opens Connections on Linear (`AppState.homeDestination`).
- **Tracker-neutral screens** (`TrackerIssue` over `tracker_issues`, `TrackerQueries`): the weekly digest's **Epic & Project Progress** (containers with at least 3 issues, one row per container per account) and **Active Sprints & Cycles** (`tracker_iterations`, `state = 'active'`), and the chat's `@` issue search (`ChatEntitySearch.issues`; a Linear hit is `ChatEntityKind.linearIssue`, mentioned as `linear:<KEY>`). Boards stay on the Jira tables.
- **Targets and day plan:** `DayPlanItemSourceType.linear` has the ticket badge; a tap opens the issue's Linear page, else Connections on Linear. `TargetQueries.create` accepts `linear:` refs (mirror of Go's `IsValidExternalRef`). A target with `source_type = 'linear'` shows a **Linear Issue** section that opens the URL from `tracker_issues` (`TrackerQueries.fetchIssue(tracker:key:)`, `AppState.trackerIssueURL`).
- **Reactions:** the dictionary picker offers `create_linear_issue`. `:ticket:` reads "Create an issue" in the editor and the cheat sheet (`ReactionToolCatalog.reactionInfo`); approval cards keep the proposed tool's own title.
- **Wire pins:** `linear accounts --json` (8 keys with `auth`) and `linear teams --json` (`key`, `name`, `selected`, `[]` when empty) are pinned in `cmd/linear_test.go` and decoded by Swift `LinearAccount` and `LinearTeam`.

## Limits

- **Memory's issue builders** (Jira and Linear) keep a whole-second watermark over `updated_at` and reload with a strict `>`. A run drains its own boundary second, but an issue updated in the watermark's exact second and synced after that run is not rebuilt until it changes again. Accepted for both trackers.
- **Own comments after a team move.** The inbox reads `linear_comments.issue_key` as stored, the key at the comment's last sync, and a comment is refetched only when it changes. Older own comments stay under the old key: they neither suppress an own-comment bump nor resolve an item under the new key.
- **Inbox items after a team move.** An item keeps the key it was made under. The next update under the new key can make a second pending `linear_assigned` item, and auto-resolve of the old one looks for own comments under the old key.
- **Keys carry no account**, as for Jira across sites. The same key on two Linear workspaces shares the inbox dedup, the own-comment cache and auto-resolve. In the targets resolver, when several workspaces carry the key and the URL's workspace matches none, nothing resolves; only a key that no issue carries any more falls back to `previous_keys`.
- Cycle progress lists the active cycles of selected teams on enabled, not removed accounts only.
- `ideas mine --from` and the history backfill do not cover Linear.
- Workbench and chat-project scopes of knowledge search cover Jira projects only.
- The digest CLI's issue badges are Jira only.
