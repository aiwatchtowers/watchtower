import AppKit
import ChatUI
import ChatWire
import DesignKit
import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The unified chat's new states (spec 2026-11-16 §10) — on the Mac's real
/// views since T8: the shared feed and the Mac composer over ChatUI's models,
/// with the state the client reports — and "before" baselines of the
/// embedded surfaces T12 replaces. Synthetic data only.
@MainActor
enum UnifiedChatShotFixtures {
    /// The exact UI copy of the plan's Global Constraints.
    enum Copy {
        static let starting = "Chat is starting…"
        static let unavailable = "Chat is unavailable — Watchtower's background service is not running"
        static let stopped = "Chat needs Watchtower's background service, which is stopped"
        static let fallback = "Send a Slack message to #general — waiting for your approval"
        static let openOnMac = "Open on the Mac"
        static let retry = "Retry"
        static let start = "Start"
    }

    private static var engines: [EmbeddedChatEngine] = []
    private static var poolPaths: [String] = []
    private static var chats: [ChatViewModel] = []

    static func cleanUp() {
        engines = []
        chats = []
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
    }

    static var shots: [DesignShot] {
        [
            DesignShot(name: "chat-daemon-starting", size: NSSize(width: 560, height: 360)) { unreachable(.starting) },
            DesignShot(name: "chat-daemon-unavailable", size: NSSize(width: 560, height: 360)) { unreachable(.unavailable) },
            DesignShot(name: "chat-daemon-stopped", size: NSSize(width: 560, height: 360)) { unreachable(.stoppedOnPurpose) },
            DesignShot(name: "chat-part-fallback", size: NSSize(width: 560, height: 200)) { fallbackCard() },
            DesignShot(name: "chat-remote-turn-live", size: NSSize(width: 560, height: 320)) { remoteTurnLive() },
            DesignShot(name: "embedded-chat-target", size: NSSize(width: 460, height: 460)) {
                embedded(contextType: "target", hint: "Ask about this task", rows: targetRows, footer: false)
            },
            DesignShot(name: "embedded-chat-meeting", size: NSSize(width: 460, height: 460)) {
                embedded(contextType: "meeting", hint: "Ask about this meeting", rows: meetingRows, footer: false)
            },
            DesignShot(name: "embedded-chat-setup", size: NSSize(width: 460, height: 460)) {
                embedded(contextType: "setup", hint: "Describe what you want to set up", rows: setupRows, footer: true)
            },
            DesignShot(name: "owner-ask-question-card", size: NSSize(width: 440, height: 520)) { ownerAskQuestion() },
            DesignShot(name: "chat-sidebar-rows", size: NSSize(width: 300, height: 320)) { sidebarRows() }
        ] + scrolledBackShots + panelShots
    }

    // MARK: - The Chats panel's rows (final review I5)

    static let sidebarNow = Date(timeIntervalSince1970: 1_800_000_000)

    /// The panel's chats at All chats: the selected tab (read, in a project, renamed after its last answer, so its
    /// age is the answer's), unread, answering with an unread answer, waiting on a known tool with an unread answer,
    /// an untitled chat with no answer yet, and a chat waiting on a tool the catalog does not know.
    static var sidebarConversations: [ChatList.Conversation] {
        let now = sidebarNow
        func ago(_ seconds: TimeInterval) -> Date { now.addingTimeInterval(-seconds) }
        return [
            ChatList.Conversation(id: 1, title: "Q3 roadmap summary", updatedAt: ago(2 * 3_600),
                                  project: ChatList.Project(id: 4, name: "Acme launch"), state: .read,
                                  lastLine: "Here is the plan for the quarter, in three steps.", lastAnswerAt: ago(86_400)),
            ChatList.Conversation(id: 2, title: "Weekly report", updatedAt: ago(5 * 60), state: .unread,
                                  lastLine: "The report is ready.", lastAnswerAt: ago(5 * 60)),
            ChatList.Conversation(id: 3, title: "Draft the release notes", updatedAt: now, state: .answering,
                                  lastAnswerAt: ago(600), unread: true),
            ChatList.Conversation(id: 4, title: "Send the update to #general", updatedAt: ago(60), state: .waiting,
                                  lastLine: "I drafted the message.", lastAnswerAt: ago(120),
                                  pendingTool: "send_slack_message", unread: true),
            ChatList.Conversation(id: 5, title: "", updatedAt: ago(3 * 86_400), state: .read),
            ChatList.Conversation(id: 6, title: "Check the deploy", updatedAt: ago(90_000), state: .waiting,
                                  pendingTool: "acme_tool", unread: false)
        ]
    }

