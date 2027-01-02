# Confluence page editing from the chat

The assistant reads a Confluence page live and proposes exact edits; the owner approves each one on a card, and only then Watchtower writes the page. Contracts: EXT-01 and EXT-05 in [external-sources.md](../inventory/external-sources.md), AGENT-03 in [agent-actions.md](../inventory/agent-actions.md). Guide: [ai-chat-actions.md](../guide/features/ai-chat-actions.md). Spec: `docs/superpowers/specs/2026-09-30-confluence-page-editing-design.md`.

## The two tools (`internal/tools/`)

- **`get_confluence_page`** (`confluence_page.go`, `AccessRead`) reads the page, its comments and user names over the network, so it is mounted only in chat mode (`buildToolRegistry`), never on the dev-mode MCP surface (DEV-01 stays local and read-only). It asks for current and archived pages, as the sync does; an archived one carries `archived: true` and a note.
- **`edit_confluence_page`** (`confluence_page_edit.go`, `External`) runs only after Approve and edits only a current page. An archived one is refused at propose and at apply, because the PUT's `status:"current"` would restore it.
- **Which page**: a numeric id, a `/pages/<id>` or `/blog/…` URL (matched to the connected site by host), or a title looked up with `kb.Search`. An ambiguous or unknown title returns candidates; nothing is guessed.
- **Caps**: 60,000 runes of page text (the cut tail cannot be edited, `checkVisibleOnly`), 200 comments, 8,000 runes a comment, 4 MiB of storage XHTML (above it: refused, with a pointer to `get_knowledge_document` or Confluence), 20 edits a call (`MaxEdits`), 60,000 runes in one field of an edit and 120,000 in a call.

## The text model (`internal/confluenceedit`, pure: no database, no network)

- It parses storage XHTML into blocks (heading, paragraph, list, table, code, opaque). `Doc.Text()` shows them as markdown with bold, italic, strike, code and links.
- **Markers.** Everything else is a marker `⟦k:label⟧`, for example `⟦3:jira PROJ-123⟧`, which carries its original bytes: mentions, macros, images, emoticons, `ac:link` page links, a table with anything but plain inline cells, and a table without exactly one `<th>` header row over `<td>` rows (a pipe table would show a header the page lacks).
- **Round trip.** `Render(Parse(x))` equals canonicalised `x` byte for byte (`TestEXT05_RichElementsSurviveUntouched`). Only what an edit changes is written again.
- **Mentions** are stored as `@<accountId>` and shown to the model by display name (`markerLabels`, `client.Users`). An id that cannot be resolved shows as the id, with a note, and must be kept as it is.
- **Layout boundaries.** `⟦layout boundary⟧` marks where a layout element starts or ends between blocks, because a section ends there. Without it the next cell reads as part of the section, and a rewrite duplicates its text. The line is not content: new text that carries it is refused, and an `old` that quotes it spans blocks.

## Edits (`Apply`)

**`replace_text {old, new}`**: `old` matches the text exactly once (overlapping matches count) and lies inside one block. Not found, ambiguous or spanning blocks is refused.

**`replace_section {heading, new_body}`**: `heading` matches exactly one heading, which is kept.

- The region runs to the next heading of the same or a higher level. It stays inside the heading's own container and stops before a nested layout element (`Doc.sectionRegion`). An empty heading, which `Doc.Text()` does not show, is an ordinary block of the section, not its end.
- A new block whose text equals a block past the region's end and before the next such heading is refused (`checkNoSpill`), unless the section holds it too.
- A section that encloses one an earlier edit of the call replaced is refused: both changes go into one `replace_section`.

**Markers in new text** must exist on the page and appear at most once in the result. One that the new text leaves out is removed and listed in `Change.Removed`.

### A section is merged, not written anew (`sectionmerge.go`, `faithful.go`)

Every original block ends in one of three ways:

- **Kept.** New blocks are matched to originals in order by their text. A matched block keeps its original bytes, so alignment, table layout and a code macro's title survive. A block that only moved keeps them too (`findMoves`). An original that reads as several blocks (`<br/>`) matches a run of them.
- **Derived.** A changed block is written from markdown only when the next unmatched original of its kind is one markdown can carry. Otherwise the edit is refused and names the block. Not carried: attributes on a paragraph, heading, list or table, column widths, a noformat block, code parameters other than `language`, a list item of several paragraphs, a comment, text that reads as another kind.
- **Deleted.** An original with no match is deleted and the diff shows it. An empty spacing paragraph is never deleted.

**No silent flattening** (`checkLossy`, over the whole section): deleting a block markdown cannot carry is refused while any changed block of its kind is in the section, since the text cannot say which original a change came from. Of two blocks with the same text, the rich one is kept (`preferLossy`). Without such a change a rich block may be deleted outright, unless its text reads back as another kind or as several blocks; then any changed block in the section refuses the deletion.

### What is refused to protect formatting

