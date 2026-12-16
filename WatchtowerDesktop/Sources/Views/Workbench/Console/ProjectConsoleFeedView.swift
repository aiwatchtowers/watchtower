import AppKit
import ChatUI
import ChatWire
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The console's feed (#2731 §4.2): Now on top, then the days — today open,
/// earlier days folded to one line that keeps an open Confirm card visible.
/// `setupCard` is drawn above the feed while the project has no merge
/// choice; a refusal pointing at it scrolls it into view.
struct ProjectConsoleFeedView<SetupCard: View>: View {
    let model: OrchestratorFeedViewModel
    /// A PR number's GitHub page; nil when the remote is not known.
    var pullRequestURL: (_ folder: String?, _ number: Int) -> URL? = { _, _ in nil }
    @ViewBuilder let setupCard: () -> SetupCard

    static var setupAnchor: String { "orchestrator.setup" }

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.large) {
                    if model.showsSetupCard {
                        setupCard().id(Self.setupAnchor)
                    }
                    if let error = model.loadError {
                        WriteErrorBanner(message: error, onClose: nil)
                    }
                    if let notice = model.notice {
                        Text(notice).font(.caption).foregroundStyle(.secondary)
                    }
                    OrchestratorNowView(card: model.nowCard, refreshing: model.refreshing) {
                        Task { await model.refreshNow() }
                    }
                    ForEach(model.days) { day in
                        OrchestratorDayView(model: model, day: day, pullRequestURL: pullRequestURL)
                    }
                }
                .frame(maxWidth: ProjectConsoleView.maxWidth, alignment: .leading)
                .padding(Spacing.large)
                .frame(maxWidth: .infinity)
            }
            .onChange(of: model.setupCardFocus) {
                withAnimation(Motion.panel) { proxy.scrollTo(Self.setupAnchor, anchor: .top) }
            }
        }
        .sheet(item: Binding(get: { model.journal.correcting }, set: { model.journal.correcting = $0 })) { _ in
            WatchmanCorrectSheet(model: model.journal)
        }
    }
}

/// The feed's fixed copy (spec §4.2 and the mockup).
enum OrchestratorFeedView {
    /// The action line's link, lowercase as in "· undo".
    static let undoTitle = "undo"
    static let confirmTitle = "Confirm"
    static let cancelTitle = "Cancel"
    static let okTitle = "OK"
    static let correctTitle = "Correct…"
    static let retryTitle = "Retry"
    static let markDoneTitle = WatchmanJournalCopy.markDone
    static let openSessionTitle = "Open session"
    static let openPRTitle = "Open PR"
    static let refreshTitle = "Refresh"
    static let acceptTitle = "Accept"
    static let declineTitle = "Decline"
}

// MARK: - Now

struct OrchestratorNowView: View {
    let card: OrchestratorNowCard
    let refreshing: Bool
    let refresh: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Text(card.header)
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                Spacer(minLength: Spacing.regular)
                // Refresh stays while background AI is paused (D16): it is the owner's own ask.
                if refreshing {
                    ProgressView().controlSize(.mini)
                } else {
                    Button(OrchestratorFeedView.refreshTitle, action: refresh).buttonStyle(.kitQuiet)
                }
            }
            if !card.body.isEmpty {
                Text(card.body).font(.callout).textSelection(.enabled)
            }
            if let banner = card.banner {
                Text(banner)
                    .font(.caption)
                    .foregroundStyle(card.bannerIsError ? Tone.warning : Color.secondary)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}

// MARK: - Days

struct OrchestratorDayView: View {
    let model: OrchestratorFeedViewModel
    let day: OrchestratorFeedDay
    var pullRequestURL: (_ folder: String?, _ number: Int) -> URL? = { _, _ in nil }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Button {
                model.toggleDay(day.id)
            } label: {
                HStack(spacing: Spacing.small) {
                    Image(systemName: day.isExpanded ? "chevron.down" : "chevron.right")
                        .font(.system(size: IconSize.chevron, weight: .semibold))
                    Text(day.isExpanded ? day.title : day.foldedLine)
                        .font(.caption.weight(.semibold))
                }
                .foregroundStyle(.secondary)
            }
            .buttonStyle(.kitQuiet)
            if !day.cleared.isEmpty, day.isExpanded {
                OrchestratorClearedFold(model: model, entries: day.cleared)
            }
            ForEach(day.isExpanded ? day.entries : day.pinned) { entry in
                OrchestratorEntryView(model: model, entry: entry, pullRequestURL: pullRequestURL)
            }
        }
    }
}

