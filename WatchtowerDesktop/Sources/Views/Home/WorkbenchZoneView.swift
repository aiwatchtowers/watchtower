import SwiftUI
import WatchtowerCore

/// Home's Workbench block, as tall as its content (Home switches spec §3):
/// the header's counts, the sessions ready to check (at most 3) with Check,
/// one line per workbench (at most 5) that opens its Waiting for You stack,
/// then the coach's newest open proposal as the last row. A failed read
/// says so with Retry; the live sessions still show under it.
struct WorkbenchZoneView: View {
    let summary: HomeWorkbenchSummary
    let coach: HomeCoachProposal?
    let failed: Bool
    let onLink: (HomeLink) -> Void
    /// Re-reads the asks and the coach proposal (`HomeCenter.rereadNow`).
    let onRetry: () -> Void
    /// Accept (true) / Decline (false) the proposal; the line to show, nil on success.
    let onDecideCoach: (Int64, Bool) async -> String?
    /// Open the proposal in this workbench's Analytics pane.
    let onOpenCoach: (Int64) -> Void
    /// `HomeCenter.coachNote`: shown where the row sits, with or without one.
    var coachNote: String?

    static let failedLine = "Couldn't read the workbench."
    /// Ready to check's dot, from the session state table.
    private static let readyTone = SessionStatePresentation.color(
        for: SessionSwitcherPresentation.State(kind: .readyToCheck, live: true)).color

    var body: some View {
        HomeZone(title: "Workbench", detail: summary.header.isEmpty ? nil : summary.header) {
            Button("Open ›") { onLink(.workbenches) }
        } content: {
            if failed {
                failedRow
            }
            ForEach(summary.ready, id: \.sessionID) { session in
                readyRow(session)
            }
            ForEach(summary.lines, id: \.workbenchID) { line in
                lineRow(line)
            }
            if summary.moreLines > 0 {
                Button("\(summary.moreLines) more ›") { onLink(.workbenches) }
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
                    .homeZoneInset()
            }
            if let coach {
                HomeCoachRow(coach: coach, onDecide: onDecideCoach, onOpen: onOpenCoach)
                    .id(coach.proposal.id)
                    .padding(.top, Spacing.small)
            }
            if let coachNote {
                Text(coachNote).font(.caption).foregroundStyle(Tone.warning).homeZoneInset()
            }
        }
    }

    private var failedRow: some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "exclamationmark.triangle")
                .foregroundStyle(Tone.warning)
                .accessibilityHidden(true)
            Text(Self.failedLine)
                .foregroundStyle(.secondary)
            Button("Retry", action: onRetry)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .padding(.vertical, Spacing.small)
        .homeZoneInset()
    }

    /// The session's title over "acme · ready to check", then Check.
    private func readyRow(_ session: HomeReadySession) -> some View {
        HStack(spacing: Spacing.regular) {
            HomeStatusDot(color: Self.readyTone)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(session.title)
                    .lineLimit(1)
                    .truncationMode(.tail)
                Text(session.detail)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            Spacer(minLength: Spacing.regular)
            Button("Check") { onLink(session.link) }
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .kitRow(isSelected: false)
    }

    /// The workbench's name, its activity, the age of its oldest ask.
    private func lineRow(_ line: HomeWorkbenchLine) -> some View {
        Button { onLink(line.link) } label: {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Text(line.name)
                    .fontWeight(.semibold)
                    .lineLimit(1)
                if !line.activity.isEmpty {
                    Text(line.activity)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                Spacer(minLength: Spacing.regular)
                if let oldest = line.oldest {
                    Text(oldest)
                        .font(.caption)
                        .monospacedDigit()
                        .foregroundStyle(line.oldestStale ? AnyShapeStyle(Tone.warning) : AnyShapeStyle(.tertiary))
                        .lineLimit(1)
                }
            }
            .kitRow(isSelected: false)
        }
        .buttonStyle(.plain)
    }
}

/// The coach's newest open proposal: where it goes, the title, the changed
/// lines (at most 4), and Open in Analytics / Decline / Accept through the
/// coach CLI. A change over 4 lines shows its first 4 and "…", and only
/// Open in Analytics and Decline: it is read in full in the pane first.
private struct HomeCoachRow: View {
    let coach: HomeCoachProposal
    let onDecide: (Int64, Bool) async -> String?
    let onOpen: (Int64) -> Void
    @State private var busy = false
    @State private var note: String?
    @State private var confirmDecline = false

    var body: some View {
        let proposal = coach.proposal
        let preview = CoachHomeRow.lines(proposal)
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(Self.header(proposal))
                .font(.caption)
                .foregroundStyle(.secondary)
            Text(proposal.title)
                .fontWeight(.semibold)
                .fixedSize(horizontal: false, vertical: true)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                ForEach(Array(preview.shown.enumerated()), id: \.offset) { _, line in
                    diffLine(line)
                }
                if preview.truncated {
                    Text("…").font(.callout.monospaced()).foregroundStyle(.secondary)
                }
            }
            if let note {
                Text(note).font(.caption).foregroundStyle(Tone.warning)
            }
            HStack(spacing: Spacing.small) {
                Button("Open in Analytics") { onOpen(coach.targetWorkbench) }
                    .buttonStyle(.kitQuiet)
                Spacer(minLength: Spacing.regular)
                Button("Decline") { confirmDecline = true }
                    .buttonStyle(.kitQuiet)
                    .disabled(busy)
                if !preview.truncated {
                    Button("Accept") { decide(accept: true) }
                        .buttonStyle(.kitSecondary)
                        .disabled(busy)
                }
            }
            .controlSize(.small)
        }
        .homeZoneInset()
        .confirmationDialog("Decline this proposal?", isPresented: $confirmDecline) {
            Button("Decline", role: .destructive) { decide(accept: false) }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Decline for good? It will not be proposed again.")
        }
    }

    /// "Coach suggests · Session instructions · all workbenches".
    static func header(_ proposal: CoachProposal) -> String {
        "Coach suggests · \(proposal.destinationLabel)"
    }

    @ViewBuilder private func diffLine(_ line: CoachDiffLine) -> some View {
        switch line {
        case let .added(text): diffText("+ \(text)", Tone.success)
        case let .removed(text): diffText("\u{2212} \(text)", Tone.error)
        case .kept: EmptyView()
        }
    }

    private func diffText(_ text: String, _ color: Color) -> some View {
        Text(text)
            .font(.callout.monospaced())
            .foregroundStyle(color)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func decide(accept: Bool) {
        busy = true
        note = nil
        Task {
            let line = await onDecide(coach.proposal.id, accept)
            note = line
            // The re-read replaces or removes the row; a failure keeps it usable.
            busy = false
        }
    }
}
