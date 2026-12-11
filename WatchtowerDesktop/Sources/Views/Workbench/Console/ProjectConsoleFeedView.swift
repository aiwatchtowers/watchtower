import AppKit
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
    var pullRequestURL: (Int) -> URL? = { _ in nil }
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
                    if let now = model.nowCard {
                        OrchestratorNowView(card: now, refreshing: model.refreshing) {
                            Task { await model.refreshNow() }
                        }
                    }
                    if model.days.isEmpty {
                        Text(OrchestratorFeedView.emptyLine)
                            .font(.callout)
                            .foregroundStyle(.secondary)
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

/// The feed's fixed copy.
enum OrchestratorFeedView {
    static let emptyLine = "Nothing happened on this project in the last week."
    static let undoTitle = "Undo"
    static let confirmTitle = "Confirm"
    static let cancelTitle = "Cancel"
    static let okTitle = "OK"
    static let correctTitle = "Correct…"
    static let openSessionTitle = "Open session"
    static let refreshTitle = "Refresh"
    static let pausedLine = "Background AI is paused — Now is not refreshed."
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
                Text("NOW")
                    .font(.caption.weight(.semibold))
                    .tracking(Tracking.caps)
                    .foregroundStyle(.secondary)
                Text(card.meta).font(.caption).foregroundStyle(.tertiary)
                Spacer(minLength: Spacing.regular)
                if refreshing {
                    ProgressView().controlSize(.mini)
                } else if !card.paused {
                    Button(OrchestratorFeedView.refreshTitle, action: refresh).buttonStyle(.kitQuiet)
                }
            }
            if let banner = card.banner {
                Text(banner).font(.caption).foregroundStyle(Tone.status("red"))
            }
            if card.paused {
                Text(OrchestratorFeedView.pausedLine).font(.caption).foregroundStyle(.secondary)
            }
            Text(card.body).font(.callout).textSelection(.enabled)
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
    var pullRequestURL: (Int) -> URL? = { _ in nil }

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
    var pullRequestURL: (Int) -> URL? = { _ in nil }

    var body: some View {
        if let message = entry.message {
            OrchestratorMessageView(message: message)
        } else if let action = entry.action {
            OrchestratorActionView(model: model, action: action)
        } else if let group = entry.watchman {
            OrchestratorSessionGroupView(model: model, group: group)
        } else if let merge = entry.merge {
            OrchestratorMergeView(model: model, merge: merge, pullRequestURL: pullRequestURL)
        } else if let coach = entry.coach {
            OrchestratorCoachView(model: model, coach: coach)
        }
    }
}

// MARK: - Messages

/// The owner's words on the right in an accent bubble; Watchman's on the left.
struct OrchestratorMessageView: View {
    let message: OrchestratorMessageEntry

    var body: some View {
        let owner = message.role == "user"
        let text = Text(message.text).font(.callout).textSelection(.enabled)
        if owner {
            // The owner's bubble: right-aligned, at most 70% of the feed's width.
            HStack(spacing: 0) {
                Spacer(minLength: Spacing.hero)
                text
                    .foregroundStyle(Color.white)
                    .padding(.horizontal, Spacing.medium)
                    .padding(.vertical, Spacing.regular)
                    .background(Color.accentColor, in: RoundedRectangle(cornerRadius: Radius.bubble, style: .continuous))
                    .containerRelativeFrame(.horizontal, alignment: .trailing) { width, _ in width * 0.7 }
            }
        } else {
            text
                .padding(.vertical, Spacing.regular)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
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
                Text(line.text).font(.callout)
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
        if line.opens != nil {
            Button(line.opens == "setup_card" ? "Open the setup card" : "Open Project setup") {
                model.openRefusal(action)
            }
            .buttonStyle(.kitQuiet)
        }
        if let session = line.session {
            Button("Open #\(session)") { model.openSession(session) }.buttonStyle(.kitQuiet)
        }
        switch line.undo {
        case .available:
            Button(OrchestratorFeedView.undoTitle) { Task { await model.undo(action.actionID) } }
                .buttonStyle(.kitQuiet)
        case .undoing:
            Text(OrchestratorFeedViewModel.undoingText).font(.caption).foregroundStyle(.secondary)
        case .undone:
            Text("Undone").font(.caption).foregroundStyle(.tertiary)
        case .none:
            EmptyView()
        }
    }

    private var confirmCard: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            if !action.reason.isEmpty {
                Text(action.reason).font(.callout)
            }
            Text(action.argsJSON)
                .font(.caption.monospaced())
                .foregroundStyle(.secondary)
                .textSelection(.enabled)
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
    let group: OrchestratorWatchmanEntry

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(spacing: Spacing.regular) {
                Text(group.sessionTitle.isEmpty ? "Session #\(group.sessionID)" : group.sessionTitle)
                    .font(.callout.weight(.semibold))
                Spacer(minLength: Spacing.regular)
                Button(OrchestratorFeedView.openSessionTitle) { model.openSession(group.sessionID) }
                    .buttonStyle(.kitQuiet)
            }
            ForEach(group.items, id: \.id) { item in
                itemRow(item)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    @ViewBuilder private func itemRow(_ item: OrchestratorWatchmanItem) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if item.state == "parked" {
                Text("Parked: \(item.parkReason.isEmpty ? item.question : item.parkReason)")
                    .font(.callout)
                    .foregroundStyle(Tone.status("red"))
            } else {
                if !item.question.isEmpty {
                    Text(item.question).font(.caption).foregroundStyle(.secondary)
                }
                Text(item.decision.isEmpty ? item.choice : item.decision).font(.callout)
                if !item.why.isEmpty {
                    Text(item.why).font(.caption).foregroundStyle(.secondary)
                }
            }
            if let judgement = model.journal.judgement(item.id) {
                if judgement.canJudge {
                    HStack(spacing: Spacing.regular) {
                        Button(OrchestratorFeedView.okTitle) { Task { await model.ok(item.id) } }
                            .buttonStyle(.kitSecondary)
                        Button(OrchestratorFeedView.correctTitle) { Task { await model.correct(item.id) } }
                            .buttonStyle(.kitQuiet)
                    }
                } else if let line = judgement.line {
                    Text(line).font(.caption).foregroundStyle(.tertiary)
                }
            }
        }
    }
}

// MARK: - Owner merge and coach cards

struct OrchestratorMergeView: View {
    let model: OrchestratorFeedViewModel
    let merge: OrchestratorMergeEntry
    var pullRequestURL: (Int) -> URL? = { _ in nil }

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
            if let url = pullRequestURL(number) {
                Link("Open PR #\(number)", destination: url).buttonStyle(.kitSecondary)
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
