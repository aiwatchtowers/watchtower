# In-app help: the ⌘/ popup

The assistant answers questions about Watchtower from the user guide, in a popup over any tab. The popup is the AI Chat itself: the same conversation and the same tools. The guide is a source of Knowledge search, so there is one index and no second help search.

Design: [2026-10-16-in-app-help-design.md](../superpowers/specs/2026-10-16-in-app-help-design.md). User view: [ai-chat.md](../guide/features/ai-chat.md) and [search-and-knowledge.md](../guide/features/search-and-knowledge.md).

## The guide in the binary

- `docs/guide/guide.go` embeds the Markdown, splits pages into sections at `##` and `###`, makes GitHub's anchors (`Slug`) and the short map of pages (`Map()`).
- `guide.BaseURL(version)` links to the release's tag for a clean `X.Y.Z` (a leading `v` is allowed) and to `main` for anything else, such as `dev`. `guide.Version` comes from `cmd.Version`. Swift's `GuideLinks` applies the same rule to the app's version: change both.

## Knowledge source `guide`

- `internal/kb/source_guide.go`: one document a page, `guide:<path>`. The cursor (`guideCursor`) is the content hash and the link base, so an update re-indexes changed pages, deletes removed ones, and a new release relinks every page to its tag.
- It is indexed also with Knowledge search off (`phaseKnowledgeIndex`). That path never reindexes, so the switch never deletes guide rows.
- It does not count as the owner's data: the empty-index and staleness checks (`internal/kb/status.go`) ignore it, and a search of `sources: ["guide"]` alone gets no note about the owner's index.
- The guide has no date, so the recency factor does not apply to it (`internal/kb/search.go`).

## The prompt

`appGuideSection` (`internal/chat/prompt_sections.go`) puts `guide.Map()` in the system prompt, with the instruction to search the guide first and link the section found.

- The map holds headings, titles and paths only. The whole README with links would add about 11 KB to every prompt.
- A session without tools gets the map only to link pages, with no promise to search.
- The main surface also gets `appGuideNavRule`, the list of screens it may link.
- Golden: `internal/chat/testdata/system_prompt_main.golden`. A change of the guide's catalogue changes it.

## The popup

- `HelpChatPanel` (420×560, top right) drives the one `ChatViewModel` of `AppState`. It continues the last chat after a relaunch by the same rules as the tab, outside projects.
- **New** shows the landing and makes no conversation row until a send. **Open in AI Chat** selects the tab. Esc stops an answer first, then closes.
- `openHelpChat(prefill:)` opens it with text in the composer and never overwrites a draft (`HelpChatPrefill.merge`). Learn cards and the recording search use it.

## What ⌘/ does

Help → **Ask Watchtower…** calls `AppState.askWatchtower()`; `HelpChatPolicy` decides:

| Where the keyboard is | ⌘/ |
|---|---|
| The AI Chat tab | focuses the composer |
| A web view (the code editor) | calls its own `wt.toggleComment()`, because the menu takes the key before the editor does. If there is no text to comment (a diff, a form), the popup opens |
| Anywhere else, the Workbench terminal included | opens or closes the popup |

From the Settings window, or with only the tray, the main window comes forward first. While the welcome tour is up, nothing opens.

## The screen block

`AppState+ScreenContext.swift` builds a `ScreenContext`: the tab, its empty-state status and the selected item. `ChatViewModel.sendDraft(screen:)` puts it as `=== CURRENT SCREEN ===` before the text sent to the provider only. The stored message is the text the owner typed, and a regenerated or edited turn goes without the block.

## Screen links in answers

`watchtower-nav://<screen>` (`NavLink.swift` in `WatchtowerChatText`), where the screen is a `SidebarDestination` raw value.

- Only a screen visible in the sidebar becomes a link (`AppState.visibleHelpScreenIDs`, `AllowedURLSchemes.strippingDisallowedLinks(navScreens:)`); any other is plain text.
- The scheme is never handed to macOS. `AppState.mainWindowOpenURL` sends it to `openNavLink`, which opens the screen and closes the popup.
- **Aliases.** `InboxRoute.aliasHosts` keeps links to screens that are now Inbox filters working in stored answers: `briefings`, `dayPlan` and `day-plan` open the Day filter, `tracks` and `ideas` theirs. They count while the Inbox is visible. The prompt does not offer them.

## Checks

- `go test ./docs/guide/ ./internal/kb/ ./internal/chat/ ./internal/learn/ ./internal/connectplay/` checks links, catalogue, page size, the source and the golden. CI's Guide Check job and `.claude/commands/release.md` run it; the release also asks which user-facing changes have no guide edit.
- By hand, after a change of the key or the links: ⌘/ with the terminal focused, in the code editor and over a diff; a turn from the popup shows in AI Chat without the screen block; a screen link with its tab visible and hidden; an answer from the guide with Knowledge search off.
