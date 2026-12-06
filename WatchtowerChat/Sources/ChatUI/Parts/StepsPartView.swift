import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The tool steps of a reply (the `steps` part): a folded "Worked · N steps" header, open while the turn runs (CHAT-02:
/// a waiting step stays visible until the turn ends). A final reply's answered actions (`ChatPartContext.settledActions`,
/// spec 2026-12-06-chat-compact-action-cards goal 1) follow its step lines as action rows ("Worked · 9 steps · 5
/// actions"); the disclosure starts open when one of them failed.
struct StepsPartView: View {
    let payload: ChatStepsPayload
    let context: ChatPartContext
    // Tri-state by design: nil follows the turn (open while it runs), as the Mac's steps block.
    @State private var expanded: Bool? // swiftlint:disable:this discouraged_optional_boolean

    private var running: Bool { !context.isFinal }
    @Environment(\.chatUIStyle) private var style

    static func line(_ step: ChatStepsPayload.Step) -> ChatStepLine {
        ChatStepLine(name: step.name, outcome: step.outcome, summary: step.summary, argsJSON: step.argsJSON,
                     isWaiting: step.isWaiting)
    }

    var body: some View {
        let actions = context.settledActions
        if !payload.steps.isEmpty || !actions.isEmpty {
            let open = expanded ?? Self.startsExpanded(running: running, actions: actions.map(\.action))
            DisclosureGroup(isExpanded: Binding(get: { open }, set: { expanded = $0 })) {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    ForEach(Array((running ? payload.steps.reversed() : payload.steps).enumerated()), id: \.offset) { _, step in
                        if let line = style.stepLine(Self.line(step), turnRunning: running) {
                            line
                        } else {
                            StepLine(step: step, turnRunning: running)
                        }
                    }
                    ForEach(actions) { settled in
                        ActionRow(action: settled.action, services: context.actions.approvals,
                                  fallbackTitle: settled.fallbackTitle)
                    }
                }
                .padding(.top, Spacing.small)
                .modifier(LeadingWhenStyled(styled: payload.steps.first.flatMap { style.stepLine(Self.line($0), turnRunning: running) } != nil))
            } label: {
                Text(Self.header(count: payload.steps.count, actions: actions.count, running: running, steps: payload.steps))
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .accessibilityIdentifier("chat.steps")
        }
    }

    /// The engine's wire carries no step times, so the header counts steps only ("Worked · 3 steps"); steps that
    /// carry them (the Mac's embedded chats) say how long the turn worked ("Worked for 12s · 3 steps"). Folded actions
    /// add their count ("Worked · 9 steps · 5 actions"; "Worked · 5 actions" with no steps).
    static func header(count: Int, actions: Int = 0, running: Bool, steps: [ChatStepsPayload.Step] = []) -> String {
        let actionLabel = actions == 1 ? "1 action" : "\(actions) actions"
        if !running, count > 0, let start = steps.compactMap(\.startedAt).min() {
            let end = steps.compactMap(\.endedAt).max() ?? start
            let timed = StepsSummary.header(stepCount: count, elapsed: end.timeIntervalSince(start), running: false)
            return actions > 0 ? "\(timed) · \(actionLabel)" : timed
        }
        var labels: [String] = []
        if count > 0 || actions == 0 { labels.append(count == 1 ? "1 step" : "\(count) steps") }
        if actions > 0 { labels.append(actionLabel) }
        return ([running ? "Working…" : "Worked"] + labels).joined(separator: " · ")
    }

    /// Open while the turn runs (CHAT-02), and on a final reply one of whose folded actions failed (goal 6).
    static func startsExpanded(running: Bool, actions: [ChatAgentAction]) -> Bool {
        running || actions.contains { ActionRow.startsExpanded($0, proposal: BuiltinCallProposal(action: $0)) }
    }
}

private struct StepLine: View {
    let step: ChatStepsPayload.Step
    let turnRunning: Bool

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            icon
            Text(step.summary.isEmpty ? step.name : step.summary)
                .font(.caption)
                .foregroundStyle(step.outcome == .failed ? Tone.error : Color.primary)
                .lineLimit(3)
        }
    }

    @ViewBuilder private var icon: some View {
        switch step.outcome {
        case .succeeded: Image(systemName: "checkmark.circle").foregroundStyle(Tone.success).font(.caption)
        case .failed: Image(systemName: "xmark.octagon").foregroundStyle(Tone.error).font(.caption)
        case .running:
            if turnRunning {
                ProgressView().controlSize(.mini)
            } else {
                // The turn ended while this tool was in flight.
                Image(systemName: "stop.circle").foregroundStyle(.secondary).font(.caption)
            }
        }
    }
}

/// The app's step lines sit at the leading edge, as the Mac's steps block drew them; ChatUI's own lines keep their
/// layout.
private struct LeadingWhenStyled: ViewModifier {
    let styled: Bool

    func body(content: Content) -> some View {
        if styled {
            content.frame(maxWidth: .infinity, alignment: .leading)
        } else {
            content
        }
    }
}
