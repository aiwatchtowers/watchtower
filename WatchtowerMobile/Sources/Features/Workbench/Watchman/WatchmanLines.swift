import SwiftUI
import WatchtowerKit

/// Over the session's screen: a change on its way ("Sent — waits for your Mac"), a refusal whose sheet is closed (with
/// Dismiss), what the tower added to a change it made, and the goal-reached card.
struct WatchmanLines: View {
    let model: WatchmanSessionViewModel
    let onReached: (WatchmanReachedCard.Action) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            if let waiting = model.waitingText {
                Label(waiting, systemImage: "clock").font(TypeScale.meta).foregroundStyle(.secondary)
            }
            if let problem = model.problem {
                line(problem, tone: .red) { model.dismissProblem() }
            }
            if let notice = model.notice {
                line(notice, tone: .gray) { model.dismissNotice() }
            }
            if let goal = model.reachedGoal {
                WatchmanReachedCard(goal: goal, progress: model.record?.progress, onAction: onReached)
            }
        }
        .padding(.horizontal, Spacing.large)
        .padding(.vertical, isEmpty ? 0 : Spacing.compact)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.bar.opacity(isEmpty ? 0 : 1))
    }

    private var isEmpty: Bool {
        model.waitingText == nil && model.problem == nil && model.notice == nil && model.reachedGoal == nil
    }

    private func line(_ text: String, tone: PhoneTone, dismiss: @escaping () -> Void) -> some View {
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
    enum Action { case finish, newGoal, progress }

    let goal: WatchmanSession.Goal
    let progress: WatchmanProgress?
    let onAction: (Action) -> Void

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
        Button(WatchmanPhoneText.finish) { onAction(.finish) }.buttonStyle(ProminentActionStyle())
        Button(WatchmanPhoneText.newGoal) { onAction(.newGoal) }.buttonStyle(SecondaryActionStyle())
        if progress != nil {
            Button(WatchmanPhoneText.progress) { onAction(.progress) }.buttonStyle(SecondaryActionStyle())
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
