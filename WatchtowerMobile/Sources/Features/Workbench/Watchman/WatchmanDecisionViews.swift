import SwiftUI
import WatchtowerKit

/// OK / Correct… under one of Watchman's decisions (mockup 7's chat line, and the decision's detail), or what came of
/// it: the judgement the record has, one on its way ("Sent — waits for your tower"), or why it was refused.
struct WatchmanJudgeRow: View {
    let decision: WatchmanSession.Decision
    let feedback: WatchmanFeedbackModel
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnTab) private var columnTab
    @Environment(\.localPushScope) private var pushScope

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let shown = feedback.judgement(of: decision) {
                Text(WatchmanPhoneText.judgement(verdict: shown.verdict, text: shown.text))
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                if !isOnItsWay, let delivery = WatchmanPhoneText.correctionDelivery(decision, verdict: shown.verdict) {
                    Text(delivery).font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
            if case .waits? = feedback.state(of: decision.itemID) {
                Text(WatchmanText.sentWaits).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            if case let .failed(text)? = feedback.state(of: decision.itemID) {
                HStack(alignment: .firstTextBaseline) {
                    Text(text).font(TypeScale.meta).foregroundStyle(PhoneTone.red.color)
                    Spacer(minLength: Spacing.regular)
                    Button(WatchmanPhoneText.dismiss) { feedback.dismissProblem(decision.itemID) }.font(TypeScale.meta)
                }
            }
            if feedback.canJudge(decision) {
                HStack(spacing: Spacing.regular) {
                    Button(WatchmanPhoneText.ok) { feedback.approve(decision) }
                    Button(WatchmanPhoneText.correct) { correct() }
                }
                .buttonStyle(SmallActionStyle())
            }
        }
    }

    /// Correct… opens on the tab's host (`TabSheet.watchmanCorrection`), so a fold keeps it and its text.
    private func correct() {
        let request = WatchmanCorrectionRequest(decision: decision, feedback: feedback)
        env.navigation.present(.watchmanCorrection(request), in: columnTab ?? env.navigation.tab, scope: pushScope)
    }

    /// The judgement is still going to the tower: its own line says so.
    private var isOnItsWay: Bool {
        switch feedback.state(of: decision.itemID) {
        case .sending?, .waits?: true
        default: false
        }
    }

    /// The chat's accessory: OK / Correct… under a line that is one of the goal's decisions, nothing under any other.
    static func accessory(record: WatchmanSession?, feedback: WatchmanFeedbackModel) -> (Int64) -> AnyView? {
        { messageID in
            guard let decision = record?.goal?.decision(messageID: messageID) else { return nil }
            return AnyView(Self(decision: decision, feedback: feedback))
        }
    }
}

/// Correct…: what Watchman should have done. Send is off while it is blank or over the tower's limit; the text goes
/// to your tower as the decision's correction, and your Mac types it into the session.
struct WatchmanCorrectSheet: View {
    let decision: WatchmanSession.Decision
    let send: (String) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var text = ""
    @State private var detent = PresentationDetent.medium

    var body: some View {
        NavigationStack {
            Form {
                Section(WatchmanPhoneText.asked) { Text(decision.question).font(TypeScale.rowTitle) }
                Section(WatchmanPhoneText.answered) { Text(decision.choice).font(TypeScale.rowTitle) }
                Section {
                    TextField(WatchmanPhoneText.correctPlaceholder, text: $text, axis: .vertical).lineLimit(3...10)
                } footer: {
                    if isTooLong { Text(WatchmanPhoneText.correctionTooLong).foregroundStyle(PhoneTone.red.color) }
                }
            }
            .navigationTitle(WatchmanPhoneText.correctTitle)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button(WatchmanPhoneText.cancel) { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    Button(WatchmanPhoneText.send) {
                        send(text)
                        dismiss()
                    }
                    .disabled(!WatchmanFeedbackModel.canSend(correction: text))
                }
            }
        }
        .presentationDetents([.medium, .large], selection: $detent)
        .coversChat(while: detent == .large)
    }

    private var isTooLong: Bool {
        !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !WatchmanFeedbackModel.canSend(correction: text)
    }
}

/// A decision's detail (mockup 1b on the phone): when, new or judged, what was asked and answered, OK / Correct…,
/// and In chat, back to the Watchman chat.
struct WatchmanDecisionView: View {
    let decision: WatchmanSession.Decision
    let feedback: WatchmanFeedbackModel
    /// Nil when the session shows no Watchman chat (taken back meanwhile).
    let inChat: (() -> Void)?

    var body: some View {
        List {
            Section {
                HStack {
                    Text(WatchmanPhoneText.decisionTitle(decision)).font(TypeScale.rowEmphasis)
                    Spacer()
                    if decision.isNew {
                        Text(WatchmanPhoneText.new).font(TypeScale.meta).foregroundStyle(PhoneTone.blue.color)
                    }
                }
            }
            if !decision.question.isEmpty {
                Section(WatchmanPhoneText.asked) { Text(decision.question).font(TypeScale.rowTitle) }
            }
            if !decision.choice.isEmpty {
                Section(WatchmanPhoneText.answered) { Text(decision.choice).font(TypeScale.rowTitle) }
            }
            Section {
                WatchmanJudgeRow(decision: decision, feedback: feedback)
                if let inChat {
                    Button(action: inChat) {
                        HStack {
                            Text(WatchmanPhoneText.inChat).font(TypeScale.rowTitle)
                            Spacer()
                            Image(systemName: "chevron.right").font(TypeScale.meta).foregroundStyle(.tertiary)
                        }
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle(WatchmanPhoneText.decision)
        .navigationBarTitleDisplayMode(.inline)
    }
}
