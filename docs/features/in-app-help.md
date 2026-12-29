# In-app help — the "?" on every tab, the ⌘/ popup, the guide as knowledge (2026-10-16)

Board #426, issues #289/#292. Spec: `docs/superpowers/specs/2026-10-16-in-app-help-design.md`. User view: `docs/guide/features/ai-chat.md` ("Asking from any tab") and `search-and-knowledge.md`.

## Reconciliation with Ask Watchtower (#330, ask #333)

Two sessions built #426 in parallel; #330 (Ask Watchtower, spec `docs/superpowers/specs/2026-10-16-ask-watchtower-design.md`) merged first, and this PR reconciles the two per the owner's ruling on ask #333:

- **⌘/ is this feature's popup** over the AI Chat (full tools, the last conversation, the screen block). #330's separate tool-less Ask panel (`AskPanel`, `AskCenter`, `HelpChatSurface`, `GuideSearch`, `HelpPrompt`, `GuideIndex`, the Home "Press ⌘/" hint) is gone.
- **The guide is searched only through Knowledge** (source `guide`). #330's second index is gone: `internal/userguide` and its fixture, `watchtower guide index|search|catalog` (`cmd/guide.go` deleted; the pre-#330 deprecated stub pointed to `people` and would misdirect v0.20.0 users), the chat tools `search_guide`/`get_guide_page`, and `docs/guide/embed.go`. `ai query --no-tools` (the Ask panel's only caller) is gone with it, on the Go and Swift sides.
- **Kept from #330:** in-app screen links (`watchtower-nav://<screen>`, below) and the guide link ref by release version (`guide.BaseURL(version)`, below).

## Architecture

