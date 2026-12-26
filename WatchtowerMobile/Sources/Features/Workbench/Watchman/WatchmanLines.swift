import SwiftUI
import WatchtowerKit

/// Over the session's screen, the Watchman chat and the workchat alike: a change on its way ("Sent — waits for your
/// Mac"), a refusal whose sheet is closed (with Dismiss), a refused judgement of this session's whose decision no record
/// shows (with Dismiss), what the tower added to a change it made, and the goal-reached card.
struct WatchmanLines: View {
    let model: WatchmanSessionViewModel
    let feedback: WatchmanFeedbackModel
    let onReached: (WatchmanSessionViewModel.ReachedAction) -> Void

    /// One line over the screen.
    enum Line: Equatable, Identifiable {
        case waiting(String)
        case problem(String)
        /// A judgement refused after its decision left every record (a Take back drops the goal from the record):
        /// nothing else would show why, so it stays over either screen until Dismiss.
        case refusal(WatchmanFeedbackModel.StrayProblem)
        case notice(String)

        /// One line of a kind at most, a refusal per decision.
        var id: String {
            switch self {
            case .waiting: "waiting"
            case .problem: "problem"
            case let .refusal(problem): "refusal-\(problem.itemID)"
            case .notice: "notice"
            }
        }
    }

    /// The lines, in the order they are drawn (the goal-reached card follows them).
    static func lines(model: WatchmanSessionViewModel, feedback: WatchmanFeedbackModel) -> [Line] {
        var lines: [Line] = []
        if let waiting = model.waitingText { lines.append(.waiting(waiting)) }
        if let problem = model.problem { lines.append(.problem(problem)) }
        lines += feedback.strayProblems(in: model.sessionID).map(Line.refusal)
        if let notice = model.notice { lines.append(.notice(notice)) }
        return lines
    }

    var body: some View {
        let shown = Self.lines(model: model, feedback: feedback)
        VStack(alignment: .leading, spacing: Spacing.compact) {
            ForEach(shown) { draw($0) }
            if let goal = model.reachedGoal {
                WatchmanReachedCard(goal: goal, progress: model.record?.progress, actions: model.reachedActions, onAction: onReached)
            }
        }
        .padding(.horizontal, Spacing.large)
        .padding(.vertical, isEmpty(shown) ? 0 : Spacing.compact)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.bar.opacity(isEmpty(shown) ? 0 : 1))
    }

    private func isEmpty(_ shown: [Line]) -> Bool { shown.isEmpty && model.reachedGoal == nil }

    @ViewBuilder
    private func draw(_ line: Line) -> some View {
        switch line {
        case let .waiting(text):
            Label(text, systemImage: "clock").font(TypeScale.meta).foregroundStyle(.secondary)
        case let .problem(text):
            dismissible(text, tone: .red) { model.dismissProblem() }
        case let .refusal(problem):
            dismissible("\(WatchmanPhoneText.otherDecision)\n\(problem.text)", tone: .red) {
                feedback.dismissProblem(problem.itemID)
            }
        case let .notice(text):
            dismissible(text, tone: .gray) { model.dismissNotice() }
        }
    }

    private func dismissible(_ text: String, tone: PhoneTone, dismiss: @escaping () -> Void) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Text(text).font(.footnote).frame(maxWidth: .infinity, alignment: .leading)
            Button(WatchmanPhoneText.dismiss, action: dismiss).font(.footnote)
        }
        .padding(.vertical, Spacing.cozy)
        .padding(.horizontal, Spacing.medium)
        .background(tone.color.opacity(ChipTint.fillOpacity), in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
    }
}