/// The actions of a cleared chat, folded under one line.
struct OrchestratorClearedFold: View {
    let model: OrchestratorFeedViewModel
    let entries: [OrchestratorFeedEntry]
    @State private var open = false

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Button {
                open.toggle()
            } label: {
                Text("\(open ? "▾" : "▸") \(OrchestratorFeedViewModel.clearedTitle) · \(entries.count)")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .buttonStyle(.kitQuiet)
            if open {
                ForEach(entries) { OrchestratorEntryView(model: model, entry: $0) }
            }
        }
    }
}

struct OrchestratorEntryView: View {
    let model: OrchestratorFeedViewModel
    let entry: OrchestratorFeedEntry
    var pullRequestURL: (_ folder: String?, _ number: Int) -> URL? = { _, _ in nil }

    var body: some View {
        if let message = entry.message {
            OrchestratorMessageView(message: message, note: model.note(message), attachments: entry.attachments,
                                    onQuote: model.quote)
        } else if let action = entry.action {
            OrchestratorActionView(model: model, action: action)
        } else if let group = model.group(entry) {
            OrchestratorSessionGroupView(model: model, entry: entry, group: group)
        } else if let merge = entry.merge {
            OrchestratorMergeView(model: model, merge: merge, folder: entry.mergeFolder, pullRequestURL: pullRequestURL)
        } else if let coach = entry.coach {
            OrchestratorCoachView(model: model, coach: coach)
        }
    }
}

// MARK: - Messages

/// The owner's words on the right in an accent bubble, the files they sent above it; Watchman's on the left.
struct OrchestratorMessageView: View {
    let message: OrchestratorMessageEntry
    /// The line under a failed or cut-off reply (`OrchestratorFeedViewModel.note`).
    var note: String?
    /// The owner message's files (#3014 A5); a message of files only has no bubble.
    var attachments: [ChatFeed.Attachment] = []
    /// Quote on Watchman's reply (hover button and context menu): hands its text to the composer's batch (#3014 C2).
    /// Nil draws neither.
    var onQuote: ((String) -> Void)?
    @State var hovering = false

    static let quoteTitle = "Quote"

    var body: some View {
        let owner = message.role == "user"
        let text = Text(message.text).font(.callout).textSelection(.enabled)
        if owner {
            // The owner's bubble: right-aligned, at most 70% of the feed's width.
            HStack(spacing: 0) {
                Spacer(minLength: Spacing.hero)
                VStack(alignment: .trailing, spacing: Spacing.small) {
                    ForEach(attachments) { AttachmentPartView(attachment: $0) }
                    if !message.text.isEmpty {
                        text
                            .foregroundStyle(Color.white)
                            .padding(.horizontal, Spacing.medium)
                            .padding(.vertical, Spacing.regular)
                            .background(Color.accentColor,
                                        in: RoundedRectangle(cornerRadius: Radius.bubble, style: .continuous))
                    }
                }
                .containerRelativeFrame(.horizontal, alignment: .trailing) { width, _ in
                    Self.bubbleWidth(width)
                }
            }
        } else {
            VStack(alignment: .leading, spacing: Spacing.small) {
                text
                if let note {
                    Text(note).font(.caption).foregroundStyle(Tone.warning)
                }
            }
            .padding(.vertical, Spacing.regular)
            .frame(maxWidth: .infinity, alignment: .leading)
            .overlay(alignment: .topTrailing) {
                // An overlay takes no room in the row; hidden, it takes no clicks and no VoiceOver focus (the
                // context menu below stays the always-available way).
                if let onQuote, !message.text.isEmpty {
                    Button(Self.quoteTitle) { onQuote(message.text) }
                        .buttonStyle(.kitQuiet)
                        .font(.caption)
                        .opacity(hovering ? 1 : 0)
                        .allowsHitTesting(hovering)
                        .accessibilityHidden(!hovering)
                }
            }
            .contentShape(Rectangle())
            .onHover { hovering = $0 }
            .contextMenu {
                if let onQuote, !message.text.isEmpty {
                    Button(Self.quoteTitle) { onQuote(message.text) }
                }
            }
        }
    }

    /// 70% of the feed's column: the scroll view is wider than the 760 column.
    static func bubbleWidth(_ containerWidth: CGFloat) -> CGFloat {
        min(containerWidth, ProjectConsoleView.maxWidth) * 0.7
    }
}

// MARK: - Action lines

struct OrchestratorActionView: View {
    let model: OrchestratorFeedViewModel
    let action: OrchestratorActionEntry

