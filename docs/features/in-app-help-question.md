# In-app help: the "?" on every tab and the help chat

Each tab has a **?** with one to three questions about that tab. A question goes to a help chat of its own, or opens the guide when there is no AI tool. Part of [in-app-help.md](in-app-help.md).

Spec: `docs/superpowers/specs/2026-12-27-quiet-start-design.md` §4.1.

## The button and the card

- **Button.** `ScreenHelpButton` (DesignKit) in `SidebarTopRow` (`App/Navigation.swift`), the top row of the menu column: at the row's trailing edge, and under the fold button in the icon rail. The row is the window's, so no tab's header has a "?" and a new tab gets it by itself.
- **Card.** `ScreenHelpCard`, a popover to the right of the button; its state is `AppState.screenHelp` (`ScreenHelpState`, `AppState+ScreenHelp.swift`).
- **What closes it:** "?" again, Esc, a click outside, a change of tab (`selectedDestination`'s `didSet`), the welcome tour, and ⌘/, which then does what it always does. The Files editor behind the card is remembered at the opening (`webViewBehind`), since the popover holds the keyboard until it is gone. Under the tour the card does not open.
- **Questions.** `ScreenHelpTable` (`App/`): a switch over `SidebarDestination` with no `default`, one to three `ScreenQuestion`s for each tab, each with its `GuideSection` (page and anchor in `docs/guide/`). The table is the owner's. `ScreenHelpTests.testEveryQuestionNamesAnExistingGuideSection` fails on a page or an anchor that is gone; whether the section still answers is read at review. Usage has no question about the **This Mac** segment, which is off by default.
- **Reaction cheat sheet.** "Which reactions are commands?" has the action `.reactionCheatSheet`: it bumps `screenHelp.cheatSheetRequests`, and `ActionStripActionsView` opens the sheet in the Inbox's card pane, with or without AI, and before the Inbox's list or first read is there. An empty Inbox draws the sheet inline ([reaction-commands.md](reaction-commands.md)).

## With AI: the help chat

A question, or the field's words, goes to the help chat at once with the screen block (`AppState.askHelp`). It is an ordinary chat in Chats.

- **Which chat** (`HelpChatChoice`): the last help chat while it is answering or its last message is less than 2 hours old, Chats' own window; else a new one. Its id is kept in `UserDefaults` (`chat.help.lastConversationID.<database path>`) with its `created_at`: a chat created at another time is no help chat. Help's saved unsent new chat is checked the same way (`SavedChat`, [unified-chat.md](unified-chat.md)).
- **Two presses never make two chats.** A question pressed while a send is on its way, a reply runs, or the chat's feed is not read yet waits in that chat's queue ([unified-chat-composer.md](unified-chat-composer.md)). When that chat is left first, the question goes to the box of the chat that was left, never to the other one.
- **Its own model.** `AppState.helpViewModel` is a second `ChatViewModel` (`role: .help`) over the same client and list, with its own saved keys, so the work chat's reply, queue, draft and new chat are never touched. It opens no right panel: sources are listed over the feed, an artifact or the browser opens the chat in Chats (`onOpenInChats`).
- **Panel.** `HelpChatPanel(kind: .help)`, titled "Help". `AppState.chatPanel` (`ChatPanelKind`) is the one panel on screen. With the help chat itself open in Chats the question goes there and no panel opens; an expanded right panel, which covers the chat, goes back beside it. **Open in Chats** (`openHelpInChats`) hands over the box and the queue.
- A question that cannot be sent stays in the help box and is not sent later.

## Without AI

- When the card opens, `ScreenHelpState.checkTool` looks for the preferred provider's executable with Go's own lookup (`watchtower ai which`: files only, no request, off the main thread). Only a clean `found: false` counts as missing. A running or failed check, a provider that is no session agent (Ollama) and an unknown one count as available.
- The chat models are made once the check says available, because a starting model already talks to the engine, or by a press that is ahead of it.
- **Missing:** a question opens its section in the browser (marked with an arrow) and **Set Up AI** (Settings → System) stands in place of the field.
- **Installed but not signed in** shows only after a send: **Read in the guide** under the error (`HelpGuideLinks`, in memory only).

## Limits

- Files attached in help's box stay with their chat: they do not follow a question into a new help chat, and are found in the old chat's box in Chats. Files attached before the first question are lost when an undone delete brings an older help chat back, because their unsent chat is discarded.
- Words typed in the card are lost when it closes.

## Check by hand

**?** on a few tabs, the menu open and folded: the card opens to the right of the button, over a Workbench terminal too; "?" again, Esc, a click in the terminal and a change of tab close it.
