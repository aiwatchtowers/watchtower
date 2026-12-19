import DesignKit
import SwiftUI
import WatchtowerCore

/// "browser" on a session's strip and in the chat's toolbar, while its browser has a
/// page: the way to the panel (spec §13).
struct BrowserChip: View {
    let model: BrowserPanelModel

    var body: some View {
        if let text = Self.text(for: model) {
            Button(action: model.open) {
                Chip(text: text, color: model.status == .agent ? .accentColor : Tone.warning)
            }
            .buttonStyle(.plain)
            .fixedSize()
            .help(model.isOpen ? "Show the browser panel" : "Open the browser panel")
        }
    }

    /// Nil while there is no page: nothing to open.
    static func text(for model: BrowserPanelModel) -> String? {
        guard model.hasPage, let status = model.status else { return nil }
        var name = "🌐 browser"
        if case .signin = status { name = "🌐 sign-in" }
        if case .signinPrompt = model.state { name = "🌐 sign-in" }
        if model.isOpen { return status == .owner && name == "🌐 browser" ? name + " · you" : name }
        guard let host = model.address.map(BrowserPanelModel.host(of:)) else { return name + " — open" }
        return "\(name) · \(host) — open"
    }
}
