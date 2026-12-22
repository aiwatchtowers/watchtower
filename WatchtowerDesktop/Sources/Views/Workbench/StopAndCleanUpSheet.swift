import SwiftUI
import WatchtowerCore

/// The confirmation behind **Stop and Clean Up…** (spec
/// 2026-12-22-stop-and-clean-up-design, "The app"): what runs in the
/// session's worktrees, which of it is stopped and why the rest is not. Its
/// copy is `SessionStopPresentation`'s. The destructive button has no
/// Return shortcut and is off when nothing may be stopped.
struct StopAndCleanUpSheet: View {
    let vm: WorkbenchesViewModel
    let confirmation: StopConfirmation
    /// The day count of "finished N days ago" runs up to here.
    var now = Date()

    private typealias Copy = SessionStopPresentation

    /// More rows than this scroll in a list of `scrollHeight`.
    static let visibleRows = 6
    static let scrollHeight: CGFloat = 372

    private var count: Int { confirmation.stopKeys.count }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text(Copy.title(count: count, session: confirmation.title))
                .font(.headline)
                .fixedSize(horizontal: false, vertical: true)
            Text(Copy.message(count: count))
                .fixedSize(horizontal: false, vertical: true)
            if confirmation.processes.count > Self.visibleRows {
                ScrollView { rows }
                    .frame(height: Self.scrollHeight)
            } else {
                rows
            }
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Cancel", role: .cancel) { vm.cancelStop() }
                    .buttonStyle(.kitSecondary)
                    .keyboardShortcut(.cancelAction)
                Button(Copy.confirm, role: .destructive) { vm.confirmStop(confirmation) }
                    .buttonStyle(.kitDestructive)
                    .disabled(confirmation.stopKeys.isEmpty)
            }
        }
        .padding(Spacing.page)
        .frame(width: 440)
    }

    private var rows: some View {
        VStack(spacing: Spacing.compact) {
            ForEach(confirmation.processes) { row($0) }
        }
    }

    private func row(_ holder: SessionHolder) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: 0) {
                Text(holder.name).fontWeight(.medium)
                // A refused row says why in place of whose it is.
                if let refusal = Copy.refusal(holder) {
                    line(refusal, warning: true)
                } else {
                    line(Copy.owner(holder, now: now), warning: holder.leftover)
                }
                if let programs = Copy.programs(holder) { line(programs) }
                if let stays = Copy.stays(holder) { line(stays, warning: true) }
                line(Copy.folder(holder))
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            Text(verbatim: "pid \(holder.pid)")
                .font(.caption)
                .foregroundStyle(.secondary)
                .monospacedDigit()
        }
        .padding(.horizontal, Spacing.cozy)
        .padding(.vertical, Spacing.regular)
        .card()
        .accessibilityElement(children: .combine)
    }

    private func line(_ text: String, warning: Bool = false) -> some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(warning ? Tone.warning : Color.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }
}
