import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The day card's short brief (quiet start Task 18, mockup short-brief §1–§5):
/// at most three lines, each a title, its reason and one button, or the
/// sentence of a day without lines. Go decides them; the words are
/// `ShortBriefText`'s. With neither, nothing is drawn.
struct InboxShortBriefView: View {
    let short: ShortBrief
    /// A meeting's hour is told in it.
    let timeZone: TimeZone
    let onOpen: (BriefLine) -> Void

    var body: some View {
        if !short.lines.isEmpty {
            VStack(alignment: .leading, spacing: Spacing.page) {
                ForEach(Array(short.lines.enumerated()), id: \.offset) { _, line in
                    row(line)
                }
            }
        }
        if let sentence = ShortBriefText.sentence(short) {
            Text(sentence)
                .font(.body)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("inbox.briefSentence")
        }
    }

    private func row(_ line: BriefLine) -> some View {
        HStack(alignment: .top, spacing: Spacing.large) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(line.title)
                    .font(.body.weight(.semibold))
                    .fixedSize(horizontal: false, vertical: true)
                Text(ShortBriefText.reason(line, timeZone: timeZone))
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .textSelection(.enabled)
            .frame(maxWidth: .infinity, alignment: .leading)
            if let button = ShortBriefText.button(line) {
                Button(button) { onOpen(line) }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .accessibilityLabel("\(button): \(line.title)")
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inbox.briefLine")
    }
}

/// "What else happened ›": opens and closes the full brief under the lines.
struct InboxBriefRestButton: View {
    @Binding var isOpen: Bool

    var body: some View {
        Button {
            isOpen.toggle()
        } label: {
            HStack(spacing: Spacing.compact) {
                Text(ShortBriefText.whatElse)
                Image(systemName: isOpen ? "chevron.down" : "chevron.right")
                    .font(.system(size: IconSize.chevron, weight: .semibold))
                    .accessibilityHidden(true)
            }
        }
        .buttonStyle(KitQuietButtonStyle(label: .secondary))
        .controlSize(.small)
        // The words stand at the lines' edge; the button's hover fill reaches past it.
        .padding(.leading, -Spacing.regular)
        .accessibilityValue(isOpen ? "Expanded" : "Collapsed")
        .accessibilityIdentifier("inbox.briefRest")
    }
}
