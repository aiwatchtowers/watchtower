# Confluence knowledge connector

Syncs the Confluence Cloud spaces the owner picks into the same index as Slack, Jira and mail (`internal/kb`, `search_knowledge`): pages, blog posts, comments and the text of attachments. It signs in with the connected Atlassian site, uses no AI, and does nothing until a space is selected.

- Editing a page from the chat is a separate feature: [confluence-page-editing.md](confluence-page-editing.md). Images in pages: [media-knowledge.md](media-knowledge.md). The index: [knowledge-search.md](knowledge-search.md).
- Spec: `docs/superpowers/specs/2026-09-26-confluence-knowledge-connector-design.md`. Contracts: `docs/inventory/external-sources.md`.

| Package | Job |
|---|---|
| `internal/extsync` | the generic sync engine; knows nothing about Confluence |
| `internal/confluence` | HTTP → `extsync` values, storage XHTML → sectioned text |
| `internal/extract` | attachment bytes → text |
| `internal/doclinks`, `internal/doclinks/linkscan` | links between sources |
| `cmd/confluence.go` | CLI verbs, wiring of the engine |

## Data

- `ext_sources`: one row per selected space. It holds a cursor and a token per stream (pages, comments, attachments), `backfill_done`, `last_reconcile_at` and `status` (`ok`, `error`, `needs_consent`, `revoked`). A CHECK allows only the provider `confluence`.
- `ext_documents`: pages, blog posts and attachments, key `(source_id, ext_id)`. `sections_json` is the text; `extract_status` and `extract_attempts` track extraction; `children_changed_at` marks a change of comments only.
- `ext_comments`: key `(source_id, ext_id)`. `ext_users`: display names, key `(provider, ext_user_id)`.
- `ext_link_state`: cursors of the link scanner.
- Attachment bytes are never stored, only the text (EXT-03).
- Writers: the daemon phase `phaseExternalSync` and `confluence sync` run the engine; `confluence select` and `unselect` write `ext_sources`. `confluence sync` refuses while the daemon runs, unless `--force`.

## The sync engine (`internal/extsync`)

It drives a `Fetcher` (`Containers`, `Changed`, `All`, `Fetch`, `Comments`, `Download`, `Users`) for each enabled source.

### Streams and budget

- The token of a stream is `<since or empty>|<provider's page token>` (`stream.go`). A resumed pass uses the `since` it started with, not the cursor that moved since, so nothing between the two is skipped.
- A cycle makes **at most two passes** per stream. A fresh pass that completes ends it; a resumed pass that completes is followed by one fresh pass. This holds however many pages the 1-minute cursor overlap lists again.
- The budget is 90 s per cycle and is checked only between batches, so a started batch always commits. A cut moves which source starts next (`Engine.startAt`), so one large backfill cannot starve the others.

### Version gate and retries

- An item whose remote `version` equals the stored one is never fetched again. This makes every overlap free.
- A poor result (a passing failure or `ocr_pending`) keeps the last good text and stores the tried version in `meta_json.pending_version` (`pending.go`), so a repeated listing does not download it again.
- Only `revisitAttachments` retries such rows (chunks of 20, its own budget check), at most 3 attempts (`extract_attempts`).
- The third attempt on a **new** version writes that version with whatever it got, because the old text belongs to a version that is gone. A poor retry of the stored version never overwrites its text.

### Extraction

- Attachments are downloaded and extracted **one at a time** (`extractAll`); only metadata is fetched 4 at once. So the daemon never runs several Vision or PDF helpers, and a cycle runs over its budget by at most one attachment.
- One attachment's extraction is bounded by `extractDeadline` (8 min). Past it the attachment is a passing failure, never a batch error. A guard test derives the lower bound from the extractor's own timeouts.
- Helpers run at nice 10 through `/usr/bin/nice` (`internal/extract/helperexec.go`). **Do not move them to the macOS background band:** it also throttles disk reads, and the helpers run under fixed timeouts.

### Daily reconcile

`All` lists ids and versions once per UTC day per source. A failed one waits 4 hours (`reconcileRetryAfter`, kept in memory, so a restart or `confluence sync` tries at once).

- **A stored id that is absent remotely is deleted.** This is the whole permission model: a page the owner can no longer open stops being listed.
- **Child listings are not trusted** (`reconcile_guard.go`), because Confluence lists comments and attachments from a search index that lags. First the space is read again by its stable id, and a renamed key or name is stored.
- If a child listing is empty, or lacks more than half of the stored children whose page is still listed, only children confirmed gone one by one are deleted, at most 50 per reconcile (`reconcileVerifyCap`; the window moves each day). The others stay and the decision is logged. A child whose page is not listed always goes with the page.
- **Missing items come back** (`recoverListed`, `reconcile_recover.go`): a listed item that the store lacks or holds at an *older* version is fetched, so a page whose restriction was lifted returns without an edit. A listing that is older than the store is ignored.
- Recovery works in chunks of 20 under the budget; the first chunk always runs. A cut keeps the listing in memory (`Engine.pendingRecovery`) and goes on next cycle; a restart drops it, and the next daily reconcile lists again. A failing chunk is retried item by item, and a failing item waits for the next reconcile.
- Comments are reconciled in the same pass, because a deleted comment changes neither its page's version nor `Changed`. Each parent that lost one gets `children_changed_at` and is linked again.

