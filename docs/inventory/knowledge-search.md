# Behavior Inventory — Knowledge Search

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from @Vadym.

A mechanical, local, derived full-text search index over raw and derived
Watchtower data (Slack threads/channel-days, Gmail/IMAP threads, Jira issues
with comments, calendar events, meeting transcripts and recaps, digest
topics, stream-digest topics, ideas/decisions, and Confluence pages/blog
posts/attachments with their comments — see
`docs/inventory/external-sources.md`), exposed to the chat as
`search_knowledge`/`get_knowledge_document` and to the owner as
`watchtower kb status|reindex|search`. Design:
`docs/superpowers/specs/2026-09-26-knowledge-search-design.md`.

**Module:** `internal/kb/`, `internal/tools/knowledge.go`,
`internal/daemon/daemon.go` (`phaseKnowledgeIndex`), `cmd/kb.go`
**Last full audit:** 2026-09-26

## KB-01 — derived and rebuildable

**Status:** Enforced

**Observable:** The `kb_*` tables (`kb_documents`, `kb_chunks`, `kb_fts`,
`kb_sources`) are an index, never a source of truth — nothing reads them to
make a decision other than search, and the indexer never writes a source
table (`internal/kb`'s adapters read only through the `Queryer` they are
given — except `project_doc`, which also lists and reads the workbench
folder's text files, read-only and inside the folder; for it the rebuild equivalence holds over an
unchanged folder). A from-scratch `kb reindex` produces byte-identical
`kb_documents`/`kb_chunks` content to incremental indexing over the same
data, across writes, in-place Slack edits/deletes (inside the 48h tail rescan,
or older: the `kb_dirty` marks written by the source tables' triggers are drained
by `drainDirty` in `internal/kb/dirty.go`; so are Gmail and Jira comment hard
deletes, and a mark whose source document is gone is a delete), thread promotion (a top-level message older than the tail gaining its first
reply: every Slack reply row also marks its root's channel-day, so the day
document the root left is re-rendered), hard deletes (caught by the
reconcile, `reconcileIfDue` in `internal/kb/indexer.go`), and the
content-hash write gate (`writeDoc` in `internal/kb/store.go` skips a write
when the rendered hash is unchanged). Change-marker cursors compare with
`>=`, so a source row written in the same second as the stored cursor is
never missed (re-listing the cursor's own second is write-free behind the
hash gate). A document whose sections are all blank but whose title is not is
indexed as its title; only a nil `Build` means "gone". Deletions leave search
within one daemon cycle for every source but Slack, which reconciles once per
UTC day (its key listing scans every message).