    /// The rows as `ChatSidebarView.chatRow` draws them, on the tabs.
    private static func sidebarRows() -> AnyView {
        AnyView(HStack(spacing: 0) {
            List {
                ForEach(Array(sidebarConversations.enumerated()), id: \.element.id) { index, conv in
                    HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                        ChatSidebarRow(
                            content: ChatSidebarRow.content(conv, now: sidebarNow, showsProject: true),
                            counts: ChatRowCounts(conv)
                        )
                    }
                    .panelTab(isSelected: index == 0)
                }
            }
            .clearPlainList()
            .frame(width: 260)
            .panelSurface()
            Color.clear.detailBackground()
        }
        .macChatStyle(hooks: ChatMacArtifactHooks()))
    }

    // MARK: - The Chats panel at its widths (chat finish, stage 1)

    private static var panelShots: [DesignShot] {
        [200.0, 240, 300, 480].map { width in
            DesignShot(name: "chat-sidebar-panel-\(Int(width))", size: NSSize(width: width + 60, height: 560)) {
                chatsPanel(width: width)
            }
        } + [
            DesignShot(name: "chat-sidebar-waiting-cards", size: NSSize(width: 300, height: 180)) { waitingCards() }
        ]
    }

    /// Two chats wait (the second, of an older engine, only names its tool), one pinned chat answers with helpers,
    /// the rest are recent or older.
    private static var panelConversations: [ChatList.Conversation] {
        func ago(_ minutes: Double) -> Date { sidebarNow.addingTimeInterval(-minutes * 60) }
        let docs = ChatList.Project(id: 4, name: "Docs")
        let older = (20..<34).map { ChatList.Conversation(id: $0, title: "Older \($0)", updatedAt: ago(60 * 24 * 30), state: .read) }
        return [
            ChatList.Conversation(id: 1, title: "Vendor comparison", updatedAt: ago(3), state: .waiting,
                                  pendingTool: "send_slack_message", pendingAt: ago(3),
                                  pendingTitle: "Send a Slack message to #vendors"),
            ChatList.Conversation(id: 2, title: "Conference flights", updatedAt: ago(8), state: .waiting,
                                  pendingTool: "send_slack_message"),
            ChatList.Conversation(id: 3, title: "Q4 report", pinned: true, updatedAt: ago(0), state: .answering,
                                  artifactCount: 4, agentsRunning: 2),
            ChatList.Conversation(id: 4, title: "Launch slides", updatedAt: ago(5), state: .unread,
                                  lastLine: "Deck is ready, 12 slides", artifactCount: 2),
            ChatList.Conversation(id: 5, title: "Support handbook", updatedAt: ago(120), project: docs, state: .read,
                                  lastLine: "Added the refund section", artifactCount: 6),
            ChatList.Conversation(id: 6, title: "Pricing questions", updatedAt: ago(300), state: .read,
                                  lastLine: "Compared the three plans")
        ] + older
    }

    /// One card that waits and the same one answered elsewhere under the pointer: the same height.
    private static func waitingCards() -> AnyView {
        let cards = [false, true].map { ChatWaitingCardContent(panelConversations[0], answered: $0, now: sidebarNow) }
        return AnyView(VStack(spacing: Spacing.small) {
            ForEach(cards, id: \.offersOpen) { ChatWaitingCard(content: $0, isSelected: false) {} }
            Spacer(minLength: 0)
        }
        .padding(Spacing.regular)
        .panelSurface())
    }

    private static func chatsPanel(width: Double) -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let vm = ChatViewModel(client: ShotChatClient(), dbPool: pool, provider: .claude)
            chats.append(vm)
            let suite = "ChatPanelShots.\(UUID().uuidString)"
            let panel = ChatPanelModel(list: ChatListModel(client: ShotChatClient()), workspace: path,
                                       defaults: UserDefaults(suiteName: suite) ?? .standard)
            panel.now = { sidebarNow }
            panel.list.store.apply(.snapshot(ChatList(conversations: panelConversations)))
            panel.selectedConversationID = 3
            return AnyView(HStack(spacing: 0) {
                ChatSidebarView(historyVM: panel, chatVM: vm, onNewChat: {}, onArchive: { _ in }, onDelete: { _ in },
                                panelWidth: width)
                    .frame(width: width)
                    .panelSurface()
                Color.clear.detailBackground()
            }
            .macChatStyle(hooks: ChatMacArtifactHooks()))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    // MARK: - The Mac's chat on ChatUI (§10)

    /// The open chat: the shared feed and the Mac composer over a shell whose client never answers (the shot shows
    /// the state it is given).
    private static func chat(
        messages: [ChatFeed.Message], lease: ChatFeed.Lease? = nil, reachability: ChatReachability, draft: String
    ) -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let vm = ChatViewModel(client: ShotChatClient(), dbPool: pool, provider: .claude)
            chats.append(vm)
            let feed = ChatFeed(
                conversation: ChatFeed.Conversation(id: 7, title: "Q3 roadmap summary", lease: lease),
                messages: messages
            )
            vm.select(conversationID: 7)
            vm.conversation.stop()
            vm.conversation.store.apply(.snapshot(feed))
            vm.conversation.reachability = reachability
            vm.composer.draft = draft
            return AnyView(VStack(alignment: .leading, spacing: Spacing.medium) {
                Text(feed.conversation.title).font(.headline)
                ChatUI.ChatFeedView(messages: vm.messages,
                                    context: vm.conversation.feedContext(composer: vm.composer, partActions: ChatPartActions()),
                                    reader: .none)
                MainChatComposer(chatVM: vm, maxHeight: 120)
            }
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .macChatStyle(hooks: ChatMacArtifactHooks())
            .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static let question = ChatFeed.Message(id: 1, role: "user", text: "Summarise the Q3 roadmap threads",
                                                   createdAt: Date(timeIntervalSince1970: 1_794_000_000))

    /// "Mac, chat unreachable": the feed as last loaded, the state line (and its action) from the client's
    /// reachability, and the composer with the draft kept and Send off.
    private static func unreachable(_ state: ChatReachability) -> AnyView {
        chat(messages: [
            question,
            ChatFeed.Message(id: 2, role: "assistant",
                             text: "The roadmap has three threads: onboarding, the phone chat and the background service.",
                             createdAt: Date(timeIntervalSince1970: 1_794_000_000))
        ], reachability: state, draft: "Also compare it with the Q2 plan")
    }

    /// "Any client, unknown part kind": the shared fallback view and its one button.
    private static func fallbackCard() -> AnyView {
        let fallback = ChatPartFallback(text: Copy.fallback,
                                        actions: [ChatPartFallback.Action(label: Copy.openOnMac, action: "none")])
        return AnyView(FallbackPartView(fallback: fallback, actions: ChatPartActions())
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .macChatStyle(hooks: ChatMacArtifactHooks())
            .detailBackground())
    }

    /// "Mac, phone-started turn, live": the engine's turn streams like a Mac one, with the normal Stop.
    private static func remoteTurnLive() -> AnyView {
        chat(messages: [
            question,
            ChatFeed.Message(id: 2, role: "assistant", text: "The roadmap has three threads: onboarding, the phone chat",
                             status: "pending", createdAt: Date(timeIntervalSince1970: 1_794_000_000))
        ], lease: ChatFeed.Lease(owner: "hub", turnID: "hub-turn"), reachability: .connected, draft: "")
    }

    // MARK: - The embedded surfaces on ChatUI (T12; same names as the T0 baselines)

    private static let targetRows: [(String, String)] = [
        ("user", "What is blocking the login redirect fix?"),
        ("assistant", "Two things: the session store decision is open, and the staging check was never run."),
        ("user", "Draft a comment for the owner of the session store.")
    ]
    private static let meetingRows: [(String, String)] = [
        ("user", "What was decided about the rollout?"),
        ("assistant", "The rollout starts with the internal group next Tuesday; the wider group waits for the staging check.")
    ]
    private static let setupRows: [(String, String)] = [
        ("assistant", "Which tracker do you use for your day-to-day tasks?"),
        ("user", "Jira, one project called ACME.")
    ]

    /// An `EmbeddedChatView` over an in-memory conversation of fixture rows.
    private static func embedded(contextType: String, hint: String, rows: [(String, String)], footer: Bool) -> AnyView {
        let store = MemoryEmbeddedChatStore()
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: contextType, contextID: "shot", conversationID: nil),
            persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "" }, emptyHint: hint)
        var done = false
        Task { @MainActor in
            for (role, text) in rows { try? await store.append(role: role, text: text) }
            done = true
        }
        let deadline = Date().addingTimeInterval(5)
        while !done, Date() < deadline { RunLoop.main.run(until: Date().addingTimeInterval(0.01)) }
        let engine = EmbeddedChatEngine(spec: spec, store: store, aiService: ScriptedAIService(), gate: EmbeddedStreamGate())
        engines.append(engine)
        return AnyView(
            EmbeddedChatView(engine: engine, placeholder: "Ask…", accessory: { _ in EmptyView() }, footer: {
                if footer {
                    HStack {
                        Spacer()
                        Button("Skip") {}.buttonStyle(.kitQuiet)
                        Button("Continue") {}.buttonStyle(.kitPrimary)
                    }
                    .padding(Spacing.medium)
                }
            })
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .detailBackground())
    }

    /// The ask drawer on an open question ask (the real `OwnerAskDrawer`).
    private static func ownerAskQuestion() -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let (project, session) = try pool.write { db -> (Int64, TerminalSession) in
                let id = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
                let session = try TerminalSessionQueries.create(
                    db, .init(projectID: id, kind: .shell, title: "Fix the login redirect after SSO", folderPath: "/tmp/acme"))
                return (id, session)
            }
            let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
            let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
            vm.selectedWorkbenchID = project
            vm.terminalSessions[project] = [session]
            let payload = #"{"questions":[{"id":"a","question":"Which session store should the redirect fix use?","#
                + #""options":[{"label":"Server table","description":"One row per session","recommended":true},"#
                + #"{"label":"Cookie","description":"No extra table"}]}]}"#
            let ask = try OwnerAsk(row: Row([
                "id": 412, "project_id": project, "session_id": session.id, "level": "full", "origin": "agent",
                "kind": "question", "title": "Which session store should the redirect fix use?", "status": "open",
                "withdrawn_reason": "", "payload": payload, "answer": "",
                "created_at": ISO8601DateFormatter().string(from: Date())
            ]))
            vm.asks.openDrawer(ask)
            return AnyView(OwnerAskDrawer(vm: vm, ask: ask).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }
}

