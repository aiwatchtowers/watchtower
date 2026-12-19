import SwiftUI

/// The bar over a helper's feed: **‹ back title**, the helper's title and its
/// status. Workchat's own bar keeps its `Workchat › type › …` path (a nested
/// run needs every level); the chat draws this one.
struct AgentFeedHeader: View {
    let backTitle: String
    let title: String
    let status: String
    let onBack: () -> Void

    var body: some View {
        HStack(spacing: Spacing.compact) {
            Button(action: onBack) {
                Text("‹ \(backTitle)").lineLimit(1).truncationMode(.tail).foregroundStyle(Color.accentColor)
            }
            .buttonStyle(.kitQuiet)
            .help("Back to \(backTitle)")
            .accessibilityLabel("Back to \(backTitle)")
            Text(title).fontWeight(.semibold).lineLimit(1).truncationMode(.tail)
            Spacer(minLength: Spacing.small)
            if !status.isEmpty {
                Text(status).font(.caption.monospacedDigit()).foregroundStyle(.secondary).fixedSize()
            }
        }
        .font(.callout)
        .padding(.horizontal, Spacing.cozy)
        .padding(.vertical, Spacing.compact)
    }
}

/// The read-only line where the composer would be, under a helper's feed.
struct AgentFeedFooter: View {
    let text: String

    var body: some View {
        Text(text)
            .font(.callout)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity)
            .padding(Spacing.cozy)
    }
}