    var body: some View {
        let line = model.line(action)
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Text(line.symbol)
                    .font(.callout.weight(.semibold))
                    .foregroundStyle(tint(line.mark))
                    .frame(width: ListLayout.markColumn, alignment: .center)
                if line.opens != nil {
                    // A refusal that points at a place: its words are the link.
                    Button(line.text) { model.openRefusal(action) }
                        .buttonStyle(.kitQuiet)
                } else {
                    Text(line.text).font(.callout)
                }
                Spacer(minLength: Spacing.regular)
                links(line)
            }
            Group {
                if let detail = line.detail {
                    Text(detail).font(.caption).foregroundStyle(.secondary)
                }
                if let diff = line.diff {
                    Text(diff)
                        .font(.caption.monospaced())
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                }
                if let note = line.undoNote {
                    Text(note).font(.caption).foregroundStyle(.secondary)
                }
                if let error = model.actionError(action.actionID) {
                    Text(error).font(.caption).foregroundStyle(Tone.status("red"))
                }
                if line.mark == .confirm {
                    confirmCard
                }
            }
            .padding(.leading, ListLayout.markColumn + Spacing.regular)
        }
    }

    @ViewBuilder private func links(_ line: OrchestratorActionLine) -> some View {
        if let session = line.session {
            Button("Open #\(session)") { Task { await model.openSession(session) } }.buttonStyle(.kitQuiet)
        }
        switch line.undo {
        case .available:
            Button(OrchestratorFeedView.undoTitle) { Task { await model.undo(action.actionID) } }
                .buttonStyle(.kitQuiet)
        case .undoing:
            Text(OrchestratorFeedViewModel.undoingText).font(.caption).foregroundStyle(.secondary)
        case .undone:
            if let mark = line.undoneMark {
                Text(mark).font(.caption).foregroundStyle(.secondary)
            }
        case .none:
            EmptyView()
        }
    }

    private var confirmCard: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            if !action.reason.isEmpty {
                Text(action.reason).font(.callout)
            }
            ForEach(Array(OrchestratorFeedViewModel.argsLines(action.argsJSON).enumerated()), id: \.offset) { _, line in
                Text(line).font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
            }
            HStack(spacing: Spacing.regular) {
                Button(OrchestratorFeedView.confirmTitle) { Task { await model.confirm(action) } }
                    .buttonStyle(.kitPrimary)
                Button(OrchestratorFeedView.cancelTitle) { Task { await model.cancel(action) } }
                    .buttonStyle(.kitSecondary)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private func tint(_ mark: OrchestratorActionLine.Mark) -> Color {
        switch mark {
        case .done: Tone.status("green")
        case .refused, .failed: Tone.status("red")
        case .queued, .confirm: Color.accentColor
        }
    }
}

// MARK: - Watchman's decisions on a session

struct OrchestratorSessionGroupView: View {
    let model: OrchestratorFeedViewModel
    let entry: OrchestratorFeedEntry
    let group: OrchestratorSessionGroup

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Button {
                model.toggleGroup(entry)
            } label: {
                header
            }
            .buttonStyle(.plain)
            if group.isExpanded {
                ForEach(group.items) { item in
                    itemRow(item)
                }
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Circle()
                .fill(group.parked ? Tone.warning : Tone.success)
                .frame(width: IconSize.stateDot, height: IconSize.stateDot)
            Text(group.title).font(.callout.weight(.semibold)).lineLimit(1)
            Text(group.summary).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            Spacer(minLength: Spacing.regular)
            Text(group.span).font(.caption).foregroundStyle(.tertiary)
            Image(systemName: group.isExpanded ? "chevron.down" : "chevron.right")
                .font(.system(size: IconSize.chevron, weight: .semibold))
                .foregroundStyle(.secondary)
        }
        .contentShape(Rectangle())
    }

    @ViewBuilder private func itemRow(_ row: OrchestratorSessionGroup.Item) -> some View {
        let item = row.item
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let parked = row.parkedLine {
                HStack(spacing: Spacing.regular) {
                    Text(parked).font(.callout).foregroundStyle(Tone.warning)
                    Spacer(minLength: Spacing.regular)
                    if group.sessionID > 0 {
                        Button(OrchestratorFeedView.openSessionTitle) {
                            Task { await model.openSession(group.sessionID) }
                        }
                        .buttonStyle(.kitQuiet)
                    }
                }
            } else {
                if !item.question.isEmpty {
                    Text(item.question).font(.caption).foregroundStyle(.secondary)
                }
                Text(item.decision.isEmpty ? item.choice : item.decision).font(.callout)
                if !item.why.isEmpty {
                    Text(item.why).font(.caption).foregroundStyle(.secondary)
                }
            }
            if let state = row.state {
                judgement(item.id, state)
            }
        }
    }

    @ViewBuilder private func judgement(_ itemID: Int64, _ state: WatchmanJournalViewModel.FeedState) -> some View {
        if state.canJudge {
            HStack(spacing: Spacing.regular) {
                Button(OrchestratorFeedView.okTitle) { Task { await model.ok(itemID) } }
                    .buttonStyle(.kitSecondary)
                Button(OrchestratorFeedView.correctTitle) { Task { await model.correct(itemID) } }
                    .buttonStyle(.kitQuiet)
            }
        }
        if let line = state.feedbackLine {
            Text(line).font(.caption).foregroundStyle(.tertiary)
        }
        if let line = state.sendLine {
            HStack(spacing: Spacing.regular) {
                Text(line).font(.caption).foregroundStyle(state.sendFailed ? Tone.warning : Color.secondary)
                if state.sendFailed {
                    Button(OrchestratorFeedView.retryTitle) { Task { await model.retrySend(itemID) } }
                        .buttonStyle(.kitQuiet)
                }
            }
        }
        if state.canMarkDone {
            Button(OrchestratorFeedView.markDoneTitle) { Task { await model.markDone(itemID) } }
                .buttonStyle(.kitSecondary)
        }
        if state.canUndo {
            Button(OrchestratorFeedView.undoTitle) { Task { await model.undoItem(itemID) } }
                .buttonStyle(.kitQuiet)
                .disabled(state.undoing)
        }
        if let error = model.itemError(itemID) {
            Text(error).font(.caption).foregroundStyle(Tone.status("red"))
        }
    }
}

