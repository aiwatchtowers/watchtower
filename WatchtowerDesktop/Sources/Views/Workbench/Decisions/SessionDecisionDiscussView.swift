import ChatUI
import SwiftUI
import WatchtowerCore

/// A decisions list's place showing either its own content or the Discuss
/// chat on one decision (mockup `session-decisions-discuss`), as the asks
/// drawer shows a "Not clear?" chat in place of the question. The content
/// stays in the tree under the chat (no opacity, hit testing or
/// accessibility), so its scroll and state survive **Back to decisions**.
struct SessionDecisionDiscussLayer<Content: View>: View {
    @ObservedObject var decisions: SessionDecisionsViewModel
    let center: SessionDecisionDiscussCenter?
    /// The card's ask and target links.
    let actions: SessionDecisionActions
    @ViewBuilder let content: Content

    var body: some View {
        let shown = decisions.discussing.flatMap { decision in center.map { (decision, $0) } }
        ZStack(alignment: .top) {
            content
                .opacity(shown == nil ? 1 : 0)
                .allowsHitTesting(shown == nil)
                .accessibilityHidden(shown != nil)
            if let (decision, center) = shown {
                SessionDecisionDiscussPane(center: center, decision: decision, actions: actions) {
                    decisions.discussing = nil
                }
                // Another decision's chat is a new pane, never this one's state.
                .id(decision.id)
                .frame(maxWidth: ReadableColumn.maxLineWidth, maxHeight: .infinity)
                .frame(maxWidth: .infinity)
            }
        }
    }
}

extension SessionDecisionActions {
    /// These actions with **Discuss** opening the chat in `decisions`' place;
    /// without a chat center that can run (no CLI) it stays disabled.
    @MainActor
    func discussing(in decisions: SessionDecisionsViewModel, center: SessionDecisionDiscussCenter?) -> Self {
        var actions = self
        if center?.isAvailable == true {
            // A row's button calls it, on the main actor.
            actions.onDiscuss = { [weak decisions] decision in
                MainActor.assumeIsolated { decisions?.discussing = decision }
            }
        }
        return actions
    }
}

/// The chat on one decision: the strip (**‹ Back to decisions**, the
/// decision's number), the decision's compact card, then the chat once its
/// engine is in the center, before that a spinner or the open's failure.
/// It opens the chat from `.task`, so Back while the conversation is
/// found cancels the open: no engine, no turn.
struct SessionDecisionDiscussPane: View {
    let center: SessionDecisionDiscussCenter
    let decision: SessionDecision
    let actions: SessionDecisionActions
    let onBack: () -> Void
    /// Retry's open, cancelled with the pane.
    @State private var opener = SessionDecisionDiscussOpener()

    var body: some View {
        let engine = center.engine(for: decision.id)
        let shown = AskExplainPane.shown(hasEngine: engine != nil, error: center.errors[decision.id])
        Self.layout(shown, decision: decision, actions: actions, onRetry: retryIfItCanHelp, onBack: onBack) {
            if let engine { chat(engine) }
        }
        .task(id: decision.id) { await center.open(decision.id) }
        .onAppear { center.retain(decision.id) }
        .onDisappear {
            opener.cancel()
            center.close(decision.id)
        }
    }

    /// One state of the pane under the strip and the card, which are drawn
    /// once above it.
    static func layout(
        _ shown: AskExplainPane.Shown,
        decision: SessionDecision,
        actions: SessionDecisionActions,
        onRetry: (() -> Void)?,
        onBack: @escaping () -> Void,
        @ViewBuilder chat: () -> some View
    ) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            SessionDecisionDiscussStrip(decisionID: decision.id, onBack: onBack)
            SessionDecisionRow(decision: decision, showSession: false, showTarget: true, actions: actions,
                               compact: true)
                .padding(.horizontal, Spacing.medium)
            switch shown {
            case .chat:
                chat()
            case let .failure(error):
                AskExplainErrorRow(text: AskExplainErrorRow.openFailure(error), onRetry: onRetry)
                    .padding(.vertical, Spacing.large)
                Spacer(minLength: 0)
            case .finding:
                ProgressView()
                    .controlSize(.small)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
    }

    @ViewBuilder
    private func chat(_ engine: EmbeddedChatEngine) -> some View {
        let view = SessionDecisionDiscussChatView(engine: engine, error: center.errors[decision.id],
                                                  onRetry: retryIfItCanHelp, onBack: onBack)
        if let chats = center.chats {
            view.embeddedChatVisibility(engine.spec.key, in: chats)
        } else {
            view
        }
    }

    /// Retry, unless the decision is gone: the line then stays, Back leaves it.
    private var retryIfItCanHelp: (() -> Void)? {
        guard center.offersRetry(decision.id) else { return nil }
        let (center, id, opener) = (center, decision.id, opener)
        return { opener.open(id, in: center) }
    }
}

/// **‹ Back to decisions**, and on the right which decision: "Decision #42".
private struct SessionDecisionDiscussStrip: View {
    let decisionID: Int64
    let onBack: () -> Void

    var body: some View {
        HStack(spacing: Spacing.compact) {
            Button(action: onBack) {
                Label(SessionDecisionDiscussCopy.back, systemImage: "chevron.left").font(.caption)
            }
            .buttonStyle(.kitQuiet)
            .fixedSize()
            Spacer(minLength: Spacing.compact)
            Text(SessionDecisionDiscussCopy.label(decisionID: decisionID))
                .font(.caption)
                .foregroundStyle(.secondary)
                .monospacedDigit()
                .lineLimit(1)
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// The feed (kept at its latest row) and the compact composer. Esc in the
/// composer goes back while it is empty and never stops the turn; a hidden
/// first turn that never started shows its failure once, with Retry
/// (`AskExplainChatView`'s rules).
struct SessionDecisionDiscussChatView: View {
    let engine: EmbeddedChatEngine
    var error: String?
    var onRetry: (() -> Void)?
    let onBack: () -> Void

    var body: some View {
        VStack(spacing: 0) {
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    EmbeddedChatRows(engine: engine)
                        .padding(.horizontal, Spacing.medium)
                    if let line = AskExplainChatView.failureLine(openError: error, engine: engine) {
                        AskExplainErrorRow(text: line, onRetry: onRetry)
                    }
                }
                .padding(.vertical, Spacing.regular)
                .frame(maxWidth: .infinity, alignment: .leading)
                .bottomAlignedInScroll()
            }
            .bottomAnchoredScroll()
            .frame(maxHeight: .infinity)
            composer
        }
    }

    var composer: EmbeddedChatComposer {
        EmbeddedChatComposer(engine: engine, placeholder: SessionDecisionDiscussCopy.placeholder, density: .compact,
                             onEscape: AskExplainChatView.composerEscape(engine: engine, onBack: onBack),
                             autoFocus: true, hidesError: AskExplainChatView.composerHidesError(engine))
    }
}