### Status

- `ErrAuthRevoked` stops all sources of the account for the cycle (`revoked`). A 403 for a missing scope is `needs_consent`. Anything else is `error`.
- A clean pass writes `ok` back. Unlike the Jira sync, the engine may do that, because it owns the whole result.
- Links and hint texts come in through `Options.Relink` and `Options.Hints`, never by an import (EXT-04).

## The Confluence fetcher (`internal/confluence`)

- It knows only the GET-only seam `confluence.API` (`GetJSON`, `Download`; EXT-01).
- Changes come from REST v1 CQL search, the only delta listing Confluence Cloud has. `since` is moved back 24 hours (`cqlOverlap`): CQL reads dates in the user's own time zone, which the fetcher never learns.
- Bodies come from v2; attachment download uses the v1 path; ancestors come from a CQL search with `expand=ancestors`, because v2 gives only their ids, under a scope we do not ask for.
- **`All` for pages uses the v2 space listing, not CQL,** because CQL leaves out archived pages. Otherwise a reconcile would delete what the delta wrote.
- An edit of an **archived** page is not seen by `Changed`; the daily reconcile fetches it within a day.
- The converter splits at h1–h3 and keeps Confluence's own heading anchor (`chunk_anchor`), renders tables, lists and macros, turns user links into names from `ext_users` (unknown → `@user`) and a Jira macro into its issue key. A page body is cut at 1,000,000 runes.

## Text extraction (`internal/extract`)

A library with no database and no network. An unknown type is `skipped_type`; the file is still found by its name and its page's title.

- **Plain text, md, csv, json, xml, html** are read directly.
- **docx, xlsx, pptx** are parsed in the daemon itself, so the caps are needed: caps against zip bombs, XML nesting of 256 elements (`failed`) and one token of 4 × `MaxTextRunes` bytes (`too_large`). `encoding/xml` limits neither.
- **PDF text** is parsed in a helper process that can be killed (the hidden `watchtower extract-pdf-text`, `pdfhelper.go`), because the parser can loop forever on a broken page tree. The child ends itself 10 s after its deadline if the parent died.
- A helper timeout, crash or non-zero exit is a passing error and is retried. Oversized or malformed output is a final `failed`. A page whose text cannot be read goes to OCR.
- **OCR** of images and of PDF pages without text uses the `watchtower-ocr` Vision helper, in batches of 10 pages with 60 s each: a whole scan in one call always timed out.
- Before each run the helper's signature is checked (Developer ID, our own Team ID; `ocr_verify.go`). A mismatch, or our own signature that cannot be read, **fails closed**. A shutdown cancels the check and caches no verdict.
- Helpers read only files that Watchtower put under `<workspace>/tmp/extract/` (0700, files 0600). Each is removed on every return path, and a sweep at the start of every engine run removes what a crash left.

## Links between sources