// MARK: - Owner merge and coach cards

struct OrchestratorMergeView: View {
    let model: OrchestratorFeedViewModel
    let merge: OrchestratorMergeEntry
    /// The repository folder read with this card (one feed read: its PR
    /// number and its repository never come from different reads).
    let folder: String?
    var pullRequestURL: (_ folder: String?, _ number: Int) -> URL? = { _, _ in nil }

    var body: some View {
        let text = model.mergeText(merge)
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(text.line).font(.callout)
            if let command = text.command {
                Text(command)
                    .font(.caption.monospaced())
                    .textSelection(.enabled)
                    .padding(Spacing.regular)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .card()
            }
            if let error = model.mergeErrors[merge.itemID] {
                Text(error).font(.caption).foregroundStyle(Tone.status("red"))
            }
            if !text.buttons.isEmpty {
                HStack(spacing: Spacing.regular) {
                    ForEach(Array(text.buttons.enumerated()), id: \.offset) { _, button in
                        self.button(button, command: text.command)
                    }
                }
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    @ViewBuilder private func button(_ button: OrchestratorMergeCardText.Button, command: String?) -> some View {
        switch button {
        case .openPR(let number):
            if let url = OrchestratorMergeCardText.prURL(merge.card) ?? pullRequestURL(folder, number) {
                Link(OrchestratorFeedView.openPRTitle, destination: url).buttonStyle(.kitSecondary)
            }
        case .iMergedIt:
            Button("I merged it") { Task { await model.merged(merge, anyway: false) } }.buttonStyle(.kitSecondary)
        case .checkAgain:
            Button("Check again") { Task { await model.merged(merge, anyway: false) } }.buttonStyle(.kitSecondary)
        case .settleAnyway:
            Button("Settle anyway") { Task { await model.merged(merge, anyway: true) } }.buttonStyle(.kitQuiet)
        case .copy:
            Button("Copy") {
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(command ?? "", forType: .string)
            }
            .buttonStyle(.kitQuiet)
        }
    }
}

struct OrchestratorCoachView: View {
    let model: OrchestratorFeedViewModel
    let coach: OrchestratorCoachEntry

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(coach.title).font(.callout.weight(.semibold))
            if !coach.why.isEmpty {
                Text(coach.why).font(.caption).foregroundStyle(.secondary)
            }
            if let error = model.coachErrors[coach.proposalID] {
                Text(error).font(.caption).foregroundStyle(Tone.status("red"))
            }
            HStack(spacing: Spacing.regular) {
                Button(OrchestratorFeedView.acceptTitle) { Task { await model.decideCoach(coach, accept: true) } }
                    .buttonStyle(.kitSecondary)
                Button(OrchestratorFeedView.declineTitle) { Task { await model.decideCoach(coach, accept: false) } }
                    .buttonStyle(.kitQuiet)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}
