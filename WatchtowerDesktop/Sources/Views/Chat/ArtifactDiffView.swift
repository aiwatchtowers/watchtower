import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// "Show changes": a version against the one before it, the removed lines before the added ones. A sign and a spoken word
/// tell them apart, not the colour alone. It only reads (CHAT-05).
struct ArtifactDiffView: View {
    /// Nil while it is being computed.
    let changes: ArtifactChanges?

    /// A column gives way to wrapping from here on.
    private static let widestColumn = 40
    @ScaledMetric(relativeTo: .callout) private var characterWidth =
        NSFont.monospacedSystemFont(ofSize: NSFont.preferredFont(forTextStyle: .callout).pointSize, weight: .semibold)
        .maximumAdvancement.width

    var body: some View {
        if let changes {
            VStack(spacing: 0) {
                Text(ArtifactDiffPresentation.summary(changes))
                    .monospacedDigit()
                    .modifier(PanelBannerStyle())
                    .accessibilityIdentifier("chat.artifactPanel.changesSummary")
                switch changes.body {
                case .lines(let lines): linesView(lines)
                case let .rows(rows, widths): tableView(rows, widths: widths.map { min($0, Self.widestColumn) })
                }
            }
        } else {
            ProgressView("Comparing…")
                .controlSize(.small)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private func linesView(_ lines: [ArtifactDiff.Line]) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: 0) {
                ForEach(lines.indices, id: \.self) { index in
                    line(lines[index])
                }
            }
            .padding(.vertical, Spacing.compact)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    /// An empty text has no height of its own; a space has a line's.
    private static func filled(_ text: String) -> String { text.isEmpty ? " " : text }

    func line(_ line: ArtifactDiff.Line) -> some View {
        row(line.kind, spoken: line.text) {
            Text(line.text.isEmpty ? AttributedString(Self.filled("")) : Self.marked(line))
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func tableView(_ rows: [ArtifactDiff.Row], widths: [Int]) -> some View {
        GeometryReader { space in
            ScrollView([.horizontal, .vertical]) {
                LazyVStack(alignment: .leading, spacing: 0) {
                    ForEach(rows.indices, id: \.self) { index in
                        tableRow(rows[index], widths: widths, room: space.size.width)
                    }
                }
                .padding(.vertical, Spacing.compact)
                .frame(minWidth: space.size.width, minHeight: space.size.height, alignment: .topLeading)
            }
        }
    }

    /// At least as wide as the panel, so that its tint goes to the edge.
    func tableRow(_ item: ArtifactDiff.Row, widths: [Int], room: CGFloat) -> some View {
        row(item.kind, spoken: item.cells.map(\.text).joined(separator: ", "), minWidth: room) {
            HStack(alignment: .firstTextBaseline, spacing: 0) {
                ForEach(widths.indices, id: \.self) { column in
                    cell(column < item.cells.count ? item.cells[column] : nil, of: item.kind, width: widths[column])
                }
            }
        }
    }

    private func cell(_ cell: ArtifactDiff.Row.Cell?, of kind: ArtifactDiff.Line.Kind, width: Int) -> some View {
        Text(Self.filled(cell?.text ?? ""))
            .fontWeight(cell?.isChanged == true ? .semibold : nil)
            .fixedSize(horizontal: false, vertical: true)
            .frame(width: CGFloat(max(width, 1)) * characterWidth, alignment: .leading)
            .padding(.horizontal, Spacing.compact)
            .background(cell?.isChanged == true ? Self.tone(kind).opacity(ChipTint.strokeOpacity) : .clear)
    }

    /// One line: its sign, its text and the tint of its kind.
    private func row(
        _ kind: ArtifactDiff.Line.Kind, spoken: String, minWidth: CGFloat? = nil, @ViewBuilder _ text: () -> some View
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Text(ArtifactDiffPresentation.sign(kind)).foregroundStyle(.secondary).accessibilityHidden(true)
            text().textSelection(.enabled)
        }
        .font(.callout.monospaced())
        .padding(.horizontal, Spacing.cozy)
        .padding(.vertical, Spacing.tight)
        .frame(minWidth: minWidth, alignment: .leading)
        .background(kind == .same ? .clear : Self.tone(kind).opacity(ChipTint.fillOpacity))
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(ArtifactDiffPresentation.spoken(kind, spoken))
    }

    private static func tone(_ kind: ArtifactDiff.Line.Kind) -> Color {
        kind == .added ? Tone.success : Tone.error
    }

    /// The line with its changed words standing out.
    private static func marked(_ line: ArtifactDiff.Line) -> AttributedString {
        ArtifactDiffPresentation.runs(line).reduce(into: AttributedString()) { text, run in
            var part = AttributedString(run.text)
            if run.isChanged {
                part.backgroundColor = tone(line.kind).opacity(ChipTint.strokeOpacity)
                part.inlinePresentationIntent = .stronglyEmphasized
            }
            text += part
        }
    }
}
