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
            if context.actions.showsStepsInFull {
                lines(actions)
            } else {
                let open = expanded ?? Self.startsExpanded(running: running, actions: actions.map(\.action))
                DisclosureGroup(isExpanded: Binding(get: { open }, set: { expanded = $0 })) {
                    lines(actions).padding(.top, Spacing.small)
                } label: {
                    let header = Self.header(count: payload.steps.count, actions: actions.count, running: running,
                                             steps: payload.steps)
                    Text(header)
                        .font(.caption)
                        .foregroundStyle(style.stepsHeaderColor.map(AnyShapeStyle.init) ?? AnyShapeStyle(.secondary))
                        .chatPressTarget(header, id: "steps", fillsLine: true) { withAnimation { expanded = !open } }
                }
                .accessibilityIdentifier("chat.steps")
            }
        }
    }

    private func lines(_ actions: [ChatFeedLayout.SettledAction]) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            let newestFirst = running && !context.actions.showsStepsInFull
            ForEach(Array((newestFirst ? indexedSteps.reversed() : indexedSteps).enumerated()), id: \.offset) { _, indexed in
                if let helper = helper(ofStep: indexed.offset), let openHelper = context.actions.openHelper {
                    HelperStepButton(open: { openHelper(helper.id) }, line: { line(indexed.element) })
                } else {
                    line(indexed.element)
                }
            }
            ForEach(actions) { settled in
                ActionRow(action: settled.action, services: context.actions.approvals,
                          fallbackTitle: settled.fallbackTitle)
            }
        }
        .modifier(LeadingWhenStyled(styled: payload.steps.first.flatMap { style.stepLine(Self.line($0), turnRunning: running) } != nil))
    }

    /// The steps with their place in the message, which is what a helper names (`ChatFeed.Helper.step`).
    private var indexedSteps: [(offset: Int, element: ChatStepsPayload.Step)] { Array(payload.steps.enumerated()) }

    private func helper(ofStep index: Int) -> ChatFeed.Helper? {
        context.message.helpers.first { $0.step == index }
    }

    @ViewBuilder
    private func line(_ step: ChatStepsPayload.Step) -> some View {
        if let line = style.stepLine(Self.line(step), turnRunning: running) {
            line
        } else {
            StepLine(step: step, turnRunning: running)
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

/// A step that started a helper: a click opens the helper's feed.
private struct HelperStepButton<Line: View>: View {
    let open: () -> Void
    @ViewBuilder let line: () -> Line

    var body: some View {
        Button(action: open) {
            HStack(spacing: Spacing.compact) {
                line()
                Image(systemName: "chevron.right").font(.caption2).foregroundStyle(.tertiary)
            }
            .contentShape(Rectangle())
        }
        // The step line is the control: no plate.
        .buttonStyle(.plain)
        .help("Open this helper’s work")
        .accessibilityHint("Opens this helper’s work")
        .accessibilityIdentifier("chat.step.helper")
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