- **Text that looks like markdown** (`guard.go`): `__init__`, `2**10` or `[1](2)` would turn into formatting when something else in the block is edited, unseen in the diff. Before a rewrite the block goes through the same path, and its ordered list of (tag, visible text) must equal the page's own. An ordered list, not a count: a lost tag and a gained one would cancel out. Unicode spaces are moved outside emphasis first, so `<strong>Label:&nbsp;</strong>` stays editable.
- **Two links to one address with different link settings**: a rewrite has one start tag per address, so a plain link would become a card. Kept and moved blocks are not affected, and identical links stay editable.
- **Comments and stray tags**: a block that holds an HTML comment or an unparsed tag cannot be changed.

## Propose and apply (EXT-05)

1. **Propose** (`Normalize`) fetches the page, requires `version == base_version`, runs `Apply` and pins into the stored args the account, page, title, `base_version`, `base_hash` (sha256 of the storage the preview used), `new_storage`, `changes` and `notes`. `new_storage` is exactly what is written.
2. **Apply** (`Execute`, after Approve) fetches the page again and writes only when the version equals `base_version` and the storage hashes to `base_hash`. Then one PUT of version `base_version+1` through `*jira.ConfluenceAPI.PutJSON`.

| Found at apply | Result |
|---|---|
| another version or other bytes | `conflict: the page was edited after the preview …`; nothing written |
| `base_version+1` with the same title and `new_storage` | success, "already saved": an earlier PUT landed and its response was lost. `local-id` attributes that Confluence adds on save are ignored in start tags only |
| `base_version+1` holding something else | a careful conflict: the edit may have been saved, so read again first |
| a 409 from Atlassian | the page is read again and judged by the same rules |
| the grant is revoked | the error names `watchtower jira login --account N --with-confluence-write` |

**Only this tool writes.** The sync engine and `confluence.Fetcher` stay GET-only; `PutPage` in `confluence_page_client.go` is the one caller of `PutJSON`, and only the edit tool calls it (`TestEXT05_OnlyEditToolReachesPut`, `TestEXT01_FetcherCannotReachPut`).

## Write scopes

- `ConfluenceWriteScopes` (`internal/jira/scopes.go`) are asked for only by `watchtower jira login|add --with-confluence-write`, which implies `--with-confluence`. A plain login again keeps them when the stored grant has them (`jiraReloginOptions`).
- Without them the edit tool refuses before any network call and names the command.
- `watchtower confluence access [--json]` reports `{"read","write"}` from the stored grant alone. The Desktop's Confluence section reads it and shows **Allow editing** when read is granted and write is not (`ConfluenceSpacesViewModel.showsAllowEditing`).

## The card (both devices)

`WatchtowerChat/Sources/ChatUI/Parts/Approval/AgentActionCard+Confluence.swift`, model in `WatchtowerChat/Sources/ChatWire/Actions/ConfluenceEditProposal.swift`.

- It shows the title with a link, then for each change its place, a word diff (`WordDiff.swift`; a long unchanged run is shortened, a changed word never cut) and "Removes: …" for dropped markers. `notes` are captions. An error is read from `AgentAction.error` and shown as it is.
- A proposal the card cannot read offers **Reject** only, because approving would write a page the owner never saw.
- **One exception, by the owner's decision**: args clipped on the way to the iPhone (`args_complete` false) show "This page edit is too long to show in full here." and still offer **Approve**, pinned to `args_sha256`, so only the args the Mac stored can run (`ConfluenceEdit.allowsApproveWhenClipped`).
- The args can be 4 MiB. The preview is kept per row version on a cheap key, and no other card path decodes them on each render (`argsDecodes` pins it).
- `get_action` cuts every string above 2,048 bytes in the args it gives the model (`elideLargeStrings`, `internal/mcp/actions.go`); the stored row is whole.

## Limits

- No writing, answering or resolving of comments; no new, moved or renamed pages; no attachments.
- A page link's text and a cell of a rich table cannot be edited.
- After a write `search_knowledge` has the old text until the daemon's next external sync: there is no refresh of one document.
- An edited copy of text past a section's edge is not caught by `checkNoSpill` (the diff shows it as an addition). A wanted repeat of such a block is refused: word it differently or use `replace_text`.
- Swapping two paragraphs that each hold a double line break is refused. So is deleting a paragraph that reads as markdown structure (`- x`) while another block of the section changes.
- Moving a rich block between sections with two edits writes it from markdown; the diff shows a deletion and an addition.
- When a rich paragraph of several lines has the same text as a run of plain ones and nothing else changes, the plain run may be the one kept. The diff shows the deletion.
- A deleted block takes its HTML comment with it, and no marker line says so.
- **Allow editing** is hidden while Confluence in search (`knowledge-connectors`) is off, though both tools still work. The tool's refusal is then the only pointer to the write grant.

Tests: `internal/confluenceedit/` (with `FuzzApply`, `FuzzSectionMerge`, `FuzzRoundTrip`), `internal/tools/confluence_page_test.go`, `WordDiffTests`, `AgentActionCardViewConfluencePreviewTests`.
