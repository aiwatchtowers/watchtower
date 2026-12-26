import SwiftUI
import WatchtowerCore

/// The existing caption slot: no new panel or feed entry. The 👥 list
/// appears only by an explicit click and never changes the chat's layout.
/// While no turn runs the row keeps only the 👥 button, and only when the tab
/// has finished agents to list (#2065 spec §2).
struct LiveWorkLine: View {
    let snapshot: LiveWorkSnapshot?
    let error: String?
    let loaded: Bool
    /// The session is busy (`WorkchatLivePresentation.busy`: a turn, background
    /// agents or an approval): the list then never reads a missing snapshot as
    /// "none working".
    let working: Bool
    /// A permission card stands in for the activity text; the 👥 list still
    /// reads the real snapshot.
    var activityHidden = false
    let stateAt: Date?
    /// The finished subagents of this pane, ordered (`WorkchatLivePresentation.done(from:)`).
    var done: [SessionFeedSubagent] = []
    /// The big chat's finished helpers: their rows say how each ended, and the line names the action alone, as its
    /// mock draws it. nil (Workchat): the Done rows come from `done`.
    var finished: WorkchatLivePresentation.FinishedHelpers?
    /// The pane's key in `memory` (`"session-<id>"`, `"session-<id>/<toolUseID>"`).
    let paneKey: String
    let memory: WorkchatPaneMemory
    /// The feed behind Done was read once; a later failure keeps Done.
    var feedLoaded = true
    var feedError: String?
    let onRetry: () -> Void
    /// Reads the feed again from the list's error state.
    var onRetryList: () -> Void = {}
    let onOpenAgent: (SessionFeedSubagent) -> Void
    /// An optional clock anchor also lets the registered visual fixtures
    /// compare current/last/stale at the same deterministic instant.
    var referenceDate: Date?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var agentsOpen = false
    /// The last conversation a snapshot named: the popover closes only when
    /// it changes, not when the snapshot goes away at turn end.
    @State private var lastConversation: String?

    var body: some View {
        TimelineView(.periodic(from: .now, by: 1)) { context in
            let now = referenceDate ?? context.date
            let stepsOpen = memory.stepsOpen(paneKey)
            let row = WorkchatLivePresentation.row(snapshot: snapshot, error: error, loaded: loaded, working: working,
                                                   stateAt: stateAt, now: now, done: done, activityHidden: activityHidden,
                                                   stepsOpen: stepsOpen)
            // A permission card hides the steps: the slot gets no snapshot then.
            let steps = WorkchatLivePresentation.stepsSlot(snapshot: activityHidden ? nil : snapshot, error: error,
                                                           working: working, now: now)
            VStack(spacing: 0) {
                if stepsOpen, let steps {
                    // Another pane starts pinned to its newest step, not at this one's scroll.
                    LiveStepsList(slot: steps).id(paneKey)
                }
                line(row: row, now: now)
            }
        }
        .onChange(of: snapshot?.conversation, initial: true) { _, conversation in
            guard let conversation else { return }
            if let lastConversation, lastConversation != conversation { agentsOpen = false }
            lastConversation = conversation
        }
        .onChange(of: paneKey) { _, _ in agentsOpen = false; lastConversation = nil }
    }

