import ChatUI
import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// A subagent's chat (board #486), pushed from its row in the workchat:
/// read-only, in the workchat's bubbles (mockup 3) — the lines the subagent
/// was given right, its text left, its own subagents in the agents sheet. Opens scrolled to the newest entry. The session's own chat is the workchat
/// (`WorkchatView`), the only one with a composer.
struct SessionChatView: View {
    static let screen = ChatScreen.subagent

    let replica: WorkbenchReplicaModel
    private let store: ReplicaStore
    private let requester: SessionChatRequester
    private let recordConfirm: (ActionKind, Int) -> Void
    @Environment(AppEnvironment.self) private var env
    @Environment(\.scenePhase) private var scenePhase
    @Environment(\.columnTab) private var columnTab
    @Environment(\.localPushScope) private var pushScope
    @State private var viewModel: SessionChatViewModel
    private let route: SessionChatRoute
    @State private var showsAgents = false
    @State private var doneDisclosure = WorkchatAgents.DoneDisclosure.automatic

    init(
        replica: WorkbenchReplicaModel,
        route: SessionChatRoute,
        store: ReplicaStore,
        requester: SessionChatRequester,
        recordConfirm: @escaping (ActionKind, Int) -> Void
    ) {
        self.replica = replica
        self.store = store
        self.requester = requester
        self.recordConfirm = recordConfirm
        self.route = route
        _viewModel = State(initialValue: SessionChatViewModel(
            sessionID: route.sessionID, agentID: route.agentID, toolUseID: route.toolUseID,
            store: store, requester: requester, recordConfirm: recordConfirm
        ))
    }

    var body: some View {
        Group {
            if let chat = viewModel.chat {
                feed(chat)
            } else {
                waiting
            }
        }
        .background(Color(.systemBackground))
        .pushedTitle("Subagent")
        .toolbar {
            if let badge = agents?.badge {
                ToolbarItem(placement: .topBarTrailing) {
                    WorkchatAgentsButton(badge: badge) { showsAgents = true }
                }
            }
        }
        .sheet(isPresented: $showsAgents) {
            if let agents {
                WorkchatAgentsSheet(
                    agents: agents,
                    disclosure: $doneDisclosure,
                    onOpen: { route in
                        showsAgents = false
                        env.navigation.setLocalPush(route, for: subagentPush)
                    },
                    onClose: { showsAgents = false }
                )
            }
        }
        .dismissesOwnPushes { env.navigation.clearLocalPush(subagentPush) }
        .navigationDestination(item: env.navigation.localPush(subagentPush, as: SessionChatRoute.self)) { route in
            Self(replica: replica, route: route, store: store, requester: requester, recordConfirm: recordConfirm)
                .detailRoot(isFirst: false)
                .environment(\.localPushScope, subagentPush.slot)
        }
        .onChange(of: scenePhase) { _, phase in
            if phase == .background { viewModel.enteredBackground() }
        }
        .onAppear { viewModel.appeared() }
        .onDisappear { viewModel.disappeared() }
    }

    /// The subagent pushed over this chat, kept in `AppNavigation` so a fold, which builds the stack again, keeps
    /// it (iPhone Duo spec §7).
    private var subagentPush: LocalPushKey {
        LocalPushKey(tab: columnTab ?? env.navigation.tab,
                     slot: "session-chat-\(route.sessionID)-\(route.agentID ?? "main")-subagent", scope: pushScope)
    }

    /// The chat's subagents, built once per render for the button and the sheet.
    private var agents: WorkchatAgents? {
        viewModel.chat.map { WorkchatAgents(entries: $0.entries, sessionID: viewModel.sessionID, isKept: viewModel.showsKeptEntries) }
    }

    private var waiting: some View {
        VStack(spacing: Spacing.medium) {
            if viewModel.waitingForKeys {
                Text("Unlock this iPhone to see the chat.")
            } else if viewModel.waitingTooLong {
                Text(SessionChatText.tooLong).multilineTextAlignment(.center)
            } else {
                ProgressView()
                Text(SessionChatText.asking)
            }
        }
        .font(TypeScale.meta)
        .foregroundStyle(.secondary)
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private func feed(_ chat: SessionChat) -> some View {
        // Read-only, so no reader's signals; a report always opens at its newest entry, so no place either.
        BubbleFeed(readingPlace: nil, isInSight: true, reader: .none, rows: [], onPlaceReached: {}, items: {
            if let keptAt = viewModel.keptAt {
                KeptChatCaption(keptAt: keptAt, waitingTooLong: viewModel.waitingTooLong).bottomUpItem()
            }
            let entries = WorkchatAgents.dialog(chat.entries)
            WorkchatEntryRow.feedItems(entries) { viewModel.newestBubbleAppeared() }
            if entries.isEmpty {
                ChatBubble(role: .watchtower, text: "No messages yet")
                    .onAppear { viewModel.newestBubbleAppeared() }
                    .bottomUpItem()
            }
            if let earlier = viewModel.earlierText {
                ChatBubble(role: .watchtower, text: earlier).bottomUpItem()
            }
        })
    }
}

/// One entry of a `BubbleFeed` that a reading place can name.
typealias BubbleFeedRow = BottomUpRow

/// A session's bubbles, opened where the reader left them, or at the newest one and kept there (`BottomUpRowsScroll`).
/// The items are listed newest first, each with `.bottomUpItem()`; `rows` are the chat's entries among them, oldest
/// first.
struct BubbleFeed<Items: View>: View {
    let readingPlace: ChatReadingPlace?
    let isInSight: Bool
    let reader: ChatReaderSignals
    let rows: [BubbleFeedRow]
    var isPartial = false
    var isTurnRunning = false
    let onPlaceReached: () -> Void
    var onRestoring: (Bool) -> Void = { _ in }
    @ViewBuilder let items: () -> Items