// MARK: - Scrolled above the end

/// The main chat, the ⌘/ panel and the session chat with the reader above the newest end: "Jump to latest" over the feed.
extension UnifiedChatShotFixtures {
    private static var scrolledBackShots: [DesignShot] {
        [
            DesignShot(name: "chat-scrolled-back", size: NSSize(width: 720, height: 560)) {
                scrolledBack { vm in
                    VStack(spacing: 0) {
                        ChatThreadView(chatVM: vm, ownerName: "Alex")
                        MainChatComposer(chatVM: vm, maxHeight: 120).padding(Spacing.medium)
                    }
                    .macChatStyle(hooks: ChatMacArtifactHooks())
                    .detailBackground()
                }
            },
            DesignShot(name: "chat-panel-scrolled-back", size: NSSize(width: 460, height: 600)) {
                scrolledBack { vm in
                    HelpChatPanel(chatVM: vm).frame(maxWidth: .infinity, maxHeight: .infinity).detailBackground()
                }
            },
            DesignShot(name: "session-chat-scrolled-back", size: NSSize(width: 720, height: 560)) { sessionScrolledBack }
        ]
    }

    /// The session chat's button, which the other two repeat.
    private static var sessionScrolledBack: AnyView {
        let entries = longChat.map {
            SessionFeedEntry(id: "\($0.id)", kind: $0.role == "user" ? "owner" : "agent", at: $0.createdAt, text: $0.text)
        }
        let feed = WorkchatFeed(entries: entries, markdown: SessionFeedMarkdownCache(), expandedEvents: []) { _ in }
        var context = feed.context()
        var follow = ChatFeedFollow(conversationID: 1)
        follow.anchorsBottom = true
        context.follow = follow
        return AnyView(
            VStack(spacing: 0) {
                ChatUI.ChatFeedView(messages: feed.messages, context: context, reader: .none)
                    .macChatStyle(hooks: .app, look: .workchat)
                Divider()
                WorkchatComposer(model: WorkchatPolishRealShotFixtures.model(), working: false)
            }
            .detailBackground()
            .background(ScrollsBack())
        )
    }

