import SwiftUI
import WatchtowerKit

/// The usage line on the Inbox root, under the background-AI line (iPhone usage mockup, Inbox): "◔ Claude 5h 42% ·
/// week 61% · today $3.20 ›" in the Kit's tone, a link to the Usage screen. Nothing without a record or under the
/// organization's policy (`UsagePresentation.inboxLine` nil).
struct UsageInboxLine: View {
    @Environment(AppEnvironment.self) private var env

    var body: some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            if let line = UsagePresentation.inboxLine(env.usageReplica.snapshot, env.usageContext(now: context.date)) {
                RouteLink(UsageRoute()) {
                    HStack(spacing: Spacing.small) {
                        Text(line.text)
                            .font(TypeScale.meta)
                            .foregroundStyle(PhoneTone.usage(line.tone).color)
                            .lineLimit(2)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        Image(systemName: "chevron.right")
                            .font(.footnote)
                            .foregroundStyle(.tertiary)
                            .accessibilityHidden(true)
                    }
                    .padding(.vertical, Spacing.small)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .openedRow(UsageRoute(), in: .inbox)
                .accessibilityIdentifier("usage.inboxLine")
            }
        }
    }
}
