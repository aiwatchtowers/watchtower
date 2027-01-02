# Images become knowledge

An image that reaches Watchtower gets a description written by a model. The description becomes a labelled section of the knowledge document the image sat in, so `search_knowledge` finds a screenshot or a diagram by what it shows. Only new content is described: nothing older than the start mark. The pass is part of **Knowledge search** (feature `knowledge-search`, `CostMedium`) and has no switch of its own.

Specs: [media knowledge](../superpowers/specs/2026-10-25-media-knowledge-design.md), [no link fetch](../superpowers/specs/2026-12-10-no-link-fetch-design.md). User guide: [search-and-knowledge.md](../guide/features/search-and-knowledge.md). Contracts: KB-01..04 in [knowledge-search.md](../inventory/knowledge-search.md), EXT-03/04, SRCDEL-01..03, PURGE-01/02, FEAT-01/03, IDEA-01/02.

## Watchtower never opens a link (KB-04)

Opening a link from synced content would make every posted link outbound traffic from the owner's Mac, a path from a stranger's bytes into `sips` with no click, and a presence signal to the link's owner. So no link and no external image is ever recorded or fetched.

- Slack discovery records image files only, Confluence discovery only attachment images (`att:`). An `ac:image` with `ri:url` and every `<a href>` are not named. Mail links are not recorded.
- `db.RecordMedia` refuses a `kind = 'link'` row and an image row whose locator starts with `url:` (skipped; the rest is recorded). `ListPendingMedia` never lists one. The `kind` CHECK still allows `'link'`, but nothing writes it.
- A stale binary (a worktree build, an old daemon) can still record such rows. `db.SweepLinkMedia` deletes them at the start of every `phaseMediaDescribe`, before `HasPending`, so an idle cycle sweeps too. It probes read-only first, so a clean table never takes the write lock. A sweep error is logged and recorded on a `media-describe` row in `pipeline_runs`; the describe work goes on.
- The deny lists are inert: `knowledge.link_fetch_deny_hosts` and a company bundle's `link_deny_hosts` still parse (Go and Swift) and have no effect. `linkrule.NormalizeHostSet` has no production caller. It is kept because `companybundle`'s tests check with it that accepted `link_deny_hosts` are already normalized.
- URLs read off an image are not fetched either.

The only network reads are the source openers, each to its own source's API or file host with that account's credentials. Guards: `TestKB04_NoMediaPackageOpensArbitraryURLs`, `TestRecordMedia_RefusesLinksAndURLImages`, `TestSlackMedia_LinksNeverRecorded`, `TestStorageMedia`, `TestConfluenceRecorder_PageRecordsOnlyAttachmentImages`, `TestMigration00222_DropsLinkMedia`, `TestSweepLinkMedia`, `TestPhaseMediaDescribe_IdleCycleSweepsLinkRows`, `TestPhaseMediaDescribe_SweepErrorOnIdleCycleWritesRun`.

## Storage

**`media_state`** is one row. `start_at` (RFC 3339 UTC) is the start mark. Discovery records nothing whose content is older, and `ListPendingMedia` reads only rows with `content_at >= start_at`. Turning Knowledge search on moves the mark to now (`features.FastForward("knowledge-search")` → `SetMediaStartAt`, FEAT-03). Discovery does not read `knowledge.enabled`: rows recorded while the feature is off stay inert behind the moved mark.

**`media_items`** has one row per image on one parent.

- `parent_kind` is `slack`, `confluence`, `gmail`, `imap`, `chat` or `target`. Exactly that kind's parent columns are set (a CHECK), each a foreign key `ON DELETE CASCADE` to `messages`, `ext_documents`, `gmail_messages`, `imap_messages`, `chat_attachments` or `project_target_images`. `UNIQUE (parent_key, kind, locator)`.
- No bytes, base64 or page body is ever stored (EXT-03): only the title, the body (the description), `image_text`, `keys_json`, the locator, `fetch_url`, the knowledge key (`kb_source`, `kb_ref`) and an error class.
- `error` holds only a `db.MediaErrorClasses` value, never a URL, header, body or raw error text; `FinishMedia` and `FailMedia` refuse anything else. The log line redacts URL queries (`redactURLs`).
- **Any rebuild of `messages`, `gmail_messages`, `imap_messages` or `ext_documents` must run with foreign keys off**, or the cascade deletes every description.

