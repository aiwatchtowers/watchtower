import ChatWire
import SwiftUI
import WatchtowerDesign

/// One routing line over the field where the model is picked in the chat's title (`ChatUIStyle.routingInTitle`).
enum ChatRoutingLine: Hashable {
    /// The last reply came from another provider than the chat asks for.
    case actual(String)
    /// What the provider lacks.
    case missing(String)
    /// The chat's commands and file edits are not available with this provider.
    case builtinsUnavailable(String)
    /// The fallback card, with the claude.ai-tools notice when there is one.
    case fallback
    /// The routing status could not be read.
    case statusError(String)
    /// The last **Use preferred** did not apply.
    case notice(String)
}

/// The lines, drawn with the accessory's own style calls. The composer puts it in its stack only when there is a line,
/// so with none it takes no height and no gap.
struct ChatRoutingLines: View {
    let model: ChatRoutingModel
    let lines: [ChatRoutingLine]
    @Environment(\.chatUIStyle) private var style

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(lines, id: \.self) { line in
                switch line {
                case let .actual(text), let .missing(text), let .builtinsUnavailable(text): style.routingCaption(text, warning: false)
                case let .statusError(text), let .notice(text): style.routingCaption(text, warning: true)
                case .fallback:
                    if let presentation = model.presentation, let preview = presentation.preview {
                        ChatRoutingAccessory.fallbackCard(preview, notice: presentation.nativeToolsNotice, model: model, style: style,
                                                          enabled: !model.isBusy && model.isReachable)
                    }
                }
            }
        }
        .padding(.horizontal, ComposerMetrics.routingInset)
    }
}

extension View {
    /// Refreshes the routing status on a chat change, at a turn's end and on app activation.
    func routingRefresh(_ model: ChatRoutingModel, isBusy: Bool) -> some View {
        task(id: model.composer.conversation.conversationID) { await model.conversationChanged() }
            .onChange(of: isBusy) { _, busy in
                if !busy { Task { await model.turnEnded() } }
            }
            .onAppActivation { Task { await model.activated() } }
    }
}