    private static func scrolledBack(_ view: (ChatViewModel) -> some View) -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let vm = ChatViewModel(client: ShotChatClient(), dbPool: pool, provider: .claude)
            chats.append(vm)
            vm.select(conversationID: 7)
            vm.conversation.stop()
            vm.conversation.store.apply(.snapshot(ChatFeed(
                conversation: ChatFeed.Conversation(id: 7, title: "Q3 roadmap summary"), messages: longChat
            )))
            vm.conversation.reachability = .connected
            return AnyView(view(vm).environment(AppState()).background(ScrollsBack()))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static let longChat = (Int64(1)...20).map { id in
        let asks = !id.isMultiple(of: 2)
        return ChatFeed.Message(
            id: id, role: asks ? "user" : "assistant",
            text: asks ? "What is still open in week \(id) of the plan?"
                : "Two items are open: the SSO deadline and the export API. Both have an owner, and neither blocks the release.",
            createdAt: Date(timeIntervalSince1970: 1_794_000_000 + Double(id) * 60)
        )
    }

    /// Scrolls the window's feed, the scroll view with the tallest content, 480 pt above its newest end (offset 0): one
    /// step a run-loop turn, as a wheel does, inside the time a shot gives its view to settle.
    private struct ScrollsBack: NSViewRepresentable {
        func makeNSView(context: Context) -> NSView { Probe() }
        func updateNSView(_ view: NSView, context: Context) {}

