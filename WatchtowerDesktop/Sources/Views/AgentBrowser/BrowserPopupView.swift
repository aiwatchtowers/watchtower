import DesignKit
import SwiftUI
import WebKit

/// A sign-in window over the page (spec §5): the page dimmed under it, its own
/// address line and Close. The agent never sees it; only the owner's click opened it.
struct BrowserPopupView: View {
    let model: BrowserPanelModel
    let popup: BrowserPopup

    /// How dark the page under the window gets.
    private static let dimming = 0.25

    var body: some View {
        ZStack {
            Rectangle()
                .fill(.black)
                .opacity(Self.dimming)
                .accessibilityHidden(true)
            VStack(spacing: 0) {
                HStack(spacing: Spacing.regular) {
                    Text(popup.host ?? "Sign-in window")
                        .font(.callout.weight(.semibold))
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, Spacing.regular)
                        .padding(.vertical, Spacing.small)
                        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.control, style: .continuous))
                        .help(popup.shown?.absoluteString ?? "")
                        .accessibilityLabel("Sign-in window address")
                        .accessibilityValue(popup.shown?.absoluteString ?? "")
                    Button("Close", action: model.closePopup)
                        .buttonStyle(.kitSecondary)
                        .controlSize(.small)
                        .help("Close the sign-in window; the page under it stays")
                }
                .padding(.horizontal, Spacing.cozy)
                .padding(.vertical, Spacing.regular)
                Divider()
                BrowserPopupPage(view: popup.view)
            }
            .background(Surface.detail)
            .clipShape(RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: Radius.container, style: .continuous)
                    .strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline)
            )
            .padding(.horizontal, Spacing.wide)
            .padding(.vertical, Spacing.medium)
        }
    }
}

/// The popup's own web view, in this panel only: commands never use it.
private struct BrowserPopupPage: NSViewRepresentable {
    let view: WKWebView

    func makeNSView(context: Context) -> BrowserPopupContainer { BrowserPopupContainer() }

    func updateNSView(_ container: BrowserPopupContainer, context: Context) { container.show(view) }

    static func dismantleNSView(_ container: BrowserPopupContainer, coordinator: ()) { container.letGo() }
}

final class BrowserPopupContainer: NSView {
    private weak var view: WKWebView?

    func show(_ view: WKWebView) {
        guard self.view !== view else { return }
        letGo()
        self.view = view
        view.translatesAutoresizingMaskIntoConstraints = true
        view.autoresizingMask = [.width, .height]
        view.frame = bounds
        addSubview(view)
    }

    /// The panel goes. Not when the popup's view is elsewhere by now, or closed.
    func letGo() {
        guard let view, view.superview === self else { return }
        view.removeFromSuperview()
        self.view = nil
    }
}
