import SwiftUI
import WatchtowerCore

/// The header over one external agent's proposals in Needs approval:
/// "Targets · <client> · N changes", the last Approve all's "N applied, M
/// failed", and **Approve all (N)** as the secondary action while two or
/// more wait — each card keeps its own Approve as its prominent one.
struct InboxApprovalGroupHeaderView: View {
    let header: InboxApprovalGroupHeader
    /// The group's Approve all is under way.
    let isApproving: Bool
    let onApproveAll: () -> Void

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Text(header.title)
                .font(.subheadline.weight(.semibold))
                .lineLimit(1)
                .truncationMode(.middle)
            Spacer(minLength: Spacing.regular)
            if isApproving {
                ProgressView().controlSize(.small)
            } else if let line = header.outcomeLine {
                Text(line)
                    .font(.caption)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
            }
            if header.showsApproveAll {
                Button(header.approveAllLabel, action: onApproveAll)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .disabled(isApproving)
                    .help("Approves and applies these changes in the order the agent proposed them")
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("inbox.approvalGroupHeader")
    }
}