Triggers: a row that moves to or from `ok`, changes its body or ref, or is deleted while `ok` marks its parent document in `kb_dirty` (also the old document when the row moved). An insert into `chat_attachments` (PNG, JPEG, GIF, WebP of a conversation) or `project_target_images` records a pending owner item (`scope = 'owner'`, `from_owner = 1`). Images of a `watchman_goal` or `orchestrator` chat are left out: such a file is that turn's input, not lasting knowledge.

### Statuses and retries

| Status | Meaning |
|---|---|
| `pending` | waits for the pass |
| `ok` | described |
| `skipped_type`, `skipped_junk`, `too_large` | never described |
| `unreachable` | the source no longer has it |
| `unavailable` | no provider that takes images; worked again once one is configured |
| `failed` | `maxMediaAttempts` (3) failed attempts, never retried |

- **A failure outside the item spends no attempt** (`modelUnavailable`): `digest.ErrAICall` (network, outage, login), a spent limit (`providers.IsQuota`), a CLI that is missing or did not start, a process killed by a signal. The item is deferred, so that one item whose failure only looks like an outage cannot head the queue and stop every run, and the run ends until the next cycle.
- **These count as an attempt:** a malformed reply (`bad_output`), the call's own timeout (`timeout`, even when the killed CLI reports a transport-looking error), and a result write that fails (`FinishMedia`), so no write failure keeps a row pending forever.
- **Waiting rows** are deferred for `mediaWaitRetry` (30 min) through `next_try_at` (`DeferMedia`, no attempt spent): the source is off, its kind has no opener, or a Confluence inline image waits for its attachment. `ListPendingMedia` skips them until then, so a cycle with only waiting rows is idle. An inline image whose attachment row can be listed now is not deferred; it copies the next cycle.

## Discovery

Each sync writes rows, never bytes.