    private func line(row: WorkchatLivePresentation.Row?, now: Date) -> some View {
        HStack(spacing: Spacing.compact) {
            if let row {
                if row.activity {
                    if row.chevron != nil {
                        // The line opens and closes the steps above it (⌥↓ in the composer does too).
                        Button { memory.toggleSteps(paneKey) } label: {
                            activity(row).contentShape(Rectangle())
                        }
                        // The line itself is the control, as the mock draws it: no plate.
                        .buttonStyle(.plain)
                        .accessibilityHint(WorkchatLivePresentation.stepsToggleHint(open: row.chevron == "chevron.down"))
                    } else {
                        activity(row)
                    }
                    if row.retry { Button(WorkchatLivePresentation.retryTitle, action: onRetry).buttonStyle(.kitQuiet) }
                }
                Spacer(minLength: Spacing.compact)
                if let badge = row.agentsBadge {
                    agentsButton(row: row, badge: badge, now: now)
                }
                if let elapsed = row.elapsed {
                    Text(elapsed).monospacedDigit().accessibilityHidden(true)
                }
            } else {
                Text(verbatim: " ").accessibilityHidden(true)
            }
        }
        .font(.caption)
        .foregroundStyle(row?.warning == true ? Tone.warning : .secondary)
        .padding(.horizontal, Spacing.large)
        .controlSize(.mini)
        .frame(maxWidth: .infinity, alignment: .leading)
        .frame(height: ListLayout.lineMinHeight)
        .onChange(of: row?.warning) { _, warning in if warning == true { agentsOpen = false } }
    }

    /// The chevron (with steps), the step or turn summary and its symbol.
    private func activity(_ row: WorkchatLivePresentation.Row) -> some View {
        HStack(spacing: Spacing.compact) {
            if let chevron = row.chevron {
                Image(systemName: chevron)
                    .font(.system(size: IconSize.chevron, weight: .semibold))
                    .foregroundStyle(.tertiary)
                    .frame(width: IconSize.header)
            }
            if let symbol = row.symbol {
                PulsingSymbol(symbol, font: .caption, color: row.warning ? Tone.warning : .secondary,
                              isActive: row.pulse && !reduceMotion)
                    .frame(width: IconSize.header)
            }
            if finished == nil || row.stepSummary == nil {
                Text(row.text)
                    .lineLimit(1)
                    .truncationMode(row.stepSummary == nil ? .middle : .tail)
                    .fixedSize(horizontal: row.stepSummary != nil, vertical: false)
                    .help(row.text)
            }
            if let step = row.stepSummary {
                if finished == nil {
                    Text("·").foregroundStyle(.tertiary).accessibilityHidden(true)
                    ProgressView().controlSize(.mini)
                }
                Text(step).lineLimit(1).truncationMode(.middle).foregroundStyle(.primary).help(step)
                if let time = row.stepElapsed { Text(time).monospacedDigit().foregroundStyle(.tertiary).fixedSize() }
            }
        }
    }

    private func agentsButton(row: WorkchatLivePresentation.Row, badge: String, now: Date) -> some View {
        let label = WorkchatLivePresentation.agentsLabel(row) ?? WorkchatLivePresentation.listTitle
        return Button { agentsOpen.toggle() } label: {
            HStack(spacing: Spacing.small) {
                // In the big chat the helpers that ended may have failed: no checkmark over them.
                Image(systemName: finished == nil ? row.agentsSymbol : "person.2")
                Text(badge).monospacedDigit()
            }
            .foregroundStyle(row.agentsDimmed ? .tertiary : .secondary)
            .padding(.horizontal, Spacing.compact)
            .padding(.vertical, Spacing.tight)
            .background(agentsOpen ? Fill.hover : (row.agentsDimmed ? Fill.rest : .clear), in: Capsule())
            .contentShape(Capsule())
        }
        // A capsule badge, as the approved mock draws it; the quiet style's plate is a rounded rectangle.
        .buttonStyle(.plain)
        .disabled(!row.agentsEnabled)
        .opacity(row.agentsEnabled ? 1 : 0.5)
        .help(label)
        .accessibilityLabel(label)
        .popover(isPresented: $agentsOpen, arrowEdge: .bottom) {
            LiveAgentsList(
                list: WorkchatLivePresentation.agentsList(snapshot: snapshot, error: error, feedLoaded: feedLoaded,
                                                          feedError: feedError, done: done, idle: !working, now: now),
                agentsMore: snapshot?.agentsMore ?? 0,
                finished: finished,
                paneKey: paneKey,
                memory: memory,
                onRetry: onRetryList
            ) {
                agentsOpen = false
                onOpenAgent($0)
            }
            // The list does not draw the popover's surface: the file that owns the `.popover` applies it.
            .popoverSurface()
        }
    }
}
