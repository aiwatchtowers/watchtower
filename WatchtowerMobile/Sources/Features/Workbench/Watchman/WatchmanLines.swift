import SwiftUI
import WatchtowerKit

/// Over the session's screen, Watchman's and the workchat alike, not over the Watchman chat pushed on it: a change on
/// its way ("Sent — waits for your Mac"), a refusal whose sheet is closed (with Dismiss), a refused judgement of this session's whose decision no record
/// shows (with Dismiss), what the tower added to a change it made, and the goal-reached card.
struct WatchmanLines: View {
    let model: WatchmanSessionViewModel
    let feedback: WatchmanFeedbackModel
    /// The Watchman chats' messages that came back (`ChatTakenMessages`); nil without chats.
    var taken: ChatTakenMessages?
    let onReached: (WatchmanSessionViewModel.ReachedAction) -> Void

    /// One line over the screen.
    enum Line: Equatable, Identifiable {
        /// A message for Watchman could not start while his chat was closed: its text waits there.
        case returned(String)
        case waiting(String)
        case problem(String)
        /// A judgement refused after its decision left every record (a Take back drops the goal from the record):
        /// nothing else would show why, so it stays over either screen until Dismiss.
        case refusal(WatchmanFeedbackModel.StrayProblem)
        case notice(String)

        /// One line of a kind at most, a refusal per decision.
        var id: String {
            switch self {
            case .returned: "returned"
            case .waiting: "waiting"
            case .problem: "problem"
            case let .refusal(problem): "refusal-\(problem.itemID)"
            case .notice: "notice"
            }
        }
    }

    /// The lines, in the order they are drawn (the goal-reached card follows them).
    static func lines(model: WatchmanSessionViewModel, feedback: WatchmanFeedbackModel, taken: ChatTakenMessages? = nil) -> [Line] {
        var lines: [Line] = []
        if let returned = taken?.returnedLine(session: model.sessionID) { lines.append(.returned(returned)) }
        if let waiting = model.waitingText { lines.append(.waiting(waiting)) }
        if let problem = model.problem { lines.append(.problem(problem)) }
        lines += feedback.strayProblems(in: model.sessionID).map(Line.refusal)
        if let notice = model.notice { lines.append(.notice(notice)) }
        return lines
    }

    var body: some View {
        let shown = Self.lines(model: model, feedback: feedback, taken: taken)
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
        // The workchat starts with a line of text; the Watchman screen's panel has its own space.
        .padding(.bottom, isEmpty(shown) || model.screen != .workchat ? 0 : Spacing.regular)
    }

    private func isEmpty(_ shown: [Line]) -> Bool { shown.isEmpty && model.reachedGoal == nil }

    @ViewBuilder
    private func draw(_ line: Line) -> some View {
        switch line {
        case let .returned(text):
            dismissible(text, tone: .gray) { taken?.dismissReturnedLine(session: model.sessionID) }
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

/// Under an owner message in the Watchman chat: that he only read it, or answered it with another model.
struct WatchmanMessageNotes: View {
    let notes: [String]

    var body: some View {
        VStack(alignment: .trailing, spacing: Spacing.compact) {
            ForEach(notes, id: \.self) { note in
                Text(note).font(TypeScale.meta).foregroundStyle(.secondary).multilineTextAlignment(.trailing)
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
        .padding(.leading, Spacing.wide)
    }
}

/// Watchman gave the session back with its goal met (#3675 screen N): the composer talks to the agent again.
struct WatchmanReachedCard: View {
    static let tone = PhoneTone.green

    let goal: WatchmanSession.Goal
    let progress: WatchmanProgress?
    let actions: [WatchmanSessionViewModel.ReachedAction]
    let onAction: (WatchmanSessionViewModel.ReachedAction) -> Void

    var body: some View {
        WatchmanPanel(tone: Self.tone) {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                header
                Text(goal.text)
                    .font(TypeScale.rowEmphasis)
                    .lineLimit(3)
                    .fixedSize(horizontal: false, vertical: true)
                Text(WatchmanPhoneText.reached(goal, progress: progress))
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                ViewThatFits(in: .horizontal) {
                    // Each as wide as its words: equal thirds would cut "New goal…".
                    HStack(spacing: Spacing.regular) { buttons.fixedSize(horizontal: true, vertical: false) }.lineLimit(1)
                    VStack(alignment: .leading, spacing: Spacing.regular) { buttons }
                }
            }
        }
    }

    private var header: some View {
        HStack(spacing: Spacing.compact) {
            Image(systemName: WatchmanShield.symbol)
                .foregroundStyle(Self.tone.color)
                .accessibilityLabel(WatchmanPhoneText.watchmanAccessibility)
            Text(WatchmanPhoneText.goalReached).fontWeight(.semibold)
            Spacer(minLength: Spacing.regular)
            if let reachedAt = goal.reachedAt {
                Text(reachedAt.formatted(date: .omitted, time: .shortened))
                    .font(TypeScale.meta)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
            }
        }
        .font(.subheadline)
        .accessibilityElement(children: .combine)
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

/// The shield button of a workchat whose session is armed without a goal: the Watchman menu.
struct WatchmanMenu: View {
    let model: WatchmanSessionViewModel
    let open: (WatchmanRoute) -> Void
    let editGoal: () -> Void

    var body: some View {
        Menu {
            WatchmanMenuItems(model: model, open: open, editGoal: editGoal)
        } label: {
            WatchmanShieldFace()
        }
        .accessibilityLabel(WatchmanPhoneText.watchmanAccessibility)
    }
}

/// The Watchman menu's entries, by what the session allows now; the screenshot set draws them open (a menu cannot be).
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
