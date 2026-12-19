import DesignKit
import SwiftUI
import WatchtowerCore

/// "browser" on a session's strip and in the chat's toolbar, while its browser has a
/// page or a sign-in waits for the owner: the way to the panel (spec §13).
struct BrowserChip: View {
    let model: BrowserPanelModel
    /// The owner's click; the panel of a session also has a terminal to think of.
    var open: (() -> Void)?

    var body: some View {
        if let text = Self.text(for: model) {
            Button(action: open ?? model.open) {
                Chip(text: text, color: model.status == .agent ? .accentColor : Tone.warning)
            }
            .buttonStyle(.plain)
            .fixedSize()
            .help(model.isOpen ? "Show the browser panel" : "Open the browser panel")
        }
    }

    /// Nil while there is nothing to open.
    static func text(for model: BrowserPanelModel) -> String? {
        guard let status = model.status else { return nil }
        var name = "🌐 browser"
        var host = model.address.map(BrowserPanelModel.host(of:))
        if case let .signin(asked) = status {
            name = "🌐 sign-in"
            host = host ?? asked
        } else if !model.hasPage {
            return nil
        }
        if case .signinPrompt = model.state { name = "🌐 sign-in" }
        if model.isOpen { return status == .owner && name == "🌐 browser" ? name + " · you" : name }
        guard let host else { return name + " — open" }
        return "\(name) · \(host) — open"
    }
}
