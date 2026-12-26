import SwiftUI
import ChatWire
import WatchtowerKit

/// The Watchman chat (#3675 screens B and C): Watchman's header, the goal's panel on top, then the chat with Watchman over the hub
/// (`watchman_chat_start` for this session), its Approve cards and the "Message Watchman…" composer.
struct WatchmanChatView: View {
    @Environment(AppEnvironment.self) private var env
    let model: WatchmanSessionViewModel
    let feedback: WatchmanFeedbackModel
    let replica: WorkbenchReplicaModel
    let open: (WatchmanRoute) -> Void
    /// The chat and the hub its Approve cards are looked up and decided on, taken together (`ProposalChat`).
    @State private var chat: ProposalChat?
    @State private var chatKey: ChatKey?

    /// What the chat was started for: the goal the screen shows (the session's target's, or an armed ancestor's, as
    /// the hub's `watchman_chat_start` takes it). A session moved to another target, or a goal now shown from another
    /// target, gets a new chat, started on that target.
    struct ChatKey: Hashable {
        let sessionID: Int64
        let targetID: Int64

        init(sessionID: Int64, targetID: Int64) {
            self.sessionID = sessionID
            self.targetID = targetID
        }

        init(_ record: WatchmanSession) {
            self.init(sessionID: record.sessionID, targetID: record.goal?.targetID ?? record.targetID)
        }
    }

    /// The chat under the panel, one pane per key: a new key is a new pane, so the old chat leaves the screen
    /// (its subscriptions stop, its draft is kept) and the new one appears, follows the gate and starts.
    static func pane<Header: View>(
        _ chat: InboxTuneSession,
        key: ChatKey,
        chats: ChatsCenter,
        inbox: InboxCenter,
        shot: InboxTuneShot? = nil,
        accessory: ((Int64) -> AnyView?)? = nil,
        messageHeader: ((ChatFeed.Message) -> AnyView?)? = nil,
        intro: AnyView? = nil,
        @ViewBuilder header: @escaping () -> Header
    ) -> some View {
        TuneChatPane(
            session: chat, chats: chats, inbox: inbox, shot: shot, messageAccessory: accessory.map { draw in { draw($0.id) } },
            messageHeader: messageHeader, intro: intro, sendTone: .purple, takesFiles: true, header: header
        ).id(key)
    }

    var body: some View {
        Group {
            if let chat, let chatKey {
                Self.pane(
                    chat.session, key: chatKey, chats: chat.chats, inbox: chat.inbox,
                    accessory: WatchmanJudgeRow.accessory(record: model.record, feedback: feedback),
                    messageHeader: WatchmanMessageHeader.header(record: model.record),
                    intro: AnyView(WatchmanChatIntro(journal: model.record?.journal))
                ) { statusPanel }
            } else {
                VStack(spacing: 0) {
                    statusPanel
                    Spacer()
                }
            }
        }
        .navigationTitle(WatchmanPhoneText.watchmanAccessibility)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .principal) {
                WatchmanScreenTitle(session: model.sessionID, title: session?.title, since: model.record?.since)
            }
        }
        .onChange(of: model.record.map(ChatKey.init), initial: true) {
            guard let key = Self.newChatKey(current: chatKey, record: model.record) else { return }
            chatKey = key
            let deviceID = env.linkedDevice?.deviceID
            chat = env.proposalChat { $0.watchmanChat(sessionID: key.sessionID, targetID: key.targetID, deviceID: deviceID) }
        }
    }

    /// The key of the chat to start now, or nil to keep the one there is: none yet, or the shown goal's target changed.
    /// A record that is gone for a moment keeps the chat.
    static func newChatKey(current: ChatKey?, record: WatchmanSession?) -> ChatKey? {
        guard let record else { return nil }
        let key = ChatKey(record)
        return key == current ? nil : key
    }

    private var session: TerminalSessionState? { replica.snapshot.session(model.sessionID) }

    @ViewBuilder private var statusPanel: some View {
        if let record = model.record {
            WatchmanStatusPanel(record: record, session: session) { open(.progress) }
                .padding(.horizontal, Spacing.large)
                .padding(.vertical, Spacing.regular)
        }
    }
}

/// The marks of the Watchman screens: ✓ met or merged, ✗ not met or sent back, ● running, ○ open or waiting.
enum WatchmanMark {
    static func tone(_ verdict: WatchmanSession.Verdict) -> PhoneTone {
        switch verdict {
        case .met: .green
        case .notMet: .red
        default: .gray
        }
    }

    static func symbol(_ verdict: WatchmanSession.Verdict) -> String {
        switch verdict {
        case .met: "checkmark.circle.fill"
        case .notMet: "xmark.circle.fill"
        default: "circle"
        }
    }

    static func symbol(_ item: WatchmanProgress.Item) -> (String, PhoneTone) {
        if item.stage == .merged { return ("checkmark.circle.fill", .green) }
        if item.blocked || item.sessionID == 0 { return ("circle", .gray) }
        if item.rounds.last?.sentBack == true { return ("xmark.circle.fill", .red) }
        return ("circle.fill", .blue)
    }
}