**Accepted v1 limits that qualify "derived":** a name joined in at render time from another table (digest
channel name, recap event title) refreshes only on the parent row's own next
change or a `kb reindex`, not on a rename of the joined row; every non-Slack
source is one change-range, so the 60s cycle budget can be overshot by a
whole source on its first backfill. (`Build` used to run inside the batch's
write transaction; since 2026-09-30 a batch is rendered first and only its
writes run in the transaction — `buildBatch`/`storeBatch`.)
For the `confluence` source, a renamed user (a refreshed `ext_users` row)
re-renders the documents that user authored or commented on — every one,
paged 5000 (user, document) pairs per `Changed` call through a key-based
continuation (`extUserPageSize`, `internal/kb/source_ext_changed.go`). Its
cursor (docs marker + users continuation) compares strictly and lists only
seconds that are already over, so an idle install re-renders nothing (a row
written in the current second waits one cycle). The race this does not
cover is wider than one second: `resolveUsers` (`internal/extsync/users.go`)
reads `now` **once**, before its batch loop, and stamps every resolved
user's `fetched_at` with that same value regardless of how many
`usersBatchSize`-sized batches the call makes — so a `confluence sync
--force` resolving many users can write rows carrying an identical
`fetched_at` for as long as the whole refresh takes, not just for an
instant. If the daemon's users-arm cursor (which orders by `(fetched_at,
ext_user_id, key)`) advances past part of that timestamp while the refresh
is still writing more rows under it, a later-written row that sorts earlier
in `(ext_user_id, key)` order is silently skipped — for the rest of that
`sync --force`'s duration, not just for the racing second. `kb reindex`
repairs it (a full rebuild has no cursor to outrun). A user who is only
@mentioned, and an attachment's parent-page title, refresh only on the
document's own next change or a `kb reindex`.
`kb reindex` refuses while the sync daemon is running (unless `--force`) —
the daemon's knowledge-index phase would otherwise race the rebuild's cursor
resets.

**Guard:** `TestKB01_IncrementalEqualsRebuild` (`internal/kb/contracts_test.go`)

**Media sections (2026-10-25, asks #576/#590/#594):** the `ok` rows of
`media_items` (image descriptions, written by the daemon's
media pass outside `internal/kb`) render as labelled sections of their parent's
Slack, Gmail, IMAP or Confluence document (`internal/kb/media.go`); chat and
target items are never indexed. A row becoming or leaving `ok`, changing its
body or moving to another document marks the documents in `kb_dirty` by
trigger (migration 00156), so the rebuild equivalence holds with media too,
also when a described Slack message became a thread root. Guards added:
`TestKB01_ReindexEqualsIncrementalWithMedia` (`internal/kb/media_test.go`),
`TestKB01_PromotedParentRedoEqualsReindex` (`internal/media/pipeline_test.go`),
`TestMediaParentRef_EqualsBuildKey`, `TestKB_OnlyOKMediaRendered`,
`TestKB_OwnerUploadMediaNeverIndexed`, `TestMediaKBDirtyTriggers` and
`TestMediaKBDirty_MovedRefMarksOldDocument` (`internal/db/media_test.go`).

## KB-02 — mechanical (no model calls)

**Status:** Enforced

**Observable:** `internal/kb`'s package doc states the zero-AI intent
directly, and every source adapter (`source_slack.go`, `source_mail.go`,
`source_work.go`, `source_derived.go`) is plain SQL plus Go string/JSON
handling — no prompt is rendered, no generator is constructed, no
subprocess is shelled out to. A `go/parser` import scan enforces this
structurally: no non-test `.go` file under `internal/kb/` may import
`internal/digest`, `internal/ai`, `internal/harness/codex`, `internal/harness/ollama`, or
`internal/providers` (or any subpackage of them).

**Guard:** `TestKB02_NoGeneratorImports` (`internal/kb/contracts_test.go`) —
a scan-floor assertion (≥10 files walked) guards against the test silently
passing over an empty or wrong directory.

**Media (2026-10-25, asks #576/#590/#594):** the index stays mechanical
although images are now described by a model: the describer lives
in `internal/media` (its own daemon phase, `phaseMediaDescribe`, before
`phaseKnowledgeIndex`), and `internal/kb` only renders the stored rows. The
import scan's forbidden list adds `internal/media` (with its subpackages) and
`internal/prompts`. A description is section text, never a title, link or
section boundary: line breaks fold into spaces and every chunk of it starts
with its label (`kb.MediaImageLabel`, `(continued)` on later pieces; the
link label went with KB-04's replacement, 2026-12-10). Guards added: `TestKB_DescriptionRenderedAsPlainSectionText`,
`TestKB_DescriptionCannotForgeLabel`, `TestKB_LongMediaEveryChunkLabelled`.

## KB-03 — every hit is resolvable

**Status:** Enforced

**Observable:** Every `Hit` returned by `kb.Search` carries a `ref` that
`kb.GetDocument` opens successfully — both from the start and at the hit's
best-matching `chunk` (`from_chunk`) — and a non-empty, non-empty-valued
`anchor` map (a source-native locator: Slack `channel_id` plus `thread_ts` or
`date`, Jira `account_id`+`key`, transcript id, event id, etc.) — never a hit
with nowhere to click through to and nothing to build a link from. The opened
document's `Anchor` matches the hit's `Anchor` exactly. A hit also carries
its best chunk's `chunk_anchor` (e.g. a Slack message ts) and, when the
source has one, a `link` permalink. The chat prompts link a hit through its
`link` when present; for a specific Slack message they strip the `N:`
account prefix from `anchor.channel_id` and take the ts from
`anchor.thread_ts` (threads) or `chunk_anchor` (channel-days) — the Go
prompt `internal/ai/prompt.go` and Swift `ChatViewModel.knowledgeLinkRule`
state the same rule.

**Guard:** `TestKB03_EveryHitOpensAndAnchors` (`internal/kb/contracts_test.go`)
— a fixture covering all twelve `SourceNames()` entries, asserting every one
of their documents is reachable by search and every hit from every source
resolves.

**Media (2026-10-25, asks #576/#590/#594):** a hit found only through an
image description opens like any other: its document is
the parent's, and its chunk anchor is the item's own anchor (the Slack
message ts, the Confluence heading) or the parent's. Guard added:
`TestKB03_MediaSectionResolvable` (`internal/kb/media_test.go`).

## KB-04 — Watchtower never opens a link from synced content

**Status:** Enforced

**Observable:** No `media_items` row of kind `link`, and no image row whose locator is an external `url:`, is ever written: Slack discovery records image files only, Confluence discovery only attachment images (an `<a href>` or an `ac:image` with `ri:url` names no media), mail links were never recorded, and `db.RecordMedia` refuses such a row while recording the rest. Rows an older binary left are deleted by migration 00222 and swept on every daemon media cycle with Knowledge search on (`db.SweepLinkMedia`, before `HasPending`, so an idle cycle sweeps too; a failed sweep writes a `media-describe` `pipeline_runs` row with the error); `ListPendingMedia` never lists one, and a stray link row renders nothing in the index. No non-test Go file under `internal/media` builds or sends an HTTP request, dials or resolves: the only network reads are the source openers, each to its own source's API or file host with that account's credentials. The company deny list (`knowledge.link_fetch_deny_hosts`, a bundle's `link_deny_hosts`) still parses and has no effect.

**Test guards:**
- Guard: `internal/media/kb04_guard_test.go::TestKB04_NoMediaPackageOpensArbitraryURLs` (a source scan over the non-test files under `internal/media`: no `http.Client`/`Transport`/`DefaultClient`/`Get`/`Head`/`Post`/`PostForm`/`NewRequest*`, no `net.Dial*`/`Dialer`/`Lookup*`/`Resolver`; `net/http` itself and `net.ParseIP` stay allowed; the `webfetch` package must not exist); `internal/db/media_test.go::TestRecordMedia_RefusesLinksAndURLImages`; `internal/sync/media_test.go::TestSlackMedia_LinksNeverRecorded`; `internal/confluence/storage_test.go::TestStorageMedia` (a page full of links and external images names no media); `internal/media/confluence_test.go::TestConfluenceRecorder_PageRecordsOnlyAttachmentImages`
- Supporting: `internal/db/link_media_migration_test.go::TestMigration00222_DropsLinkMedia`; `internal/db/media_test.go::TestSweepLinkMedia`, `TestSweepLinkMedia_CleanTableDoesNotWrite`; `internal/daemon/media_test.go::TestPhaseMediaDescribe_IdleCycleSweepsLinkRows`, `TestPhaseMediaDescribe_SweepsLinksAndDescribesImages`, `TestPhaseMediaDescribe_SweepErrorOnIdleCycleWritesRun`, `TestPhaseMediaDescribe_SweepErrorWithPendingStillDescribes`; `internal/kb/media_test.go::TestKB_StrayLinkRowRendersNothing`

**Why locked:** Opening a link from synced content turns any message someone posts into outbound traffic from the owner's Mac (an EDR incident when a colleague named a domain on an IOC list), a zero-click path into a native image parser for whatever a link answers with, and a signal to the link's owner that it was read, for little search value. The owner turned link opening off entirely (target #1251, ask #1168).

**Locked since:** 2026-10-25 (as link-fetch rules); replaced 2026-12-10 (ask #1168)

## Read-only-ness

Not a Knowledge Search contract — `search_knowledge` and
`get_knowledge_document` are `tools.Tool{Access: AccessRead}` registry
entries, covered by DEV-01 (`docs/inventory/dev-surface.md`): both are in
`readOnlyGuardCalls` (`internal/mcp/server_test.go`), so
`TestNoToolMutatesDatabase` and the `query_only=ON` connection-level fence
apply to them the same as every other read tool. This file does not restate
DEV-01.

## Changelog

- 2026-12-10 (no-link-fetch, board #1250/#1251, spec `docs/superpowers/specs/2026-12-10-no-link-fetch-design.md`, **KB-04 replaced, owner approved in ask #1168**): "link fetching reaches only public, non-secret, non-company pages" becomes the stricter "Watchtower never opens a link from synced content" — `internal/media/webfetch`, `linkrule.Fetchable`, `media.OrgDomains`/`RefusedHosts`/`DenyHosts`/`DenySource` and the `media.summarize_link` prompt are deleted, and with them the old KB-04 guards `TestFetchable_*`, `TestGet_*` and `TestOrgDomains_*` (their code is gone; deletion approved in ask #1168). New guards as listed under KB-04. KB-01..03: the media extensions stay for images; their link-summary wording and `kb.MediaLinkLabel` are dropped, no guard relaxed. Feature note: `docs/features/media-knowledge.md`.
- 2026-10-25 (v0.25.0 release audit, **KB-04 added, owner approved in ask #607**): the link-fetch safety rules of #471/#474 are a contract; guards as listed under KB-04. No existing guard changed.
- 2026-10-25 (images and links become knowledge, board #907, spec `docs/superpowers/specs/2026-10-25-media-knowledge-design.md`, **KB-01..03 extended, owner approved in asks #576, #590 and #594**): image descriptions and link summaries render as labelled sections of their parent document (KB-01, re-rendered through `kb_dirty` triggers of migration 00156); the describer stays outside the index and the KB-02 import scan forbids `internal/media` and `internal/prompts` too; a media-only hit resolves and anchors (KB-03). The model-facing reader line (`kb.MediaReaderLine`) is in the main system prompt, the `search_knowledge` description and the workbench skill. Guards added as listed under each contract, plus `TestPromptBlocks_MediaSectionsAreData` (`internal/chat`), `TestSearchKnowledgeDescription_MediaSectionsAreData` (`internal/tools`), `TestWorkbenchSkill_MediaSectionsAreData` (`internal/devpack`). No guard relaxed. Feature note: `docs/features/media-knowledge.md`.

- 2026-10-24 (AI chats feed the knowledge base, spec `docs/superpowers/specs/2026-10-24-chat-knowledge-design.md`, **KB-01 extended, owner approved in ask #551**): the new `chat_artifact` source (`internal/kb/source_chat_artifact.go`) indexes the artifact versions the owner kept (`chat_knowledge_artifacts`, migration 00154): one document per (conversation, artifact key), the kept version only (a newer version is indexed only after **Update in Knowledge**), HTML reduced to text, removed with **Remove from Knowledge** or with the conversation; `code_question` conversations are never indexed. It joins KB-01's rebuild/no-source-write guards (it writes no source table). **Chat-born visibility rule:** the `ideas` source and `search_knowledge` leave out `chat_born = 1` items whose status is `proposed`, `not_now`, `rejected` or `dropped` (`db.KnowledgeVisibleIdeaCond`), so an unapproved item from a chat never surfaces as knowledge; approving it makes it indexable. **Assistant words are never indexed:** an idea document leaves out every chat mention authored by `assistant` (`db.AgentVisibleMentionCond` in `loadIdeaMentions`), and a chat mention's stored quote is the turn's own text, never the model's (ask #516; `TestKB_IdeaDocSkipsAssistantChatMentions`, `TestConsolidate_ChatAttachOnActiveItem_AssistantQuoteNotIndexed`). A kept HTML artifact whose `<head>` is never closed still indexes its body (`TestHTMLToText_MalformedPages`). `search_knowledge`'s source list names `chat_artifact` (`TestSearchKnowledge_SchemaListsEverySource`). No guard relaxed.
- 2026-10-18 (Linear Plan 2 lane 2, board #688/#689, spec `docs/superpowers/specs/2026-10-15-linear-integration-design.md` §6/§8): a fourteenth source, `linear` (`internal/kb/source_linear.go`): one document per Linear issue with its comments, key and **KB-03** anchor `linear:<account>:<key>` / `{account_id, key}`, link = the issue url; a team move re-keys the document (the old key builds to nil and leaves on the reconcile). Guards only grow: KB-03's fixture covers the source (`seedLinear`, query `импортёр*`), KB-01's `kbSourceTables` gains `linear_issues`/`linear_comments`. Workbench/chat-project scopes still match Jira project keys only. KB-01..03 otherwise unchanged.
- 2026-10-17 (in-app help, board #426; owner, ask #244): a thirteenth source, `guide` — the user guide embedded in the binary (`docs/guide`, `internal/kb/source_guide.go`, doc ids `guide:<path>`, cursor = `guide.Hash()` + "@" + the link base `guide.BaseURL(guide.Version)`, so a new release version relinks every page). KB-01 note: this source is rebuilt from the binary, not from database rows, so its rebuild-equivalence holds over the embedded files; it has no `Time` and is exempt from the recency floor (`hitRecency`, `TestSearchGuideNotPenalisedForAge`). `phaseKnowledgeIndex` indexes `guide` even when Knowledge search is off — that run writes no `pipeline_runs` row, and the switch never deletes guide rows (`TestPhaseKnowledgeIndex_DisabledWritesNothing` is narrowed to owner-data sources, `TestPhaseKnowledgeIndexGuideRunsWhenKnowledgeOff`). The empty-index note ignores guide rows. KB-03's fixture covers the source and requires every guide page reachable. KB-01..03 otherwise unchanged.
- 2026-10-18 (source deletions, board #640, ask #342 Q1): KB-01 amended — the limit "a Slack in-place edit/delete older than the 48h tail is caught only by `kb reindex`" is dropped. Migration 00139's triggers mark `kb_dirty` (Slack text/`is_deleted` change, Gmail and Jira-comment delete) and the indexer drains the marks after a source catches up, before the reconcile; a missing source document is a delete. Guard `TestKB01_IncrementalEqualsRebuild` gains an old-message edit in its incremental pass; no assertion weakened. New tests `internal/kb/dirty_test.go`.
- 2026-10-03 (workbench owner asks, PROJ-08 amended in `workbench.md`): `project_doc` indexes every `.md`/`.markdown`/`.txt` file of a workbench folder that git does not ignore (≤ 2000, key `wbdoc:<project_id>:<rel_path>`, the shared `internal/kb/fileset.go` mechanism) instead of attached documents; migration `00100` deletes the old `project_doc:<document id>` entries. KB-01's wording follows ("lists and reads the folder's text files"); its rebuild-equivalence rule and every KB guard are unchanged.
- 2026-10-02 (board target #209): a chat project's chat scopes `search_knowledge` too — `ai session --project-id N` passes `--chat-project N` to the chat MCP server (`tools.Binding.ChatProjectID`), and the project's `slack_channel`/`jira_project`/`confluence_space` pins (`chat_project_sources`, `confluence_space` added by migration 00096) resolve through the same rules as a workbench's sources (`tools.chatProjectKnowledgeScope`, shared `knowledgeScope`) into the same `kb.Request.Scope`/`ScopeOnly`. Outside a workbench session or a project chat nothing changes; `project_doc` stays workbench-only (PROJ-08). KB-01..03 unchanged.

- 2026-10-01 (board target #89): a twelfth source, `project_doc` (attached project documents read from the project folder, `internal/kb/source_project.go`), visible only to its own project's session — `Request.ProjectID`/`DocOptions.ProjectID`, contract PROJ-08 in `projects.md`. The guards only grow: KB-01's `kbSourceTables` gains `projects`/`project_documents` and its incremental pass revises a project document on disk (an mtime-only change); KB-03's fixture covers the new source, searched and opened as the fixture project's session (`ProjectID` changes nothing for the other sources). KB-01's Observable now names the one exception to "adapters read only through the Queryer": this source also reads the attached files (read-only, inside the folder; the daemon skips folders macOS guards — `kb.IndexProjectDocs` is the explicit per-project trigger). `projects`'s delete also removes the project's entries (PROJ-02).

- 2026-10-01 (board target #90): `kb.Request.Scope`/`ScopeOnly` and `kb.Recent` — a project session's `search_knowledge` boosts (or, with `project_scope: only`, restricts to) the documents of the project's Slack channels, Jira projects and Confluence spaces, via one SQL predicate over `anchor_json` (`Scope.predicate`); the boost is a second, scope-restricted retrieval per query fused in at the same weights, and `Hit.in_scope` marks such hits. Outside a project session nothing changes. KB-01..03 unchanged (in-scope hits open and anchor like any other).

- 2026-09-30: a batch's documents are rendered before its write transaction opens (`buildBatch`), and only the writes run inside it (`storeBatch`) — the render used to hold SQLite's write lock for up to a whole 200-document batch, long enough to fail an owner's Approve click in another process with SQLITE_BUSY (backlog `2026-09-30-approving-a-chat-proposal-fails-with-sqlite-busy.md`). Guard `TestRun_RendersOutsideTheWriteLock`. The "Build runs inside the write transaction" v1 limit is retired; KB-01..03 unchanged.

- 2026-09-27 (T13 docs pass): KB-01's Confluence users-arm wording corrected
  — the missed writer is not bounded to "the same second"; `resolveUsers`
  takes `now` once for its whole batch loop, so a `confluence sync --force`
  resolving many users can leave the race open for the entire refresh, not
  an instant. `EXPLAIN QUERY PLAN` guards added for the extsync hot queries
  and the Confluence `Changed` docs-arm join (`internal/extsync/plan_test.go`,
  `internal/kb/source_ext_changed_test.go`); no plan needed a `+col` fix.
- 2026-09-26: initial contracts KB-01..03 (spec `docs/superpowers/specs/2026-09-26-knowledge-search-design.md`).
- 2026-09-26 (final-review fixes): KB-01 extended — thread promotion re-renders the root's channel-day (guard mutation added), cursors compare with `>=` (the same-second-writer limit is gone), title-only documents are indexed (the "title-only docs dropped" limit is gone), non-Slack sources reconcile every run; new documented limits (non-Slack one-range backfill overshoot, `Build` inside the write tx) and the `kb reindex` daemon refusal. KB-03 extended — hits carry `chunk`/`chunk_anchor`, `get_knowledge_document` opens at `from_chunk` (guard extended), and the prompts' link rule no longer builds links from namespaced ids.
- 2026-09-26 (Confluence connector): no contract changed and no guard relaxed — the new `confluence` source (`internal/kb/source_ext.go`, over `ext_*`) joins all three guards: `kbSourceTables` gains `ext_documents`/`ext_comments`/`ext_users` (KB-01's "never writes a source table"), KB-01's incremental-vs-rebuild pass now also renames a comment author, drops a comment and hard-deletes an attachment, and KB-03's fixture covers eleven sources. KB-01 gains the documented Confluence cursor rules (strict, complete-seconds-only, paged users continuation) and re-render limits (mentions, attachment parent title). Contracts for the connector itself: `docs/inventory/external-sources.md` (EXT-01..03).
