import ChatUI
import ChatWire
import DesignKit
import SwiftUI
import WatchtowerCore

/// The chat with Watchman in the main area: Watchman's notes under a "◈ Watchman · 09:40" header, each decision as
/// one line with OK / Correct…, the newest goal-reached report as its card, the agent's live line over the composer.
struct WatchmanChatPane: View {
    let chat: WatchmanChat
    let model: WatchmanSessionViewModel
    let actions: WatchmanSessionActions
    let state: WatchmanArmedState
    @State private var artifact: ChatArtifactContent?
    @State private var isInSight = true
    @Environment(AppState.self) private var appState: AppState?

    var body: some View {
        let feed = feed
        let reached = model.isReached ? chat.reachedMessage : nil
        let marks = chat.rowMarks
        let shown = WatchmanFeed.messages(feed.messages, marks: marks, reached: reached,
                                          checkinTriggers: chat.checkinTriggers)
        VStack(spacing: 0) {
            ChatUI.ChatFeedView(messages: shown, context: context(feed, marks: marks), reader: chat.engine.readerSignals)
                .feedInSight($isInSight)
                .onChange(of: WatchmanFeed.hasNoRow(model.focusMessage, loaded: feed.messages, shown: shown), initial: true) {
                    if $1 { model.focusMessage = nil }
                }
            if let live = model.liveLine {
                liveLine(live)
            }
            EmbeddedChatComposer(engine: chat.engine, placeholder: WatchmanChatSurface.placeholder,
                                 chipsKey: "watchman-\(chat.targetID)")
            WatchmanModelPillRow(pill: chat.modelPick)
        }
        .embeddedArtifactSheet($artifact)
        .macChatStyle(hooks: .app, look: .embedded)
        .showsActionCards(of: chat.engine.actionFeed)
    }

    private var feed: EmbeddedChatFeed<EmptyView> {
        var feed = EmbeddedChatFeed(
            engine: chat.engine, density: .regular, accessory: { _ in EmptyView() }, openArtifact: { artifact = $0 })
        feed.runningElsewhereLine = WatchmanChatSurface.runningElsewhere
        feed.readingPlaces = appState?.readingPlaceStore
        feed.isInSight = isInSight
        return feed
    }

    private func context(
        _ feed: EmbeddedChatFeed<EmptyView>, marks: [Int64: WatchmanChatMark]
    ) -> ChatFeedContext {
        var context = feed.context(follows: true)
        let calendar = model.calendar
        context.messageHeader = { message in
            guard message.role == "assistant" else { return nil }
            return AnyView(Label(WatchmanSessionCopy.header(message.createdAt, calendar: calendar),
                                 systemImage: WatchmanStyle.icon)
                .font(.caption)
                .foregroundStyle(.secondary))
        }
        context.systemRow = { message in AnyView(systemRow(message, mark: marks[message.id])) }
        context.focusMessageID = model.focusMessage
        // A decision chosen since then stays.
        let clearFocus = { [model, focus = model.focusMessage] in
            if model.focusMessage == focus { model.focusMessage = nil }
        }
        context.onFocusApplied = clearFocus
        context.onFocusAbandoned = clearFocus
        return context
    }

    @ViewBuilder private func systemRow(_ message: ChatFeed.Message, mark: WatchmanChatMark?) -> some View {
        switch mark {
        case let .decision(id):
            if let item = chat.items[id] {
                WatchmanDecisionLine(model: model, item: item, at: message.createdAt) { model.open(.decision(id)) }
            } else {
                Text(message.text).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
        case let .goalReached(handedAt):
            WatchmanReachedCard(model: model, actions: actions, at: message.createdAt,
                                report: WatchmanReachedReport(note: message.text, handedAt: handedAt,
                                                              reachedAt: message.createdAt, state: state))
        default:
            Text(WatchmanFeed.systemText(message.text, mark: mark)).font(.caption).foregroundStyle(.secondary)
        }
    }

    private func liveLine(_ line: String) -> some View {
        HStack(spacing: Spacing.compact) {
            Circle()
                .fill(Tone.status("purple"))
                .frame(width: IconSize.stateDot, height: IconSize.stateDot)
            Text(line)
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: Spacing.regular)
            Button(WatchmanSessionCopy.journal, action: actions.openJournal)
                .buttonStyle(.link)
                .font(.caption)
        }
        .padding(.horizontal, Spacing.page)
        .padding(.vertical, Spacing.small)
    }
}

/// The goal chat's model pill under its composer, as the main chat's sits under its field (#3014 D-M3), with the
/// line of a pick that could not be stored. It stays open while a turn runs: that pick applies to the next turn.
struct WatchmanModelPillRow: View {
    let pill: WatchmanModelPill

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if let error = pill.error {
                Text(error).font(.caption).foregroundStyle(Tone.warning)
            }
            if let line = pill.toolsLine {
                Text(line).font(.caption).foregroundStyle(.secondary)
            }
            ChatRoutingPill(label: pill.label, menu: pill.menu, enabled: !pill.storing) { item in
                Task { await pill.pick(item) }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, Spacing.page)
        .padding(.bottom, Spacing.small)
    }
}