/// Watchman gave the session back with its goal met (mockup 7): the composer talks to the agent again.
struct WatchmanReachedCard: View {
    let goal: WatchmanSession.Goal
    let progress: WatchmanProgress?
    let actions: [WatchmanSessionViewModel.ReachedAction]
    let onAction: (WatchmanSessionViewModel.ReachedAction) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            header.font(.footnote).fixedSize(horizontal: false, vertical: true)
            Text(WatchmanPhoneText.reached(goal, progress: progress))
                .font(.subheadline)
                .fixedSize(horizontal: false, vertical: true)
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.regular) { buttons }.lineLimit(1)
                VStack(alignment: .leading, spacing: Spacing.regular) { buttons }
            }
        }
        .card(.watchman)
    }

    private var header: Text {
        let title = Text("\(WatchmanPhoneText.mark) Watchman").fontWeight(.semibold)
        guard let reachedAt = goal.reachedAt else { return title }
        let line = " · \(reachedAt.formatted(date: .omitted, time: .shortened)) · \(WatchmanPhoneText.reachedHeader)"
        return title + Text(line).foregroundStyle(.secondary)
    }

    @ViewBuilder private var buttons: some View {
        ForEach(actions, id: \.self) { action in
            switch action {
            case .finish: Button(WatchmanPhoneText.finish) { onAction(action) }.buttonStyle(ProminentActionStyle())
            case .newGoal: Button(WatchmanPhoneText.newGoal) { onAction(action) }.buttonStyle(SecondaryActionStyle())
            case .progress: Button(WatchmanPhoneText.progress) { onAction(action) }.buttonStyle(SecondaryActionStyle())
            }
        }
    }
}

/// "Session is yours" for eight seconds after a Take back landed; Undo only when the tower named the Take back.
struct WatchmanToastView: View {
    let toast: WatchmanSessionViewModel.Toast
    let undo: () -> Void

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Text(WatchmanPhoneText.sessionYours).font(.subheadline.weight(.semibold))
            Spacer()
            if toast.takenAt != nil {
                Button(WatchmanPhoneText.undo, action: undo).font(.subheadline.weight(.semibold))
            }
        }
        .padding(.vertical, Spacing.medium)
        .padding(.horizontal, Spacing.large)
        .background(.regularMaterial, in: Capsule())
        .padding(.horizontal, Spacing.large)
        .padding(.bottom, Spacing.wide * 3)
    }
}

/// The ◈ button (mockup 5): criteria met of all, and the Watchman menu.
struct WatchmanMenu: View {
    let model: WatchmanSessionViewModel
    let open: (WatchmanRoute) -> Void
    let editGoal: () -> Void

    var body: some View {
        Menu {
            WatchmanMenuItems(model: model, open: open, editGoal: editGoal)
        } label: {
            HStack(spacing: Spacing.compact) {
                Text(WatchmanPhoneText.mark)
                if let goal = model.record?.goal {
                    Text(WatchmanPhoneText.criteria(met: goal.criteria.filter { $0.verdict == .met }.count, total: goal.criteria.count))
                        .monospacedDigit()
                }
            }
            .foregroundStyle(PhoneTone.purple.color)
            .frame(minWidth: PhoneMetrics.minTouch, minHeight: PhoneMetrics.minTouch)
        }
        .accessibilityLabel(WatchmanPhoneText.watchmanAccessibility)
    }
}

/// The ◈ menu's entries, by what the session allows now; the screenshot set draws them open (a menu cannot be).
struct WatchmanMenuItems: View {
    let model: WatchmanSessionViewModel
    let open: (WatchmanRoute) -> Void
    let editGoal: () -> Void

    var body: some View {
        if model.record?.progress != nil { Button(WatchmanPhoneText.progress, systemImage: "chart.bar") { open(.progress) } }
        if model.canEditGoal { Button(WatchmanPhoneText.goalAndCriteria, systemImage: "target", action: editGoal) }
        if model.canEditInstruction { Button(WatchmanPhoneText.instruction, systemImage: "text.quote") { model.openInstruction() } }
        if model.record?.progress != nil { Button(WatchmanPhoneText.journal, systemImage: "list.bullet") { open(.journal) } }
        if model.canTakeBack {
            Button(WatchmanPhoneText.takeBack, systemImage: "hand.raised", role: .destructive) { model.takeBack() }
        }
    }
}
