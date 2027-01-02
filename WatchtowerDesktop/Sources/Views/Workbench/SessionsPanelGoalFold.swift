import SwiftUI
import WatchtowerCore

/// The line under a session with Watchman that folds the goal's other sessions (mockup
/// docs/design/mockups/watchman-sub-sessions, 1a–1d): a click opens or folds them.
struct SessionsPanelGoalFold: View {
    let fold: GoalFold
    let onFold: () -> Void

    /// The line stands one step in from its umbrella, as the rows under it do.
    private var indent: CGFloat { CGFloat(fold.rows.first?.depth ?? 1) * SessionsPanelSessionRow.nestIndent }

    var body: some View {
        if let line = GoalFoldPresentation.line(count: fold.rows.count, waiting: fold.waiting) {
            Button(action: onFold) {
                HStack(spacing: Spacing.small) {
                    Image(systemName: fold.expanded ? "chevron.down" : "chevron.right")
                        .font(.caption2.weight(.semibold))
                        .frame(width: Spacing.cozy)
                    Text(GoalFoldPresentation.sessions(fold.rows.count))
                    if let waiting = GoalFoldPresentation.waiting(fold.waiting) {
                        Text(waiting).foregroundStyle(Tone.warning).layoutPriority(1)
                    }
                    Spacer(minLength: 0)
                }
                .font(.caption)
                .lineLimit(1)
                .foregroundStyle(.secondary)
                .padding(.leading, indent)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .listRowSeparator(.hidden)
            .help(fold.expanded ? "Hide the goal's other sessions" : "Show the goal's other sessions")
            .accessibilityLabel(line)
            .accessibilityValue(fold.expanded ? "Expanded" : "Collapsed")
        }
    }
}