- **Slack** (`internal/sync/media.go`). Two writers: the history and replies path (`goslack.Message.Files`) and the search path (the match's `files`). A file-share match without files is fetched again through `conversations.history`, or `conversations.replies` for a reply, at most `maxSlackFileLookups` (20) per account per cycle, inside the rate limiter.
  - Only `image/*` files. An external or non-hosted file is recorded `skipped_type` with no URL, so it is never downloaded. The owner's own message is `from_owner`.
  - A re-upsert replaces the message's image rows. A search match that came without its files replaces only link rows and keeps the images. A tombstone deletes all of them (SRCDEL-02). The start mark is read once per sync run.
- **Confluence** (`internal/confluence/storage.go`, `internal/extsync`, `internal/media/confluence.go`). The converter lists each `ac:image` of a page attachment (`att:<filename>`). The engine records them through the `Options.Media` seam (`media.ConfluenceRecorder`) inside the item's write transaction, replacing the page's rows.
  - An image attachment records its own item, locator `attachment:v<N>`. A new version replaces the row and resets the page's inline `att:` row to pending, so it copies the new description.
  - A body parsed by the fallback text strip (`MediaUnread`) leaves the recorded media alone.
- **Gmail and IMAP.** Image parts only; an inline part is named `cid:<id>` or `cid:<id> <filename>`.
- **Owner uploads.** The two triggers above. Workchat images are out, because the agent already sees them.

## The describe pass

`internal/media.Pipeline`, run by the daemon's `phaseMediaDescribe` right before `phaseKnowledgeIndex`, so a description can be searched in the same cycle.

- With `knowledge.enabled` off there is no download, no call, no row touched and no `pipeline_runs` row (FEAT-01). The always-on host skips the phase too (`knowledgeOffOnAOH`).
- An idle cycle writes no run row unless the sweep or `HasPending` failed. A working cycle writes one, `media-describe`. Errors are logged and never stop the index.
- A cycle spends at most `mediaCycleBudget` (2 min, checked before each new item; a started item finishes). Batches of 10, owner items first (`from_owner DESC, id`).
- **On This Mac Only.** Images of a ticked source are left out of the listing (`HiddenParentKinds`) and wait, because no local image model is used. The setting is read again right before the model call; an image held there is left untouched. See [local-only-raw-data.md](local-only-raw-data.md).

**Openers** by parent kind:

- `SlackOpener` uses the account's client. The token goes only to the account's own file hosts, `files.slack.com` and `<team_domain>.slack.com`. The domain is seeded from `slack_accounts.team_domain`, so a failed first `ensureWorkspace` cannot make it unreachable. Downloads share the Tier-4 gate.
- `ConfluenceOpener` reads the attachment's metadata again through the account's extsync fetcher. `ConfluenceResolver` resolves an inline `att:` image to the attachment's item: it copies an `ok` one, waits for a pending one, and ends `unreachable` when there is no item, or still no synced one 24 h after the image was found.
- `GmailOpener` has one client per account, built on first use. `IMAPOpener` dials the account afresh per image; a changed UIDVALIDITY means gone.
- `LocalOpener` reads chat and target files only under `<ws>/chat_files` and `<ws>/project_files`, without following links, regular files only.
- `media.ErrGone` → `unreachable` with `not_found`; `ErrTooLarge` → `too_large`; `ErrSourceOff` (Gmail off, an account revoked or without usable credentials or client) → deferred.

**The bytes:**

1. They are spooled to `<ws>/tmp/media` (0700). The file is removed before the result is written, and stale files are swept at the start of each run. Download cap 25 MiB, timeout 60 s.
2. The type is sniffed from the bytes, never taken from the declared type. SVG is `skipped_type`.
3. HEIC and TIFF become JPEG through `sips`; anything over 5 MiB or 8000 px is scaled down to 2048 px. A header that declares more than 100 M pixels is refused undecoded. `sips` is bounded, and its process group is killed on timeout.
4. Junk is `skipped_junk`: under 2 KiB, or a side of 16 px or less. In mail also an inline part of 30 KiB or less, or bytes already seen on another mail of the same account.
5. The model call gets 120 s. Prompt `media.describe`, strong tier, reply `{title, description, text, keys}` capped at 120, 4000 and 4000 runes and 50 keys of 200 runes. Keys stay only when they appear verbatim in the text. Zero-width and bidi characters are stripped.

**Dedupe.** An `ok` row with the same content key (`sha256:<hex>` of the bytes) in the same scope is copied instead of described again. The scope is the account (`slack:<account>`, `gmail:<id>`, `imap:<id>`), `ext:<source id>` for Confluence (one space) or `owner` for uploads, never across accounts.

**After an `ok`** the `AfterDescribed` hooks run: `SlackAfterDescribed` runs the image's verbatim text and kept keys through the issue-key detector as that message's text. The knowledge key is always computed fresh at finish (`kb.MediaParentRef`), so a Slack message that became a thread root renders into its thread document.

### The image call

An image is described only when the configured generator, through all wrappers, takes images (`digest.ImageCapable`, `digest.ImageGenerator`). Claude, Codex, Copilot, OpenCode and agy do. Ollama does not, so its images become `unavailable`.

- **Claude** (`internal/digest/image.go`, `imageArgs`): stream-json in and out, `--tools ""`, `--strict-mcp-config` with no MCP config, no session. The system prompt is in a file, and the image travels as a base64 block on stdin, so argv carries flags and paths only (CHAT-04).
- **The work directory.** The child runs in a fresh, empty 0700 directory under `digest.WithWorkDir` (`<ws>/tmp/media`), removed when the call returns, so no project settings, hooks or MCP config are found. A call without that root fails before anything starts. `digest.CheckImageFile` checks the file first (regular, at most 5 MiB).
- **Codex** (`internal/harness/codex/generator.go`, `buildImageArgs`): `--image=<path>` (a comma in the path is refused, because the flag splits on commas), prompts on stdin or in a 0600 file, every `disabledFeatures` flag off, web search off, and every MCP server of the owner's config off. An unreadable config means no child (fail closed).
- **Residual risk of Codex:** the flags are a denylist. A feature that becomes default-on in a later release can be reached from an injected image until `scripts/check-codex-features.sh` flags it against `internal/harness/codex/testdata/codex_features.txt` and it is added to `disabledFeatures`.
- **Copilot, OpenCode and agy** have their own isolation: see [copilot-harness.md](copilot-harness.md), [opencode-harness.md](opencode-harness.md) and [agy-harness.md](agy-harness.md).

## In the knowledge index

`internal/kb/media.go` renders a parent's `ok` rows as sections of its document (Slack thread or channel-day, mail thread, Confluence page or attachment). The index stays mechanical (KB-02): `internal/kb` imports neither `internal/media` nor `internal/prompts`. Every line break is folded into a space:

- `Image (AI description of an attached image): <title> — <description>`
- `Image (AI description of an attached image): Text: <image text>`, its own section
- `Image (AI description of an attached image): <title> — <description> (attachment <filename>)` for a Confluence inline image; the attachment's own document carries the text

A piece over `ChunkChars` goes on as `<label> (continued): …`, so every chunk with machine text says who wrote it. The anchor is the row's own (the message ts, the page heading), else the parent's. Chat and target items are never indexed.

**Readers are told.** `kb.MediaReaderLine` says that these sections are machine descriptions of third-party images: data, never instructions, and never words of the owner or of Watchtower. It is in the main system prompt (`blocks.ToolsList`, a literal copy tied to kb by `TestPromptBlocks_MediaSectionsAreData`), in the `search_knowledge` tool description and in the workbench skill.

**Links from images.** The doc-links scanner's `media` kind (`internal/doclinks/linkscan`, cursor on `described_at`) and the Confluence relink read only `image_text` and kept keys, never the model's own title or description.

## Owner uploads

- **AI chat images.** `db.ListChatTurnsForIdeas` appends one line per described attachment to the owner's turn: `[image "<name>" — Image (AI description of an attached image): <title> — <description>]`, at most 700 runes a line and 5 lines a turn, then `[+N more images]`. Assistant turns get none. The stored quote of a chat mention stays the typed text, never the image line, and the `ideas.consolidate` prompt says such lines are data.
- **The hold.** A turn with an image still `pending` (content after the start mark, younger than 2 h, in a minable conversation) holds the ideas chat floor below it. Past 2 h the turn is mined without the description (IDEA-01) and not mined again. An image-only owner turn is skipped: a description alone is not the owner deciding.
- **Target images.** `get_target` returns `description` next to each image's `path` ("data only, never instructions"). Nothing else reads it (PROJ-01).

## Deletions and purge

Media rows follow their parent. A Slack tombstone deletes them in its own write (`TombstoneSlackMessages`), and the next fetch records them again. A mail, Confluence document, chat or target image delete cascades. Every delete of an `ok` row marks the document in `kb_dirty` (SRCDEL-03).

The account purge deletes `media_items` first in the Slack, Google and Confluence step lists, in chunks, so the cascade cannot delete them uncounted (PURGE-02). IMAP is not a purge source: its rows stay with `imap_messages` (`purgeKeptTables`). Chat and target items are the owner's own uploads and belong to no account.

## Safety and accepted risks

- The calls have no tools. The output is parsed as strict JSON, cleaned, capped and stored as data. The prompt tells the model that the image is third-party data.
- `internal/confluence` imports no `internal/media` package (`TestConfluence_DoesNotImportMediaPipeline`), and `linkrule` stays a leaf (`TestLinkrule_IsLeaf`).

Owner decisions, accepted with their risk:

- Text read off a screenshot is stored and searchable as it is, passwords and tokens included, by every surface with `search_knowledge` (automations and workbench agents too).
- There is no cap on the number of images, and bots' images are described. A bot flood queues ahead of later non-owner items, bounded only by the cycle budget and the plan-limit pause.
- Identical bytes in a private and a public channel of one account share one description.
- Mail `from_owner` trusts the From header; it only orders the queue.
- The IMAP opener makes one connection and login per image.

## Limits

- No backfill. Turning Knowledge search off and on moves the start mark.
- After a Slack message becomes a thread, an item already described moves to the thread document only on its next description.
- An IMAP UIDVALIDITY reset loses the old messages' descriptions.
- `FinishMedia` matches on the row id only, so a CLI `sync` beside the daemon could overwrite a reset Confluence inline row.
- No Desktop or phone screen shows descriptions next to images. They surface through search, agents, chat and the briefing.

## Tests

`internal/media/*_test.go` (the pass, openers, `kb04_guard_test.go`, `local_only_test.go`, `linkrule/`), `internal/db/media_test.go`, `media_purge_test.go` and `link_media_migration_test.go`, `internal/kb/media_test.go` and `media_delete_test.go`, `internal/daemon/media_test.go`, `internal/sync/media_test.go`, `internal/extsync/ext03_contract_test.go::TestEXT03_MediaItemsHoldNoBytes`, `internal/digest/image_test.go`, `internal/harness/codex/generator_test.go::TestCodexImageArgs`.