/// How Watchman's own notes enter the feed: a decision line, the newest goal-reached report and a plain note (the
/// hand-over line, any key this build does not know) draw as rows of their own (`ChatFeedContext.systemRow`), with no
/// message buttons; the owner-role row that starts a progress report is not drawn, its reply is; an older report and
/// every reply stay a message. A trigger is known from its own key (`checkinTriggers`), so it never shows
/// while the notes are read or when that read fails.
enum WatchmanFeed {
    static func messages(
        _ messages: [ChatFeed.Message],
        marks: [Int64: WatchmanChatMark],
        reached: Int64?,
        checkinTriggers: Set<Int64> = []
    ) -> [ChatFeed.Message] {
        messages.compactMap { message in
            if checkinTriggers.contains(message.id) { return nil }
            return switch marks[message.id] {
            case .decision, .note: row(message)
            case .goalReached where message.id == reached: row(message)
            case .checkin where message.role == "user": nil
            default: message
            }
        }
    }

    /// The text of a system row with no view of its own. Only Watchman's plain note is Markdown: the engine's rows (an
    /// interrupted turn, a stopped one) are drawn as they are written.
    static func systemText(_ text: String, mark: WatchmanChatMark?) -> AttributedString {
        mark == .note ? noteText(text) : AttributedString(text)
    }

    /// A plain note's text as its row draws it: inline Markdown without links, since a title it quotes is not ours.
    static func noteText(_ text: String) -> AttributedString {
        var styled = AgentFinishedRow.inlineMarkdown(text)
        styled.link = nil
        return styled
    }

    /// The message to bring into view will never have a row: it is not drawn, or messages newer than it are loaded and
    /// it is not. One newer than all of them may still come.
    static func hasNoRow(_ focus: Int64?, loaded: [ChatFeed.Message], shown: [ChatFeed.Message]) -> Bool {
        guard let focus, let newest = loaded.map(\.id).max(), focus <= newest else { return false }
        return !shown.contains { $0.id == focus }
    }

    private static func row(_ message: ChatFeed.Message) -> ChatFeed.Message {
        ChatFeed.Message(id: message.id, role: ChatMessageRow.systemRole, text: message.text,
                         createdAt: message.createdAt)
    }
}

/// One decision in the chat: its time, what was asked and what Watchman did, on one line; OK / Correct… while it is
/// yours to judge, ✓ OK'd from the press on. The line opens the decision in the side panel.
struct WatchmanDecisionLine: View {
    let model: WatchmanSessionViewModel
    let item: WatchmanItem
    let at: Date
    let open: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            HStack(spacing: Spacing.compact) {
                Button(action: open) {
                    HStack(spacing: Spacing.compact) {
                        Text(WatchmanJournalCopy.time(at, calendar: model.calendar))
                            .font(.caption.monospacedDigit())
                            .foregroundStyle(.secondary)
                        Text(WatchmanSessionCopy.decisionLine(item))
                            .font(.callout)
                            .lineLimit(1)
                            .truncationMode(.tail)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                if model.isOKd(item) {
                    Text(WatchmanSessionCopy.okGiven).font(.caption).foregroundStyle(.secondary).fixedSize()
                }
                WatchmanFeedbackButtons(model: model, item: item)
            }
            if let line = model.feedbackLines[item.id] {
                Text(line).font(.caption).foregroundStyle(Tone.warning)
            }
        }
    }
}

/// The goal-reached report while the goal stays reached: the goal, its numbers, each criterion with its evidence,
/// what is left for the owner, and Finish session / New goal… / Progress ›.
struct WatchmanReachedCard: View {
    let model: WatchmanSessionViewModel
    let actions: WatchmanSessionActions
    let at: Date
    let report: WatchmanReachedReport

    var body: some View {
        if let panel = model.panel {
            VStack(alignment: .leading, spacing: Spacing.small) {
                Label(WatchmanSessionCopy.reachedLine(at, calendar: model.calendar, report: report), systemImage: WatchmanStyle.icon)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                VStack(alignment: .leading, spacing: Spacing.compact) {
                    Text(panel.goal).font(.callout.weight(.semibold))
                    Text(WatchmanSessionCopy.reachedStats(lasted: report.lasted, progress: model.progress,
                                                          decisions: model.snapshot?.decisions.total ?? 0))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    ForEach(panel.criteria) { criterion in
                        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                            Text(WatchmanMarks.verdict(criterion.verdict))
                                .foregroundStyle(WatchmanMarks.tone(criterion.verdict))
                            Text(criterion.text)
                            if let label = criterion.evidence?.first?.label, !label.isEmpty {
                                Text(label).foregroundStyle(.secondary)
                            }
                        }
                        .font(.callout)
                    }
                    left
                    HStack(spacing: Spacing.compact) {
                        if report.offersFinish {
                            Button(WatchmanSessionCopy.finish, action: actions.finish).buttonStyle(.kitPrimary)
                        }
                        if let newGoal = actions.newGoal {
                            Button(WatchmanSessionCopy.newGoal, action: newGoal).buttonStyle(.kitSecondary)
                        }
                        Button(WatchmanSessionCopy.progress, action: model.openProgress).buttonStyle(.kitQuiet)
                    }
                    .controlSize(.small)
                    .padding(.top, Spacing.small)
                }
                .padding(Spacing.medium)
                .card()
            }
        }
    }

    @ViewBuilder private var left: some View {
        let merge = report.merge
        let decisions = model.leftForOwner
        Text(WatchmanSessionCopy.leftForYou).font(.caption.weight(.semibold)).padding(.top, Spacing.small)
        if merge == nil, decisions.isEmpty {
            Text(WatchmanSessionCopy.nothingLeft).font(.callout).foregroundStyle(.secondary)
        }
        if let merge {
            Text(merge).font(.callout)
        }
        ForEach(decisions) { item in
            Button(WatchmanJournalCopy.question(item)) { model.open(.decision(item.id)) }
                .buttonStyle(.link)
                .lineLimit(1)
        }
    }
}