- **Confluence → Jira:** issue keys in the text (`internal/jirakey`'s `KeyRegexp`) become `doc_links` rows to `jira_issue`. The engine calls the hook `doclinks.LinkConfluenceDoc` inside its own batch transaction.
- **Slack, Gmail, IMAP, Jira → Confluence:** page URLs become `doc_links` rows to `confluence_page` with `to_ref` `<cloud_id>:<page_id>`. `linkscan.ScanSources` walks each kind from its own cursor, at most 20 s per cycle (`docLinkScanBudget`). Slack's cursor is `messages.rowid`; the others use `<synced_at>|<rowid>`.
- `linkscan` is a package of its own because it imports `internal/kb`, which `internal/extsync` must never reach (EXT-04).
- A one-time backfill links documents stored before the hook existed. Its progress is the `ext_link_state` row `ext_relink`.

## Sign-in and scopes

- Confluence uses the Jira account's OAuth grant. Its read scopes (`ConfluenceScopes`, `internal/jira/scopes.go`) are asked for **only on request**: `jira add --with-confluence`, `jira login --account N --with-confluence`. A Jira-only account sees no change on the consent page.
- **A plain `jira login` of an account that uses Confluence asks for both** (`jiraReloginOptions`): the new grant replaces the old one, so a Re-login would otherwise strip Confluence. An account uses Confluence when its stored grant has the scopes or it has `ext_sources` rows. A stored token that cannot be read is warned about and never blocks the login; only a failed lookup of the selected spaces does.
- **Calls go through the account's own `*jira.Client`** (`Client.Confluence()`), so both share one guarded refresh. Two refreshers on the same rotating Atlassian token would revoke each other.
- An account signed in with an API token enables Confluence with `jira login --account N --api-token-stdin --with-confluence`.
- A grant without the scopes sets every space of the account to `needs_consent` with a hint. A token that cannot be read is `error`, because a new consent would not fix it (`Options.ScopesOK` returns `(bool, error)`). The Jira account's own status does not change.
- `jira add --with-confluence` tries once more with the Jira scopes alone when Atlassian refuses the wider set (`jira.ErrScopeRefused`), and says "Jira connected; Confluence isn't enabled for this Atlassian app." `jira login` has no such retry.
- **Outside the code:** the Confluence API with these scopes must be enabled on the Atlassian OAuth app. Otherwise consent leaves the scopes out without a word and every space stays `needs_consent`.

## Feature flag and daemon phase

- Feature `knowledge-connectors`, config `knowledge.connectors.enabled`, on by default. Off: `phaseExternalSync` returns at once (FEAT-01), and synced rows and the index stay readable (FEAT-02). On again: it goes on from the stored cursors.
- `phaseExternalSync` runs after `phaseJiraSync`. It writes nothing, not even a `pipeline_runs` row, while no selected space can run (`Engine.HasRunnable`: enabled, and its account has a fetcher).

## CLI `watchtower confluence`

- `spaces [--account N] [--json]`, `status [--json]`, `access [--json]`, `select KEY…`.
- `select --recent` picks the spaces with pages the owner changed or viewed in the last 90 days: one GET-only CQL search (`Fetcher.RecentSpaceKeys`), newest first, at most 5 spaces. None found prints a hint and exits 0.
- `unselect KEY…` deletes the row and its `ext_*` rows, locally only. With `--account` it also takes a **removed** account; this is the only way to drop that account's spaces, and `jira remove` and `jira logout` print the exact command.
- `sync` runs now. A failing space does not stop the next; the command exits non-zero if any failed.

## Desktop

- Connections → Jira has a **Confluence** section per enabled site (`ConfluenceSpacesSection`, `ConfluenceSpacesViewModel`): spaces with toggles, a status for each, and **Grant Confluence access** on `needs_consent` (a Re-login with `--with-confluence`). Selecting a space asks the daemon to sync now.
- While a sign-in waits, the section shows the waiting line with **Cancel** (`isWaitingForSignIn`). Cancel says nothing and reads access and spaces again once the killed process has ended. Spec: `docs/superpowers/specs/2026-11-21-sign-in-cancel-design.md`.
- The Add Jira Site sheet has **Also connect Confluence**, on by default: it adds `--with-confluence` and then runs `select --recent` for the new site, unless the feature is off or the grant lacks the scopes ([onboarding-v2.md](onboarding-v2.md)).

## In search

- `search_knowledge` takes the source `confluence`. A hit's `link` is the page or attachment URL, its `chunk_anchor` the heading.
- `get_task_context` has a capped Confluence section (`internal/tools/taskcontext_confluence.go`): pages from `doc_links` first (`Via: "link"`), then search hits (`Via: "search"`), without repeats.

## Contracts and guards

- **EXT-01** the sync path is read-only: `TestEXT01_ConfluenceAPIIsGETOnly`, `TestEXT01_FetcherReachesOnlyTheGETAPI`, `TestEXT01_FetcherCannotReachPut`.
- **EXT-02** unselect leaves no row and, after one index cycle, no hit: `TestEXT02_UnselectLeavesNoRowsAndNoIndex`. `jira remove` deletes nothing: the spaces stay searchable and are no longer synced.
- **EXT-03** attachment bytes are never kept: `TestEXT03_BinariesNeverPersisted`, `TestEXT03_MediaItemsHoldNoBytes`.
- **EXT-04** the engine imports no Atlassian, link or AI package: `TestEXT04_EngineImportsNoLinkOrAIPackages`.

## Limits

- `linkscan` only moves forward: an edit that adds or removes a Confluence URL in a row already scanned is never seen.
- Comments cost N+2 requests per page, one after another.
- The OCR helper's memory has no cap.
- A metadata `Fetch` error fails its whole batch, not one item.
- Attachments and comments of an archived page are not in CQL's listing, so a reconcile deletes them; the guard keeps them only on a day the listing looks poor. A recovered archived page brings its comments back until the next reconcile.
- Only the first page of labels is read.
- `jira remove` and then `jira add` of the same site makes a new account. Selecting the same space again syncs it twice and gives double hits, until the old account's spaces are unselected.
