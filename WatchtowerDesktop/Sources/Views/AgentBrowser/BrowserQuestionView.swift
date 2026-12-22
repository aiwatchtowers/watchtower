import DesignKit
import SwiftUI

/// The owner's question before a script of the agent's runs (spec §6), under the
/// row of the wheel: the script as it is, what a script can do, Run once and Do not
/// run. Run once waits while the owner has the wheel; the time to answer goes on.
struct BrowserQuestionView: View {
    let model: BrowserPanelModel
    let question: BrowserQuestion

    /// The tallest the script gets before it scrolls.
    private static let scriptHeight: CGFloat = 120

    /// The script's own height, measured, so a short one takes no more room.
    @State private var scriptTextHeight: CGFloat = 0

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text("Let the agent run this script on \(question.host)?")
                .font(.callout.weight(.semibold))
                .fixedSize(horizontal: false, vertical: true)
            // A short script as tall as it is; a long one scrolls.
            ScrollView {
                script.onGeometryChange(for: CGFloat.self) { $0.size.height } action: { height in
                    scriptTextHeight = height
                }
            }
            .frame(height: min(scriptTextHeight, Self.scriptHeight))
            .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: Radius.control, style: .continuous)
                    .strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline)
            )
            Text("A script can send what is on this page to any site.")
                .font(.caption)
                .foregroundStyle(.secondary)
            HStack(spacing: Spacing.regular) {
                Button("Run once", action: model.runOnce)
                    .buttonStyle(.kitPrimary)
                    .disabled(!model.canRunOnce)
                Button("Do not run", action: model.doNotRun)
                    .buttonStyle(.kitSecondary)
            }
            .controlSize(.small)
            if !model.canRunOnce {
                Text("Give the browser back to run this script")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .padding(Spacing.cozy)
    }

    private var script: some View {
        Text(Self.visible(question.script))
            .font(.system(.caption, design: .monospaced))
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Spacing.regular)
    }

    /// The script with every character that hides itself or turns the text around
    /// shown by its number, `\u{202E}`; newlines and tabs stay.
    static func visible(_ script: String) -> String {
        var shown = ""
        shown.unicodeScalars.reserveCapacity(script.unicodeScalars.count)
        for scalar in script.unicodeScalars {
            if scalar == "\n" || scalar == "\t" || !isHidden(scalar) {
                shown.unicodeScalars.append(scalar)
            } else {
                let hex = String(scalar.value, radix: 16, uppercase: true)
                shown += "\\u{" + String(repeating: "0", count: max(0, 4 - hex.count)) + hex + "}"
            }
        }
        return shown
    }

    private static func isHidden(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .control, .format, .lineSeparator, .paragraphSeparator, .privateUse, .surrogate, .unassigned: true
        default: false
        }
    }
}
