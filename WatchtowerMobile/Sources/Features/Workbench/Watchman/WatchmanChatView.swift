import SwiftUI
import WatchtowerKit

/// The Watchman chat (mockup 1): the live status card on top, then the chat with Watchman over the hub
/// (`watchman_chat_start` for this session), its Approve cards and the "Message Watchman…" composer.
struct WatchmanChatView: View {
    @Environment(AppEnvironment.self) private var env
    let model: WatchmanSessionViewModel
    let feedback: WatchmanFeedbackModel
    let replica: WorkbenchReplicaModel
    let open: (WatchmanRoute) -> Void
    @State private var chat: InboxTuneSession?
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

    /// The chat under the status card, one pane per key: a new key is a new pane, so the old chat leaves the screen
    /// (its subscriptions stop, its draft is kept) and the new one appears, follows the gate and starts.
    static func pane<Header: View>(
        _ chat: InboxTuneSession,
        key: ChatKey,
        chats: ChatsCenter,
        inbox: InboxCenter,
        shot: InboxTuneShot? = nil,
        accessory: ((Int64) -> AnyView?)? = nil,
        @ViewBuilder header: @escaping () -> Header
    ) -> some View {
        TuneChatPane(
            session: chat, chats: chats, inbox: inbox, shot: shot, messageAccessory: accessory.map { draw in { draw($0.id) } },
            header: header
        ).id(key)
    }

    var body: some View {
        Group {
            if let chat, let chatKey {
                Self.pane(
                    chat, key: chatKey, chats: env.chats, inbox: env.inbox,
                    accessory: WatchmanJudgeRow.accessory(record: model.record, feedback: feedback)
                ) { statusCard }
            } else {
                VStack(spacing: 0) {
                    statusCard
                    Spacer()
                }
            }
        }
        .navigationTitle(title)
        .navigationBarTitleDisplayMode(.inline)
        .onChange(of: model.record.map(ChatKey.init), initial: true) {
            guard let key = Self.newChatKey(current: chatKey, record: model.record) else { return }
            chatKey = key
            chat = env.chats.watchmanChat(
                sessionID: key.sessionID, targetID: key.targetID, deviceID: env.linkedDevice?.deviceID)
        }
    }

    /// The key of the chat to start now, or nil to keep the one there is: none yet, or the shown goal's target changed.
    /// A record that is gone for a moment keeps the chat.
    static func newChatKey(current: ChatKey?, record: WatchmanSession?) -> ChatKey? {
        guard let record else { return nil }
        let key = ChatKey(record)
        return key == current ? nil : key
    }

    private var title: String {
        let session = replica.snapshot.sessions.first { $0.id == model.sessionID }
        return session.map { "#\(model.sessionID) \($0.title)" } ?? "#\(model.sessionID)"
    }

    @ViewBuilder private var statusCard: some View {
        if let record = model.record {
            Button { open(.progress) } label: {
                WatchmanStatusCard(record: record)
            }
            .buttonStyle(.plain)
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.regular)
        }
        // A judgement refused after its decision left every record: nothing else would show why.
        ForEach(feedback.strayProblems, id: \.itemID) { problem in
            HStack(alignment: .firstTextBaseline) {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    Text(WatchmanPhoneText.otherDecision).font(TypeScale.meta).foregroundStyle(.secondary)
                    Text(problem.text).font(TypeScale.meta).foregroundStyle(PhoneTone.red.color)
                }
                Spacer(minLength: Spacing.regular)
                Button(WatchmanPhoneText.dismiss) { feedback.dismissProblem(problem.itemID) }.font(TypeScale.meta)
            }
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.small)
        }
    }
}

/// The goal, its criteria bar, the tasks merged of all and what each running task does now.
struct WatchmanStatusCard: View {
    let record: WatchmanSession

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            if let goal = record.goal {
                Text(goal.text).font(TypeScale.rowEmphasis).lineLimit(2).multilineTextAlignment(.leading)
                WatchmanCriteriaBar(criteria: goal.criteria)
            }
            if let progress = record.progress {
                HStack {
                    Text(WatchmanPhoneText.tasks(merged: progress.merged, total: progress.tasks)).font(TypeScale.meta)
                    Spacer()
                    Image(systemName: "chevron.right").font(TypeScale.meta).foregroundStyle(.tertiary)
                }
                let running = progress.items.filter { $0.stage != .merged && $0.sessionID != 0 }
                if !running.isEmpty {
                    Text(running.map { "● #\($0.sessionID) \(WatchmanPhoneText.stage($0))" }.joined(separator: " · "))
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card(.watchman)
    }
}

/// One segment per criterion: green met, red not met, grey open.
struct WatchmanCriteriaBar: View {
    let criteria: [WatchmanSession.Criterion]

    var body: some View {
        HStack(spacing: Spacing.tight) {
            ForEach(criteria) { criterion in
                Capsule().fill(WatchmanMark.tone(criterion.verdict).color.opacity(criterion.verdict == .open ? 0.3 : 1))
            }
        }
        .frame(height: PhoneMetrics.progressBar)
        .accessibilityHidden(true)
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
