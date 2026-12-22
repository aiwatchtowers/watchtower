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
                Button("Run once") { model.runOnce(question) }
                    .buttonStyle(.kitPrimary)
                    .disabled(!model.canRunOnce)
                Button("Do not run") { model.doNotRun(question) }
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
    /// shown by its number, `\u{202E}`; newlines and tabs stay, a Windows line end is a
    /// newline. Backslashes stay as written, but for a run of them right before `u{` or
    /// before a number: that run is doubled, so no text of the script passes for a
    /// number. An odd count of backslashes before `u{` is then always a number.
    static func visible(_ script: String) -> String {
        let scalars = Array(script.unicodeScalars)
        /// Whether the scalar at `index` is shown by its number.
        func isNumbered(_ index: Int) -> Bool {
            let scalar = scalars[index]
            if scalar == "\r" { return !(index + 1 < scalars.count && scalars[index + 1] == "\n") }
            return scalar != "\n" && scalar != "\t" && isHidden(scalar)
        }
        var shown = ""
        shown.unicodeScalars.reserveCapacity(scalars.count)
        var index = 0
        while index < scalars.count {
            let scalar = scalars[index]
            if scalar == "\\" {
                var end = index
                while end < scalars.count, scalars[end] == "\\" { end += 1 }
                let looksLikeANumber = end < scalars.count
                    && (isNumbered(end) || (scalars[end] == "u" && end + 1 < scalars.count && scalars[end + 1] == "{"))
                shown += String(repeating: "\\", count: (end - index) * (looksLikeANumber ? 2 : 1))
                index = end
                continue
            }
            if !isNumbered(index) {
                // A `\r` before `\n` goes: the `\n` makes the line end.
                if scalar != "\r" { shown.unicodeScalars.append(scalar) }
            } else {
                let hex = String(scalar.value, radix: 16, uppercase: true)
                shown += "\\u{" + String(repeating: "0", count: max(0, 4 - hex.count)) + hex + "}"
            }
            index += 1
        }
        return shown
    }

    private static func isHidden(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .control, .format, .lineSeparator, .paragraphSeparator, .privateUse, .surrogate, .unassigned: return true
        default: break
        }
        switch scalar.value {
        // Blank letters: Hangul fillers and the braille blank.
        case 0x115F, 0x1160, 0x3164, 0xFFA0, 0x2800: return true
        // The combining grapheme joiner, variation selectors and tags.
        case 0x034F, 0xFE00...0xFE0F, 0xE0100...0xE01EF, 0xE0000...0xE007F: return true
        default: return false
        }
    }
}
