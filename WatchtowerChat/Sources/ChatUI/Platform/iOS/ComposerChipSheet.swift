#if os(iOS)
import SwiftUI
import UIKit
import WatchtowerChatText
import WatchtowerDesign

/// The sheet a tap on a composer chip opens on the phone (#2833 §4.7, D2; mockup `Phone.dc.html`): the chip's text
/// in a scrolling monospace preview, then its actions. Expand to text is the one prominent action; a link adds Open
/// (through the environment's `openURL`, the handler links in messages use: the composer never opens a URL itself);
/// over the limit, when the surface takes files, Attach as file (D13).
struct ComposerChipSheet: View {
    let number: Int
    let chip: ComposerChip
    /// The chip is the over-limit one and the surface takes files.
    let canAttach: Bool
    let perform: (Action) -> Void

    @Environment(\.chatUIStyle) private var style
    @Environment(\.openURL) private var openURL
    @Environment(\.dismiss) private var dismiss

    enum Action: Equatable {
        case open, expand, copy, remove, attach
    }

    /// The sheet's buttons, in order: Open (a link), Expand to text, Copy, Remove, Attach as file (`canAttach`).
    static func actions(for chip: ComposerChip, canAttach: Bool) -> [Action] {
        var actions: [Action] = []
        if case .link = chip { actions.append(.open) }
        actions += [.expand, .copy, .remove]
        if canAttach { actions.append(.attach) }
        return actions
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.cozy) {
            HStack(alignment: .firstTextBaseline) {
                Text(title).font(.subheadline.bold())
                Spacer()
                Text(detail).font(.subheadline).foregroundStyle(.secondary)
            }
            ScrollView {
                Text(chip.payload)
                    .font(.system(.caption, design: .monospaced))
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .textSelection(.enabled)
                    .padding(Spacing.cozy)
            }
            .background(Color(uiColor: .secondarySystemBackground), in: RoundedRectangle(cornerRadius: Radius.row))
            let actions = Self.actions(for: chip, canAttach: canAttach)
            HStack(spacing: Spacing.cozy) {
                ForEach(actions.filter { $0 != .attach }, id: \.self) { button($0) }
            }
            if actions.contains(.attach) { button(.attach) }
        }
        .padding(.horizontal, Spacing.large)
        .padding(.top, Spacing.page)
        .padding(.bottom, Spacing.medium)
        .presentationDetents([.medium])
        .presentationDragIndicator(.visible)
    }

    private var title: String {
        switch chip {
        case .text: "Pasted text #\(number)"
        case .link: "Link #\(number)"
        }
    }

    private var detail: String {
        switch chip {
        case .text(let text):
            let lines = PasteTokens.lineCount(text)
            return lines == 1 ? "1 line" : "\(lines) lines"
        case .link(let url):
            return URL(string: url)?.host() ?? ""
        }
    }

    /// Expand to text is the prominent one, Remove is tinted red, the rest are plain (the app's kit look).
    @ViewBuilder
    private func button(_ action: Action) -> some View {
        let title = Self.label(action)
        if action == .expand {
            style.primaryButton(title) { run(action) }.frame(maxWidth: .infinity)
        } else {
            style.secondaryButton(title) { run(action) }
                .frame(maxWidth: .infinity)
                .tint(action == .remove ? .red : nil)
        }
    }

    static func label(_ action: Action) -> String {
        switch action {
        case .open: "Open"
        case .expand: "Expand to text"
        case .copy: "Copy"
        case .remove: "Remove"
        case .attach: "Attach as file"
        }
    }

    private func run(_ action: Action) {
        switch action {
        case .open:
            if let url = URL(string: chip.payload) { openURL(url) }
        case .copy:
            UIPasteboard.general.string = chip.payload
        case .expand, .remove, .attach:
            perform(action)
        }
        dismiss()
    }
}
#endif