        private final class Probe: NSView {
            override func viewDidMoveToWindow() {
                super.viewDidMoveToWindow()
                if window != nil { step(12) }
            }

            private func step(_ left: Int) {
                guard left > 0 else { return }
                DispatchQueue.main.async { [weak self] in
                    guard let root = self?.window?.contentView else { return }
                    root.layoutSubtreeIfNeeded()
                    func all(_ view: NSView) -> [NSScrollView] {
                        ((view as? NSScrollView).map { [$0] } ?? []) + view.subviews.flatMap(all)
                    }
                    let tallest = all(root).max { ($0.documentView?.frame.height ?? 0) < ($1.documentView?.frame.height ?? 0) }
                    if let feed = tallest {
                        feed.contentView.scroll(to: NSPoint(x: 0, y: feed.contentView.bounds.origin.y + 40))
                        feed.reflectScrolledClipView(feed.contentView)
                    }
                    self?.step(left - 1)
                }
            }
        }
    }
}

/// One stored row drawn by ChatUI's row, as the embedded chats draw it (the Mac's kit style, no artifact hooks).
@MainActor
enum ChatUIShotRow {
    static func row(
        _ item: ChatThreadItem,
        rowActions: ChatRowActions = ChatRowActions(),
        partActions: ChatPartActions = ChatPartActions()
    ) -> some View {
        message(EmbeddedChatFeedAdapter.messages(rows: [item], live: nil)[0], rowActions: rowActions,
                partActions: partActions)
    }

    static func message(
        _ message: ChatFeed.Message,
        rowActions: ChatRowActions = ChatRowActions(),
        partActions: ChatPartActions = ChatPartActions()
    ) -> some View {
        ChatUI.ChatMessageRow(message: message, parts: ChatMessageParts.parts(for: message),
                              context: ChatPartContext(message: message, actions: partActions), rowActions: rowActions,
                              isTurnRunning: message.status == EmbeddedChatFeedAdapter.pendingStatus, isLast: true)
            .macChatStyle(hooks: ChatMacArtifactHooks(), look: .embedded)
    }
}

/// A client that never answers: the shots set the conversation's state themselves.
private final class ShotChatClient: ChatClient, @unchecked Sendable {
    func send(_ op: ChatOperation) async throws -> ChatEcho { .applied(.none) }
    func feed(_ conversation: Int64) -> AsyncStream<ChatFeedUpdate> { AsyncStream { _ in } }
    func list() -> AsyncStream<ChatListUpdate> { AsyncStream { _ in } }
    var reachability: AsyncStream<ChatReachability> { AsyncStream { _ in } }
}
