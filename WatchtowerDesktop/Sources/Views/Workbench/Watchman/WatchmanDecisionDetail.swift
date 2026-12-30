import DesignKit
import SwiftUI
import WatchtowerCore

/// A decision opened from the side panel: the journal entry, with OK / Correct… while it is yours to judge, and
/// In chat › when the chat has its line.
struct WatchmanDecisionDetail: View {
    let model: WatchmanSessionViewModel
    let itemID: Int64
    let actions: WatchmanSessionActions

    var body: some View {
        WatchmanBackLink(model: model)
        if let item = model.decision(itemID) {
            HStack {
                WatchmanPanelHeader(title: WatchmanSessionCopy.decisionTitle(item, calendar: model.calendar))
                Text(state(item))
                    .font(.caption)
                    .foregroundStyle(WatchmanMarks.decision(item, new: model.offersFeedback(item)).1)
                    .padding(.top, Spacing.medium)
            }
            WatchmanDetailText(text: WatchmanSessionCopy.outcome(item), emphasized: true)
            pair(WatchmanSessionCopy.asked, WatchmanJournalCopy.question(item))
            if !item.choice.isEmpty { pair(WatchmanSessionCopy.answered, item.choice) }
            if !item.rationale.isEmpty { pair(WatchmanSessionCopy.why, item.rationale) }
            pair(WatchmanSessionCopy.sure, WatchmanSessionCopy.sureLine(item))
            if let line = model.feedbackLines[item.id] {
                WriteErrorBanner(message: line, onClose: nil)
                    .padding(.horizontal, Spacing.regular)
            }
            if let send = actions.delivery(item) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                    Label(send.line, systemImage: send.failed ? "exclamationmark.triangle.fill" : "paperplane")
                        .font(.caption)
                        .foregroundStyle(send.failed ? Tone.warning : .secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    if send.failed {
                        Button(WatchmanJournalCopy.retry) { actions.retrySend(item) }.buttonStyle(.kitQuiet)
                    }
                }
                .padding(.horizontal, Spacing.regular)
            }
            WatchmanFeedbackButtons(model: model, item: item, inChat: actions.inChat(item))
                .padding(Spacing.regular)
        }
    }

    private func state(_ item: WatchmanItem) -> String {
        if model.offersFeedback(item) { return WatchmanSessionCopy.new }
        if model.isOKd(item) { return WatchmanSessionCopy.okGiven }
        return item.feedback == "corrected" ? WatchmanSessionCopy.corrected : ""
    }

    private func pair(_ key: String, _ value: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Text(key)
                .font(.caption)
                .foregroundStyle(.secondary)
                .frame(width: ListLayout.markColumn * 2 + Spacing.regular, alignment: .leading)
            Text(value)
                .font(.callout)
                .fixedSize(horizontal: false, vertical: true)
                .textSelection(.enabled)
        }
        .padding(.horizontal, Spacing.regular)
        .padding(.vertical, Spacing.tight)
    }
}

/// OK / Correct… on a decision (its drill-in and its line in the chat), and In chat › where it applies.
struct WatchmanFeedbackButtons: View {
    let model: WatchmanSessionViewModel
    let item: WatchmanItem
    var inChat: (() -> Void)?

    var body: some View {
        HStack(spacing: Spacing.compact) {
            if model.offersFeedback(item) {
                Button(WatchmanJournalCopy.ok) { Task { await model.ok(item) } }
                    .buttonStyle(.kitSecondary)
                Button(WatchmanJournalCopy.correct) { model.correct(item) }
                    .buttonStyle(.kitQuiet)
            }
            if let inChat {
                Button(WatchmanSessionCopy.inChat, action: inChat)
                    .buttonStyle(.kitQuiet)
            }
        }
        .controlSize(.small)
    }
}

/// A decision you said in the Watchman chat: what was written down, and your words. Nothing here is yours to judge.
struct WatchmanOwnerDecisionDetail: View {
    let model: WatchmanSessionViewModel
    let decisionID: Int64

    var body: some View {
        WatchmanBackLink(model: model)
        if let decision = model.ownerDecision(decisionID) {
            WatchmanPanelHeader(title: WatchmanSessionCopy.decisionTitle(
                at: TimeFormatting.parseISO(decision.createdAt), calendar: model.calendar
            ))
            WatchmanDetailText(text: HiddenCharacters.visible(decision.decision), emphasized: true)
            if !decision.ownerQuote.isEmpty {
                WatchmanPanelHeader(title: WatchmanSessionCopy.yourWords)
                WatchmanDetailText(text: HiddenCharacters.visible(decision.ownerQuote))
            }
        }
    }
}
