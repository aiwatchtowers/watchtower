# Watchtower never opens links from synced content

**Board:** #1250 (group), #1251 (this change). **Feature note:** `docs/features/media-knowledge.md`.

## Why

The media-knowledge pass ("Images and web links become knowledge", 2026-10-25) opens public web links found in Slack messages and Confluence pages from the owner's machine and asks a model for a short summary. In practice:

- **It turns every link someone posts into outbound traffic from the owner's laptop.** A colleague naming a suspicious domain in a channel makes the daemon connect to it, and the company's EDR raises an incident against the owner's machine (this happened; the trigger was a domain on an IOC list).
- **It is zero-click attack surface.** A link that answers with an image is downloaded and, for HEIC/TIFF or a large picture, handed to `/usr/bin/sips` (Apple ImageIO, a native parser with exploited zero-click history). Anyone who can post in a channel the owner reads — Slack Connect included — can make the daemon parse a file of their choosing.
- **It leaks presence.** The link's owner learns the owner's IP and when Watchtower read the message.
- **It reaches company hosts the private-address filter cannot see**: staging and test hosts that are public on the internet, whose page text then goes to the model.
- **It buys little.** On the owner's install the great majority of successful summaries were bot links (commit/PR notifications), a documentation URL quoted inside recurring error alerts, and meeting links; useful article/documentation summaries were a small minority. The summaries only surface through `search_knowledge`.

## What changes

1. **No link is recorded.** Slack discovery (`internal/sync/media.go`) and Confluence discovery (`internal/confluence/storage.go`, `internal/media/confluence.go`) stop producing `kind = 'link'` items and stop producing images whose locator is an external `url:` (a Confluence `ac:image` with `ri:url`). Images that are files of a synced source — Slack files on the account's own Slack hosts, Confluence attachments, mail parts, chat and target uploads — are recorded and described as today.
2. **No link is fetched.** `internal/media/webfetch` is deleted. The describe pass has no path that opens an arbitrary URL; the only network reads left are the source openers, each to its own source's API or file host with that account's credentials.
3. **No link is summarized.** The `media.summarize_link` prompt, its digest purpose and `internal/media/describe.go`'s summarize path are removed. Old `llm_usage` rows keep their purpose string; the Desktop's purpose label (`LLMPurposeNames.swift`) stays so the ledger still names them.
4. **Existing rows go.** A migration deletes every `media_items` row with `kind = 'link'` and every image row whose locator starts with `url:` (it came from an external fetch). The 00156 delete triggers mark the parents in `kb_dirty`, so the next index pass drops the "Link (AI summary of a fetched public page)" sections. The `kind` CHECK keeps `'link'` (no table rebuild); nothing writes it any more, and `db.RecordMedia` refuses it.
5. **The link deny list becomes inert, not removed from formats.** `link_fetch_deny_hosts` (config), the company bundle's `link_deny_hosts` and the build-time deny list are still parsed and validated as today, so old configs and published bundles keep loading, but nothing reads them. New code does not add to them. `linkrule` keeps what other code uses (`NormalizeHostSet` for the bundle, `SlackLinks` if still referenced) and loses `Fetchable` and the refusal tables.
6. **Readers.** `kb.MediaReaderLine`, the main system prompt's copy, the `search_knowledge` description and the workbench skill drop the link-summary half; the image half stays.
7. **Docs.** `docs/features/media-knowledge.md` (and its README summary), `docs/guide/features/search-and-knowledge.md`, and the inventory (see Contracts) say that links are never opened.

## Contracts

- **KB-04** ("link fetching reaches only public, non-secret, non-company pages") is replaced by a stricter **KB-04: Watchtower never opens a link from synced content.** Observable: no `media_items` row of kind `link`, and no image row with an external URL locator, is ever written; no package under `internal/` performs an HTTP request to a URL taken from message or page content. Guards: a `db.RecordMedia` test that a `link` row and a `url:` image row are refused; discovery tests (Slack and Confluence) that a message or page full of links records no media; an import-scan test that nothing outside the source clients imports `net/http` from `internal/media`. The old KB-04 guards (`TestFetchable_*`, `TestGet_*`, `TestOrgDomains_*`) are deleted with the code they guarded — **this needs the owner's approval** (CLAUDE.md: a change that removes guard tests).
- KB-01/KB-03 media extensions, SRCDEL and PURGE notes: unchanged for images; their "and link summaries" wording is dropped.

## Failure paths

- **The migration runs while a describe pass holds a link row.** The pass works under the daemon; goose applies migrations on `db.Open` under the migrate lock before the daemon's pipelines start, and the new binary has no link path, so a row deleted under it cannot be finished. Test: migration test on a file with pending, `ok` and `failed` link rows and `url:` image rows — all gone, Slack-file and attachment image rows untouched, the parents marked in `kb_dirty`.
- **An older binary (a worktree build, a stale daemon) still runs after the upgrade.** It may record links again until it is replaced; the next migration-aware open does not re-run the delete. Accepted for v1: the Desktop respawns the daemon from the current CLI; a stale binary is a dev-only case. `db.RecordMedia` in the new binary refuses link rows, so the new daemon never adds any.
- **The index pass fails after the delete.** The `kb_dirty` marks stay and are drained on the next cycle (the existing indexer contract); a stale "Link (AI summary …)" section may answer a search until then. Test: the 00156 trigger test extended to a deleted `ok` link row.
- No new screen, banner or state; the Desktop shows nothing new.

## Out of scope

- Sandboxing `sips` for images from synced sources — #1252.
- Tests that start the real daemon — #1253.
- Using Slack's own unfurl metadata as a replacement summary: possible later, only if the owner asks; it needs no fetch from the owner's machine.

## Decisions

- Turn link opening off entirely, including external Confluence images; keep descriptions of images that are files of a synced source — conversation (the owner: turn link opening off, it is too risky), decision #4 on target #1251.
- Replace KB-04 with "never opens a link" and delete its old guards with the code — needs the owner's approval in this spec's review ask. If refused: keep `linkrule.Fetchable` and `webfetch` with their guards as dead code and only cut the callers.
- Delete existing link summaries and externally fetched image rows by migration rather than leave them inert — agent default, approved or refused in this spec's review ask. If refused: no migration; the rows stay searchable until their parent is deleted.
- Keep the deny-list config key and bundle field parseable but unused, so no config or published bundle breaks — agent default, approved or refused in this spec's review ask. If refused: remove `link_fetch_deny_hosts` from config and `link_deny_hosts` from the bundle format, with an unknown-key tolerance for old files.
