import ChatUI
import SwiftUI
import WatchtowerCore

/// The drawer's footer (spec 2026-10-03 Part 8). An open ask: Dismiss
/// (closes the ask unanswered, board #223 — it replaced Later; the drawer's
/// × still closes it with the draft kept) and the ask's answer buttons — Request
/// changes / Approve (Send answer on a verdict-optional review, board #1260),
/// Send ("N not checked" above it), Answer — enabled per
/// `OwnerAskPresentation.canAnswer`, with the reason when they are not;
/// their keys (⌘↩, a review's Request changes ⌘⇧↩) in their help.
/// A closed ask: what became of it, and Discard draft while a draft is kept
/// (an ask withdrawn under the owner's answer).
struct OwnerAskAnswerBar: View {
    let asks: OwnerAsksViewModel
    let ask: OwnerAsk
    /// Off under the spec review screen: its own verdicts take their place.
    var showsVerdicts = true
    /// The spec review screen that is up, whose Request changes / Approve
    /// (`SpecReviewVerdictButtons`) stand where the classic verdicts do.
    var specReview: SpecReviewModel?
    let statusLine: String

    var body: some View {
        let draft = asks.drafts.askDraft(for: ask.id)
        let answering = asks.isAnswering(ask.id)
        let actions = OwnerAskPresentation.answerActions(for: ask)
        VStack(alignment: .leading, spacing: 6) {
            // A closed ask has nothing to save again (`SpecReviewUnsentComments`).
            if let error = asks.answerErrors[ask.id], ask.isOpen || !OwnerAsksViewModel.isNotSavedMessage(error) {
                Text(error).font(.caption).foregroundStyle(.red).fixedSize(horizontal: false, vertical: true)
            }
            // Why the primary button is off; a review's verdict comes with
            // its button, so only what else is missing shows.
            if showsVerdicts, let primary = actions.last, let blocker = OwnerAskPresentation.blocker(ask, draft: draft, with: primary) {
                Text(blocker).font(.caption).foregroundStyle(.secondary)
            }
            if showsVerdicts, ask.isOpen, let notChecked = OwnerAskPresentation.notChecked(ask, draft: draft) {
                Text(notChecked)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .trailing)
                    .help("Sent as Didn't check")
            }
            // The review verdicts carry their blocker line above them, so
            // Dismiss lines up with their buttons, not with the pair.
            HStack(alignment: ask.isOpen && specReview != nil ? .bottom : .center, spacing: Spacing.regular) {
                if ask.isOpen {
                    Button("Dismiss") {
                        ComposedText.commit()
                        asks.dismiss(ask)
                    }
                        .disabled(answering)
                        .help("Close this ask without answering; the agent goes on without it. Your note goes with it")
                    Spacer()
                    if answering, showsVerdicts { ProgressView().controlSize(.small) }
                    if !showsVerdicts, let specReview {
                        SpecReviewVerdictButtons(model: specReview)
                    }
                    ForEach(showsVerdicts ? actions : [], id: \.verdict) { action in
                        answerButton(action, enabled: OwnerAskPresentation.canAnswer(ask, draft: draft, with: action, answering: answering))
                    }
                } else {
                    Text(statusLine).font(.caption).foregroundStyle(.secondary)
                    Spacer()
                    if !draft.isEmpty {
                        Button("Discard draft", role: .destructive) { asks.drafts.discard(ask.id) }
                    }
                    Button("Close") { asks.closeDrawer(projectID: ask.projectID) }
                }
            }
        }
        .padding(10)
    }

    @ViewBuilder
    private func answerButton(_ action: OwnerAskPresentation.AnswerAction, enabled: Bool) -> some View {
        let button = Button(action.label) {
            ComposedText.commit()
            asks.press(action, on: ask)
        }
            .disabled(!enabled)
            // Not a `.keyboardShortcut`: SwiftUI runs one before the
            // focused view, so it would take ⌘↩ from every field of the
            // window. The drawer's fields and `OwnerAskKeyCatcher` press it.
            .help("Shortcut: \(OwnerAskPresentation.keyLabel(action))")
        if action.isPrimary {
            button.buttonStyle(.borderedProminent)
        } else {
            button
        }
    }
}