- **Guide embedded in the binary.** `docs/guide/guide.go` (`//go:embed` of the Markdown, `guide.BaseURL(version)` — `https://github.com/aiwatchtowers/watchtower/blob/v<X.Y.Z>/docs/guide/` for a clean `X.Y.Z` version, a leading `v` allowed, `blob/main/` for anything else such as `dev` or `v0.19.0-12-gabc-dirty`; `guide.Version` is set from `cmd.Version` in `cmd/version.go` — GitHub-slug anchors, section split at `##`/`###`, `Map()`, the compact README map). `go test ./docs/guide/` checks links, catalogue and page size.
- **Knowledge source `guide`.** `internal/kb/source_guide.go`: one doc per page (`guide:<path>`, link `guide.BaseURL(guide.Version) + <path>`), cursor = content hash + link base (`guideCursor`), so an update re-indexes changed pages and deletes removed ones, and a new release version relinks every page to its tag. Wired in `internal/daemon/daemon.go`; indexed even with Knowledge search off (`phaseKnowledgeIndex` in `internal/daemon/daemon.go`, which never reindexes on the off path, so the switch never deletes guide rows); `internal/kb/status.go`'s empty-index count and staleness check ignore the guide row, and a guide-only search (`sources: ["guide"]`) gets no owner-index note. `internal/kb/search.go` exempts guide docs from the recency factor; `internal/tools/knowledge.go` accepts `guide` in `sources`.
- **Prompt.** `internal/chat/prompt_sections.go` replaces the hand-written `appGuide` (about 1.3 KB) with `guide.Map()` (group headings and `Title (path)` lines, no descriptions or URLs; links come from search hits as `link#chunk_anchor`) plus the instruction to search `sources: ["guide"]` and link the section (a session without tools gets the map and the page URL to link only); the main surface also gets the screen-link rule (`appGuideNavRule`: the `SidebarDestination` raw values, Workbench = `projects`) (a controller change to the spec's Calls bullet, which embedded the whole README with GitHub URLs: that catalogue would add +11.5 KB to every prompt; golden: `internal/chat/testdata/system_prompt_main.golden`).
- **The "?" on every tab, and the help chat (quiet start, 2026-12-29).** See below.
- **Popup.** `HelpChatPanel` (420×560, top right; `kind: .ask`, titled "Ask Watchtower") drives the `ChatViewModel` the Chats tab uses (`AppState.chatViewModel`), with `ChatThreadView` and `ChatComposerBar`. **New** opens the AI Chat landing (`showLanding()`, the tab's own New: no conversation row until a send); **Open in Chats** selects `.chat`; Esc stops a stream, then closes.
- **⌘/ routing.** Help → **Ask Watchtower…** calls `AppState.askWatchtower()` (`AppState+HelpChat.swift`); `HelpChatPolicy` picks: on the AI Chat tab focus the composer (`ChatViewModel.requestComposerFocus()`, main's UUID `composerFocusRequest`), with a web view holding the keyboard call `wt.toggleComment()` (`CodeEditorWeb/editor.js`; false opens the popup), else toggle the popup; opening it fronts the main window first (`bringMainWindowForward`, for the Settings window or tray-only mode). The key works while the Workbench terminal has focus.
- **Screen links (from #330).** `watchtower-nav://<screen>` (`WatchtowerChatText/Sources/WatchtowerChatText/NavLink.swift`), `<screen>` a `SidebarDestination` raw value. `MarkdownView` reads the environment value `markdownNavScreens` (`AppState.visibleHelpScreenIDs`, the sidebar's visible destinations, set on the main window, so AI Chat and the popup both get it) and `AllowedURLSchemes.strippingDisallowedLinks(navScreens:)` keeps the link only for a visible screen; any other becomes plain text. The scheme is never handed to NSWorkspace: `AppState.mainWindowOpenURL` routes it to `openNavLink`, which selects the destination and closes the popup. **Alias hosts (C1, 2026-10-22):** the Briefings, Day Plan, Tracks and Ideas destinations are gone; `InboxRoute.aliasHosts` keeps their old hosts working — `briefings`, `dayPlan` and `day-plan` open the Inbox's Day filter with today's card selected, `tracks` and `ideas` its Tracks and Ideas filters. `visibleHelpScreenIDs` adds the alias hosts while `.inbox` is visible, `openNavLink` resolves an alias before a destination, and `InboxCardLinkPolicy` treats an alias as a screen; with the Inbox hidden an alias link is plain text and does nothing. The prompt's `appGuideNavRule` no longer lists the four (it says the Inbox's filters are your day, messages, tracks and ideas), so new answers link `inbox`.
- **Screen block.** `AppState+ScreenContext.swift` builds `ScreenContext` (`WatchtowerCore/Services/ScreenContext.swift`: tab, empty-state status, selected item). `ChatViewModel.sendDraft(screen:)` (the tab's own send path, so quotes, attachments, mentions and skill ride along) prefixes `=== CURRENT SCREEN ===` to the provider text only; the stored owner message is the typed text, and regenerate/edit re-send it without a block.
- **Search (retired, #899).** The Search tab's Help block (`GuideQueries`, at most 3 guide rows) and its **Ask in chat** went with the tab; the guide is reached through the popup and the assistant. `openHelpChat(prefill:)` (appends to an existing draft, `HelpChatPrefill.merge`) stays for the agent analytics pane's Discuss.
- **Entry points.** Home line "Stuck? Press ⌘/ to ask, or open the User Guide." (`HomeView`), **Watchtower User Guide** in Help (`GuideLinks.readme`; `GuideLinks` applies the same tag-or-main rule to the app's `CFBundleShortVersionString`, mirrored from Go `guide.BaseURL`), `KeyboardShortcutCatalog` Global entry (and `reference/keyboard-shortcuts.md`).
- **Release.** `.claude/commands/release.md` Step 3 "Check the user guide is current" (from #330: the PRs since the last tag that touched user-facing code without `docs/guide/`, asked per PR, never blocking) ends with the guide check (`go test ./docs/guide/ ./internal/kb/ ./internal/chat/`, golden regeneration on a catalogue change); CI's Guide Check job runs the same packages.

## The "?" on every tab (quiet start, 2026-12-29)

Spec: `docs/superpowers/specs/2026-12-27-quiet-start-design.md` §4.1 (C11–C14, P26, P27, P32–P34).

- **Button.** `ScreenHelpButton` (DesignKit) in `SidebarTopRow` (`App/Navigation.swift`), the top row of the menu column: at the row's trailing edge, and under the fold button in the icon rail. The row is the window's, so no tab's header has a "?" and a new tab gets it by itself.
- **Card.** `ScreenHelpCard`, a popover to the right of the button; its state is `AppState.screenHelp` (`ScreenHelpState`, `AppState+ScreenHelp.swift`). "?" again, Esc, a click outside, a change of tab (`selectedDestination`'s `didSet`), ⌘/ (which then does what it always did; the Files editor behind the card is remembered at the opening, `webViewBehind`, since the popover holds the keyboard until it is gone) and the welcome tour close it; under the tour it does not open.
- **Questions.** `ScreenHelpTable` (`App/`): a switch over `SidebarDestination` with no `default`, one to three `ScreenQuestion`s for each tab, each with its `GuideSection` (page and anchor in `docs/guide/`). The table is the owner's (spec §4.1). `ScreenHelpTests.testEveryQuestionNamesAnExistingGuideSection` fails on a page or an anchor that is gone; whether the section still answers is read at review.
- **With AI.** A question, or the field's words, goes to the **help chat** at once with the screen block (`AppState.askHelp`): an ordinary chat in Chats. The last one is used while it is answering or its last message is less than 2 hours old (`HelpChatChoice`, Chats' own window); a question pressed while a send is on its way, a reply runs, or the chat's feed is not read yet waits in that chat's queue, so two presses never make two chats, and when that chat is left first the question goes to the box of the chat that was left, never to the other one; its id is kept per database in `UserDefaults` (`chat.help.lastConversationID.<path>`), no migration.
- **Its own model.** `AppState.helpViewModel` is a second `ChatViewModel` (`role: .help`) over the same client and list, with its own saved keys, so the work chat's reply, queue, draft and new chat are never touched. It opens no right panel: sources are listed over the feed, an artifact or the browser opens the chat in Chats (`onOpenInChats`).
- **Panel.** `HelpChatPanel(kind: .help)`, titled "Help". `AppState.chatPanel` (`ChatPanelKind`) is the one panel on screen. With the help chat itself open in Chats the question goes there and no panel opens. **Open in Chats** (`openHelpInChats`) hands over the box and the queue. A question that cannot be sent stays in the help box and is not sent later.
- **Without AI.** When the card opens, `ScreenHelpState.checkTool` looks for the preferred provider's executable with Go's own lookup (`watchtower ai which`: files only, no request, off the main thread). Only a clean `found: false` counts as missing; a running or failed check, a provider that is no session agent (Ollama) and an unknown one count as available. The chat models are made once the check says available (a starting model already talks to the engine), or by a press that is ahead of it. Missing: a question opens its section in the browser (marked with an arrow) and **Set Up AI** (Settings → System) stands in place of the field. Installed but not signed in shows only after a send: **Read in the guide** under the error (`HelpGuideLinks`, in memory only).
- **Reaction cheat sheet.** "Which reactions are commands?" has the action `.reactionCheatSheet`: it bumps `screenHelp.cheatSheetRequests`, and `ActionStripActionsView` opens the sheet in the Inbox's card pane, with or without AI, and before the Inbox's list or first read is there. The Inbox header has no "?" any more; an empty Inbox still draws the sheet inline.
- **Limits.** Files attached in help's box stay with their chat: they do not follow a question into a new help chat, and are found in the old chat's box in Chats. Files attached before the first question are lost when an undone delete brings an older help chat back (their unsent chat is discarded). Words typed in the card are lost when it closes.

## Acceptance list

Ask each in the popup on a dev build. Pass = the answer comes from the guide and links the section.

| # | Question | Guide page expected | Result |
|---|---|---|---|
| 1 | What is a Workbench and how do I start a session? | features/workbench/ | not run |
| 2 | An agent asked me a question. Where do I answer it? | features/workbench/ (asks) | not run |
| 3 | Why is there no briefing in my Inbox today? | troubleshooting/no-briefing-or-day-plan.md | not run |
| 4 | What changes when I turn Knowledge search off? | features/search-and-knowledge.md | not run |
| 5 | How do I confirm an automation? | features/automations.md | not run |
| 6 | Where do I find the four-digit pairing code for my iPhone? | features/iphone.md | not run |
| 7 | What do the Claude plan limits show? | troubleshooting/plan-limits-or-high-cost.md | not run |
| 8 | Why isn't my mail in Inbox? | features/inbox.md, features/mail.md | not run |
| 9 | Where are the Day Plan settings? | features/day-plan.md | not run |
| 10 | What does reacting with ✅ to a Slack message do? | features/inbox.md, features/targets.md | not run |
| 11 | Can I use Catch Up without Slack? | features/catch-up.md | not run |
| 12 | How do I make the assistant remember something? | features/memory.md | not run |
| 13 | Sync looks stuck. What do I check? | troubleshooting/sync-stuck-or-slow.md | not run |
| 14 | How do I set up Codex as a Workbench agent? | features/claude-code-integration.md, troubleshooting/ai-tool-not-found-or-not-signed-in.md | not run |
| 15 | What keyboard shortcuts exist? | reference/keyboard-shortcuts.md | not run |

A failure is fixed in the guide page (heading or first sentence) or in the prompt instruction, then re-asked.

## Manual checks

- **⌘/** from Home, Targets and a Workbench with the terminal focused opens the popup.
- **?** on a few tabs, the menu open and folded: the card opens to the right of the button, over a Workbench terminal too; "?" again, Esc, a click in the terminal and a change of tab close it.
- **⌘/** in the Files editor toggles the comment; with a diff or a recipe form focused it opens the popup.
- A popup turn shows in AI Chat as the typed text, with no screen block; regenerate re-sends it without a block.
- An answer naming a screen links it (`watchtower-nav://inbox`): the click opens the tab and closes the popup; with that tab hidden the link is plain text. An old alias (`watchtower-nav://briefings`) opens the Inbox on its Day filter.
- With Knowledge search off, the popup still answers from the guide.
