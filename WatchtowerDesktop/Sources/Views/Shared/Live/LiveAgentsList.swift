import SwiftUI
import WatchtowerCore

/// The 👥 list's popover body: WORKING rows (or a note), then the collapsible
/// Done section. It draws no popover surface: `LiveWorkLine` (which owns the
/// `.popover`) and the design shots apply `.popoverSurface()`.
struct LiveAgentsList: View {
    let list: WorkchatLivePresentation.AgentsList
    var agentsMore = 0
    /// The big chat's finished helpers, in place of `list.done`; non-nil also marks each row with a state dot. nil: Workchat.
    var finished: WorkchatLivePresentation.FinishedHelpers?
    let paneKey: String
    let memory: WorkchatPaneMemory
    var onRetry: () -> Void = {}
    let onOpenAgent: (SessionFeedSubagent) -> Void

    private static let twoLineRow: CGFloat = ListLayout.rowMinHeight + Spacing.large

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(WorkchatLivePresentation.listTitle).font(.caption.weight(.semibold)).foregroundStyle(.secondary)
            switch list.state {
            case .loading:
                HStack(spacing: Spacing.regular) {
                    ProgressView().controlSize(.small)
                    Text(WorkchatLivePresentation.listLoading).font(.caption).foregroundStyle(.secondary)
                }
                .padding(.vertical, Spacing.regular)
            case .error:
                HStack(spacing: Spacing.regular) {
                    Image(systemName: "exclamationmark.circle")
                    Text(WorkchatLivePresentation.listError)
                    Spacer(minLength: Spacing.regular)
                    Button(WorkchatLivePresentation.retryTitle, action: onRetry).buttonStyle(.kitSecondary).controlSize(.small)
                }
                .font(.caption)
                .foregroundStyle(Tone.warning)
                .padding(.vertical, Spacing.small)
            case .ready:
                workingSection
                if !doneRows.isEmpty { doneSection }
            }
        }
        .padding(Spacing.medium)
        .frame(width: PaneWidth.sideListMax, alignment: .leading)
    }

    private var doneRows: [WorkchatLivePresentation.DoneRow] { finished?.rows ?? list.done }

    private var workingSection: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(WorkchatLivePresentation.workingTitle)
                .font(.caption2.weight(.semibold))
                .tracking(Tracking.caps)
                .foregroundStyle(.tertiary)
                .padding(.horizontal, Spacing.regular)
                .padding(.top, Spacing.small)
            if let note = list.workingNote {
                HStack(spacing: Spacing.compact) {
                    if note == WorkchatLivePresentation.unknownAgents {
                        Image(systemName: "questionmark.circle").frame(width: IconSize.header)
                    }
                    Text(note)
                }
                .font(.caption)
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.regular)
                .padding(.vertical, Spacing.small)
            }
            capped(count: list.working.count) {
                ForEach(list.working) { row in
                    agentRow(symbol: row.agent.action.map { WorkchatActivityPresenter.symbol(for: $0.tool) } ?? "person.2",
                             tint: finished == nil ? nil : Tone.status("blue"), dot: finished != nil, title: row.heading,
                             subtitle: row.subtitle, trailing: row.elapsed) {
                        onOpenAgent(row.agent.ref)
                    }
                    .disabled(!row.agent.canOpen)
                }
            }
            if agentsMore > 0 {
                Text(WorkchatLivePresentation.moreAgents(agentsMore))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.regular)
            }
        }
    }

    private var doneSection: some View {
        let open = memory.doneOpen(paneKey, default: list.doneOpenByDefault)
        return VStack(alignment: .leading, spacing: Spacing.tight) {
            Button {
                memory.setDoneOpen(paneKey, !open)
            } label: {
                HStack(spacing: Spacing.compact) {
                    Image(systemName: open ? "chevron.down" : "chevron.right")
                        .font(.system(size: IconSize.chevron, weight: .semibold))
                        .frame(width: IconSize.header)
                    Text(finished?.title ?? list.doneTitle)
                    Spacer(minLength: 0)
                }
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
                .kitRow(isSelected: false)
            }
            .buttonStyle(.plain)
            if open {
                capped(count: doneRows.count) {
                    ForEach(doneRows) { row in
                        agentRow(symbol: "checkmark.circle", tint: Self.tint(row.outcome), dot: row.outcome != .done, title: row.title,
                                 subtitle: row.subtitle, failed: row.outcome == .failed, trailing: row.time) {
                            onOpenAgent(row.ref)
                        }
                    }
                }
            }
        }
    }

    private static func tint(_ outcome: WorkchatLivePresentation.DoneRow.Outcome) -> Color {
        switch outcome {
        case .done: Tone.success
        case .failed: Tone.error
        case .stopped: .secondary
        }
    }

    /// At most `maxDoneRows` rows tall; the rest scroll.
    @ViewBuilder
    private func capped(count: Int, @ViewBuilder rows: () -> some View) -> some View {
        if count > WorkchatLivePresentation.maxDoneRows {
            let shown = CGFloat(WorkchatLivePresentation.maxDoneRows)
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.tight) { rows() }
            }
            .frame(height: shown * Self.twoLineRow + (shown - 1) * Spacing.tight)
        } else {
            VStack(alignment: .leading, spacing: Spacing.tight) { rows() }
        }
    }

    private func agentRow(
        symbol: String,
        tint: Color?,
        dot: Bool = false,
        title: String,
        subtitle: String,
        failed: Bool = false,
        trailing: String?,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            HStack(alignment: .center, spacing: Spacing.regular) {
                Group {
                    if dot {
                        Circle().fill(tint ?? .secondary).frame(width: IconSize.stateDot, height: IconSize.stateDot)
                    } else {
                        Image(systemName: symbol).font(.caption).foregroundStyle(tint ?? .secondary)
                    }
                }
                .frame(width: IconSize.header)
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(title).font(.callout).foregroundStyle(.primary).lineLimit(1)
                    if !subtitle.isEmpty {
                        Text(subtitle)
                            .font(.caption)
                            .foregroundStyle(failed ? Tone.error : .secondary)
                            .lineLimit(1)
                            .truncationMode(.tail)
                            .help(subtitle)
                    }
                }
                Spacer(minLength: Spacing.small)
                if let trailing { Text(trailing).font(.caption.monospacedDigit()).foregroundStyle(.secondary) }
                Image(systemName: "chevron.right").font(.caption2).foregroundStyle(.tertiary)
            }
            .kitRow(isSelected: false)
        }
        // A full-width list row: the quiet style would fix its intrinsic size.
        .buttonStyle(.plain)
    }
}
