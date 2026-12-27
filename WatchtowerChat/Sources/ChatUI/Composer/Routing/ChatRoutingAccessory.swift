import ChatWire
import SwiftUI
import WatchtowerDesign

/// The routing accessory of the main chat's composer on the Mac and the phone (#1822 T17): the provider that answers,
/// what it lacks, the fallback card with **Use preferred**, the claude.ai-tools notice, the routing error, and the
/// pill (off while a turn runs). It refreshes the routing status on a chat change, at a turn's end and on app
/// activation.
public struct ChatRoutingAccessory: View {
    let model: ChatRoutingModel
    let isBusy: Bool
    let reachable: Bool
    @Environment(\.chatUIStyle) private var style

    public init(model: ChatRoutingModel, isBusy: Bool, reachable: Bool) {
        self.model = model
        self.isBusy = isBusy
        self.reachable = reachable
    }

    public var body: some View {
        if model.showsPill {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                if let presentation = model.presentation {
                    lines(presentation).padding(.horizontal, ComposerMetrics.routingInset)
                }
                ChatRoutingPill(label: model.label, menu: model.menu, enabled: !isBusy) { model.pick($0) }
                    .padding(.horizontal, ComposerMetrics.routingInset)
                    .padding(.bottom, ComposerMetrics.routingBottom)
            }
            .routingRefresh(model, isBusy: isBusy)
        }
    }

    private func lines(_ presentation: ChatRoutingPresentation) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let actual = presentation.actual { style.routingCaption(actual, warning: false) }
            // U3: what the provider lacks (images among them, U1).
            if let missing = presentation.missingCapabilities { style.routingCaption(missing, warning: false) }
            if let line = presentation.builtinsUnavailableLine { style.routingCaption(line, warning: false) }
            if let preview = presentation.preview {
                Self.fallbackCard(preview, notice: presentation.nativeToolsNotice, model: model, style: style,
                                  enabled: !isBusy && reachable)
            }
            if let error = model.catalog?.statusError { style.routingCaption(error, warning: true) }
            if let notice = model.notice { style.routingCaption(notice, warning: true) }
        }
    }

    /// The fallback card under its claude.ai-tools notice, with **Use preferred** once the preferred provider is back.
    static func fallbackCard(
        _ preview: ProviderFallbackPreview, notice: String?, model: ChatRoutingModel, style: any ChatUIStyle, enabled: Bool
    ) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let notice { style.routingCaption(notice, warning: true) }
            style.routingStatusCard(preview.copy, actionEnabled: enabled,
                                    onAction: preview.state == .recovered ? { Task { await model.usePreferred() } } : nil)
        }
    }
}
