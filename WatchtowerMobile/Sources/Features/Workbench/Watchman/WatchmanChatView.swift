import SwiftUI
import ChatWire
import WatchtowerKit

/// The Watchman chat (#3675 screens B and C, spec 6.1): Watchman's header, the goal in one line, then the chat with
/// Watchman over the hub (`watchman_chat_start` for this session, sent when this screen opens), its Approve cards and
/// the "Message Watchman…" composer.
struct WatchmanChatView: View {
    @Environment(AppEnvironment.self) private var env
    let model: WatchmanSessionViewModel
    let feedback: WatchmanFeedbackModel
    let replica: WorkbenchReplicaModel
    let openGoal: () -> Void
    /// The chat and the hub its Approve cards are looked up and decided on, taken together (`ProposalChat`).
    @State private var chat: ProposalChat?
    @State private var chatKey: ChatKey?
    /// The last goal shown, for a record that is gone for a moment.
    @State private var keptGoal: String?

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

    /// The chat under the goal line, one pane per key: a new key is a new pane, so the old chat leaves the screen
    /// (its subscriptions stop, its draft is kept) and the new one appears, follows the gate and starts.
    static func pane<Header: View>(
        _ chat: InboxTuneSession,
        key: ChatKey,
        chats: ChatsCenter,
        inbox: InboxCenter,
        shot: InboxTuneShot? = nil,
        messageFrame: ((ChatFeed.Message, AnyView) -> AnyView?)? = nil,
        intro: AnyView? = nil,
        @ViewBuilder header: @escaping () -> Header
    ) -> some View {
        TuneChatPane(
            session: chat, chats: chats, inbox: inbox, shot: shot, messageFrame: messageFrame, intro: intro,
            look: .watchman, takesFiles: true, header: header
        ).id(key)
    }

    var body: some View {
        Group {
            if let chat, let chatKey {
                Self.pane(
                    chat.session, key: chatKey, chats: chat.chats, inbox: chat.inbox,
                    messageFrame: WatchmanMessage.frame(record: model.record, feedback: feedback),
                    intro: AnyView(WatchmanChatIntro())
                ) { goalLine }
            } else {
                VStack(spacing: 0) {
                    goalLine
                    Spacer()
                }
            }
        }
        .navigationTitle(WatchmanPhoneText.watchmanAccessibility)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .principal) {
                WatchmanTitleMenu(chat: chat?.session) {
                    WatchmanScreenTitle(session: model.sessionID, title: session?.title, since: model.record?.since)
                }
            }
        }
        .onChange(of: model.record?.goal?.text, initial: true) { _, text in
            if let text { keptGoal = text }
        }
        // A session taken back starts no chat: its screen closes.
        .onChange(of: armedRecord.map(ChatKey.init), initial: true) {
            guard let key = Self.newChatKey(current: chatKey, record: armedRecord) else { return }
            chatKey = key
            let deviceID = env.linkedDevice?.deviceID
            chat = env.proposalChat { $0.watchmanChat(sessionID: key.sessionID, targetID: key.targetID, deviceID: deviceID) }
        }
    }

    /// The key of the chat to start now, or nil to keep the one there is: none yet, or the shown goal's target changed.
    /// The chat is the goal's: another session that shows the same goal keeps it, with what is typed in it.
    /// A record that is gone for a moment keeps the chat.
    static func newChatKey(current: ChatKey?, record: WatchmanSession?) -> ChatKey? {
        guard let record else { return nil }
        let key = ChatKey(record)
        return key.targetID == current?.targetID ? nil : key
    }

    private var session: TerminalSessionState? { replica.snapshot.session(model.sessionID) }

    private var armedRecord: WatchmanSession? { model.screen == .watchman ? model.record : nil }

    @ViewBuilder private var goalLine: some View {
        if let goal = model.record?.goal?.text ?? keptGoal {
            WatchmanGoalLine(goal: goal, canEdit: model.canEditGoal, open: openGoal)
        }
    }
}

/// The marks of the Watchman screens: ✓ met or merged, ✗ not met or sent back, ● coding, ◐ in review, ○ open or waiting.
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
        if item.blocked { return ("circle", .waitingForYou) }
        if item.sessionID == 0 { return ("circle", .gray) }
        if item.rounds.last?.sentBack == true { return ("xmark.circle.fill", .red) }
        return item.stage == .review ? ("circle.lefthalf.filled", .blue) : ("circle.fill", .purple)
    }
}