    var body: some View {
        BottomUpRowsScroll(
            readingPlace: readingPlace, isInSight: isInSight, reader: reader, rows: rows, isPartial: isPartial,
            isTurnRunning: isTurnRunning, onPlaceReached: onPlaceReached, onRestoring: onRestoring
        ) {
            LazyVStack(alignment: .leading, spacing: Spacing.medium) { items() }
                .padding(.horizontal, Spacing.large)
                .padding(.vertical, Spacing.regular)
        }
    }
}

/// The screen's fixed strings.
enum SessionChatText {
    static let asking = "Asking your tower…"
    static let tooLong = "Your tower has not sent this chat yet. Is it awake?"

    /// Under a kept copy: when the tower wrote it.
    static func keptAsOf(_ keptAt: Date, now: Date) -> String {
        "as of \(LastSeen.phrase(keptAt, now: now))"
    }
}

/// The "as of" line under the phone's kept copy of a chat, shown until the
/// tower's fresh one replaces it; past the wait limit with no fresh one, the
/// "Is it awake?" hint under it (the kept chat stays).
struct KeptChatCaption: View {
    let keptAt: Date
    let waitingTooLong: Bool

    var body: some View {
        VStack(spacing: Spacing.compact) {
            TimelineView(.everyMinute) { context in
                Text(SessionChatText.keptAsOf(keptAt, now: context.date))
            }
            if waitingTooLong {
                Text(SessionChatText.tooLong)
            }
        }
        .font(TypeScale.meta)
        .foregroundStyle(.secondary)
        .multilineTextAlignment(.center)
        .frame(maxWidth: .infinity)
    }
}

/// The route of a subagent marker.
enum SessionChatEntryRow {
    /// nil for a marker without its agent id or tool_use id: nothing to open.
    static func route(for subagent: SessionChat.Entry.Subagent, sessionID: Int64) -> SessionChatRoute? {
        guard !subagent.agentID.isEmpty, !subagent.toolUseID.isEmpty else { return nil }
        return SessionChatRoute(sessionID: sessionID, agentID: subagent.agentID, toolUseID: subagent.toolUseID)
    }
}

/// Markdown text: fenced code blocks monospaced, the rest inline Markdown
/// with its line breaks kept.
struct ChatMarkdown: View {
    private enum Segment {
        case prose(AttributedString)
        case code(String)
    }

    private let segments: [Segment]

    init(text: String) {
        segments = Self.split(text)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            ForEach(Array(segments.enumerated()), id: \.offset) { _, segment in
                switch segment {
                case let .prose(text):
                    Text(text)
                case let .code(code):
                    Text(code)
                        .font(.system(.callout, design: .monospaced))
                        .padding(Spacing.regular)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.control, style: .continuous))
                }
            }
        }
    }

    private static func split(_ text: String) -> [Segment] {
        var result: [Segment] = []
        var prose: [Substring] = []
        var code: [Substring] = []
        var inCode = false
        func flushProse() {
            let joined = prose.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
            prose = []
            guard !joined.isEmpty else { return }
            let options = AttributedString.MarkdownParsingOptions(interpretedSyntax: .inlineOnlyPreservingWhitespace)
            result.append(.prose((try? AttributedString(markdown: joined, options: options)) ?? AttributedString(joined)))
        }
        for line in text.split(separator: "\n", omittingEmptySubsequences: false) {
            if line.trimmingCharacters(in: .whitespaces).hasPrefix("```") {
                if inCode {
                    result.append(.code(code.joined(separator: "\n")))
                    code = []
                } else {
                    flushProse()
                }
                inCode.toggle()
            } else if inCode {
                code.append(line)
            } else {
                prose.append(line)
            }
        }
        if inCode { result.append(.code(code.joined(separator: "\n"))) } else { flushProse() }
        return result
    }
}
