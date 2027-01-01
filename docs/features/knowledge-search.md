# Knowledge search

One full-text index over everything Watchtower stores, so the chat and the agents find a thread, mail or ticket by topic. The index is derived and mechanical: it can be rebuilt from the sources and makes no model calls.

Contracts: KB-01..04 in [`docs/inventory/knowledge-search.md`](../inventory/knowledge-search.md). User guide: [Search and knowledge](../guide/features/search-and-knowledge.md). Images: [media-knowledge.md](media-knowledge.md). Deletions and edits: [source-deletions.md](source-deletions.md).

## The index

`internal/kb/` writes `kb_documents`, `kb_chunks`, `kb_fts` (FTS5, porter and unicode61) and `kb_sources` (cursors). Memory is never in it: `memory_fts` and `memory_recall` stay separate.

- **Sources** (`allSources()`, in run order): the built-in user guide, calendar events, workbench folder files (`project_doc`), ideas and decisions, kept chat artifacts (`chat_artifact`), digest topics, stream-digest topics, meeting recaps, meeting transcripts, Jira and Linear issues with comments, IMAP and Gmail threads, Confluence pages, Slack threads and channel-days.
- **Documents.** Each source renders title, meta and ordered sections, packed into chunks of at most 2000 runes (`ChunkChars`). A content hash gates the write: an unchanged render writes nothing. A document with only a title is indexed as its title; only a nil `Build` means gone.
- **Workbench files:** every `.md`, `.markdown` and `.txt` that git does not ignore, visible only in sessions of their own workbench (PROJ-08, see [workbench.md](workbench.md)).
- **Chat artifacts** (`internal/kb/source_chat_artifact.go`): the version that the owner pinned with **Add to Knowledge**, one document per (conversation, key), kinds document, table, code and html (HTML reduced to text). The pin is in `chat_knowledge_artifacts`; the Desktop writes it (`ChatArtifactQueries`, `ArtifactKnowledgeState`). A newer version waits for **Update in Knowledge**. **Remove from Knowledge** or deleting the conversation removes the document. `code_question` conversations are never indexed.
- **Ideas:** unapproved items that were born in a chat are left out here and in every reader that an agent can see (`db.KnowledgeVisibleIdeaCond`, rule in [ideas-decisions-registry.md](ideas-decisions-registry.md)).
- **Images:** `phaseMediaDescribe` runs before the index, and `internal/kb/media.go` renders the described images as labelled sections of their parent's Slack, mail or Confluence document (`kb.MediaImageLabel`, `kb.MediaReaderLine`). Watchtower never opens a link from synced content (KB-04).

## Indexing

The daemon's `phaseKnowledgeIndex` runs `kb.Run` in each cycle with a 60 s budget (`kbCycleBudget`).

- **The budget is checked only between change-ranges of a source.** A range in flight completes, so the overshoot is one range and the index never stops making progress. Slack is read by `messages.rowid` in ranges of 20,000; every other source lists its changes in one range, so its first index can overshoot by the whole source. The one exception is the pages of a renamed Confluence user, listed at most 5,000 at a time (`extUserPageSize`) and resumed from the cursor.
- **Cursors.** Slack uses the rowid plus a rescan of the last 48 h for edits and deletions in place. Most others use `updated_at`, `synced_at` or `created_at`, compared with `>=`, so a write in the same second is never missed; the hash gate makes the repeat free. Confluence compares strictly (`>`) and lists only seconds that are over (`horizon`), so an idle cycle lists nothing. Every Slack reply also marks the channel-day of its thread root, so a root that became a thread leaves its day document.
- **Reconcile** deletes the documents whose id the source no longer reports: in every cycle, and for Slack once per UTC day.
- **`kb_dirty`** marks changes that cursors cannot see (an old Slack edit or tombstone, a deleted Gmail message or Jira comment). `drainDirty` (`internal/kb/dirty.go`) runs after a source catches up and before its reconcile. A key marked again during the drain waits for the next run.
- **The write lock.** A batch is rendered before its write transaction opens (`buildBatch`, then `storeBatch`), so indexing never holds SQLite's write lock while it renders.
- **Shutdown.** The cursor is saved only with the batch that moved it, so the next cycle resumes. A shutdown in the middle (`isBenignShutdownErr`) is not recorded as a pipeline error.

## Search

`kb.Search` takes up to 5 queries.

- Per query, an AND match takes the top 50 chunks by `bm25(kb_fts, 4.0, 1.0, 2.0)` (title, body, meta); an OR match fills in when AND finds few.
- All queries are fused by weighted RRF (k = 50, AND 1.0, OR 0.5) and grouped into documents. The rank is the fused score × recency, `max(1/(1+0.5·age_years), 0.75)`.

## Where it is used

- **Tools** `search_knowledge` and `get_knowledge_document` (`internal/tools/knowledge.go`, `AccessRead`). A hit carries its best `chunk` and `chunk_anchor`; `get_knowledge_document` opens at `from_chunk`, with `max_chars` capped at 50000.
- **CLI** `watchtower kb status|reindex|search`. `kb reindex` refuses while the sync daemon runs, unless `--force`.
- **Chat prompts** send a topical question to `search_knowledge` first: Go `internal/chat/blocks` and `internal/ai/prompt.go`, and the prompts of the Desktop's own chat surfaces (track, target, idea, meeting).
- **The link rule** is a Go and Swift dual path (`internal/chat/blocks`, `ChatPromptRules.knowledgeLinkRule`): use the hit's `link`; for one Slack message use `anchor.channel_id` without its `N:` prefix plus `anchor.thread_ts` or `chunk_anchor`.
- Search results say "slack NN% indexed" only while the index is behind the sync by more than one 20,000 range; `kb status` shows the exact figure.

## The feature switch

Feature `knowledge-search` (`CostMedium`, config `knowledge.enabled`, default on).

- **Off:** the owner's data is not indexed and images are not described, but the stored index stays readable (FEAT-01, FEAT-02). The built-in guide is still indexed (`kb.GuideSource`), and `kb.PruneUnindexedDirty` removes marks of sources that were never indexed. On an always-on host the phase can run as if the switch were off (`knowledgeOffOnAOH`).
- **On again:** the index resumes from its cursors. The fast-forward hook moves the media start mark to now (FEAT-03), so images that arrived while it was off are never described.

## On This Mac Only

`Request.Hidden` and `DocOptions.Hidden` name the sources kept on this Mac ([local-only-raw-data.md](local-only-raw-data.md)). Their documents, ideas that quote them and artifacts that the local model wrote are left out in SQL (`kb.HiddenSources`).

- **Origins.** `rawOrigins` (`internal/kb/hidden.go`) is the one table from an index source or `idea_mentions.source` to the setting. A name missing there is hidden while anything is kept (`TestRawOrigin_EverySourceIsClassified`).
- **Ideas are judged by their live quotes.** While anything is kept, an idea's document is shown only if the idea exists, is not merged, and the indexed text is exactly what the live rows render (`ideaTextIsCurrent`). An idea that changed since the last index run stays hidden until the next one, or for good with knowledge search off.
- **Therefore a write that changes an idea's text without moving its `updated_at` must mark it in `kb_dirty`.** `db.MergeIdeaTx` marks the idea that receives the quotes; the always-on hub's Apply marks every applied idea and quote.
- **Artifacts** are judged by the answer that made the kept version (`notLocalArtifact`). While anything is kept, one written by the local model is left out, and so is one whose indexed text is of an earlier keep, until the next index run.

## Limits

- No vectors: search is by words, not by meaning.
- A deleted Slack message leaves search within one cycle, but a hard-deleted Slack document waits for the daily reconcile.
