import SwiftUI
import WatchtowerKit

// The goal form's fields, shared by the hand-over sheet (`WatchmanGoalSheet`, a `Form`) and the start sheet (cards).

struct WatchmanProblemText: View {
    let text: String?

    init(_ text: String?) { self.text = text }

    var body: some View {
        if let text { Text(text).foregroundStyle(PhoneTone.red.color) }
    }
}

/// The goal saved elsewhere under a typed one, so nothing is overwritten unseen.
struct WatchmanSavedElsewhere: View {
    let goal: String
    let criteria: [String]

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(WatchmanPhoneText.savedElsewhere).font(.footnote.weight(.semibold))
            Text(goal).font(.footnote)
            ForEach(Array(criteria.enumerated()), id: \.offset) { _, text in
                Text("• \(text)").font(.footnote).foregroundStyle(.secondary)
            }
        }
    }
}

struct WatchmanGoalTextField: View {
    @Bindable var form: WatchmanGoalForm
    var placeholder = WatchmanPhoneText.goal

    var body: some View {
        TextField(placeholder, text: $form.goal, axis: .vertical)
            .lineLimit(2...6)
            .disabled(form.isReadOnly)
            .accessibilityLabel(WatchmanPhoneText.goal)
    }
}

struct WatchmanDraftLine: View {
    let draft: WatchmanGoalForm.Draft

    var body: some View {
        if draft == .running {
            Label(WatchmanText.drafting, systemImage: "sparkles").font(.footnote).foregroundStyle(.secondary)
        } else if draft == .failed {
            Text(WatchmanText.draftFailed).font(.footnote).foregroundStyle(.secondary)
        }
    }
}

struct WatchmanReviewFields: View {
    let form: WatchmanGoalForm

    var body: some View {
        WatchmanReviewRows(docs: form.reviewRows, selection: form.reviewPick, isEnabled: !form.isReadOnly) {
            form.pickReview($0, $1)
        }
    }
}

struct WatchmanReviewNotes: View {
    let form: WatchmanGoalForm

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let meanwhile = form.reviewsSetMeanwhile { Text(meanwhile) }
            if let hint = form.reviewHint { Text(hint) }
        }
    }
}

struct WatchmanMergeChoice: View {
    @Bindable var form: WatchmanGoalForm

    var body: some View {
        Picker(WatchmanText.mergingQuestion, selection: $form.mergePick) {
            ForEach(WatchmanAutoMerge.allCases, id: \.self) { choice in
                Text(WatchmanText.mergingChoice(choice)).tag(Optional(choice))
            }
        }
        .labelsHidden()
        .disabled(form.isReadOnly)
    }
}

/// The same question outside a `Form` (mockup I): every answer in its own row, none ticked until the owner picks.
struct WatchmanMergeRows: View {
    let form: WatchmanGoalForm

    var body: some View {
        VStack(spacing: 0) {
            ForEach(WatchmanAutoMerge.allCases, id: \.self) { choice in
                let isPicked = form.mergePick == choice
                if choice != WatchmanAutoMerge.allCases.first { Divider() }
                Button { form.mergePick = choice } label: {
                    HStack(spacing: Spacing.regular) {
                        Text(WatchmanText.mergingChoice(choice))
                            .foregroundStyle(.primary)
                            .multilineTextAlignment(.leading)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        if isPicked { Image(systemName: "checkmark").foregroundStyle(PhoneTone.purple.color) }
                    }
                    .frame(minHeight: PhoneMetrics.minTouch)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityAddTraits(isPicked ? .isSelected : [])
            }
        }
        .disabled(form.isReadOnly)
    }
}

// MARK: - The start sheet

/// "Who runs it" (mockup F): the owner or Watchman, with its shield. Watchman is off while something blocks it.
struct SessionRunnerPicker: View {
    let runner: SessionRunner
    let isWatchmanOn: Bool
    let select: (SessionRunner) -> Void

    var body: some View {
        HStack(spacing: Spacing.tight) {
            segment(.me) { Text(WatchmanPhoneText.runnerMe) }
            segment(.watchman) { Label(WatchmanPhoneText.watchmanAccessibility, systemImage: WatchmanShield.symbol) }
                .disabled(!isWatchmanOn)
        }
        .padding(Spacing.tight)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.row, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityLabel(WatchmanPhoneText.whoRuns)
    }

    private func segment(_ value: SessionRunner, @ViewBuilder label: () -> some View) -> some View {
        let isSelected = runner == value
        let isOff = value == .watchman && !isWatchmanOn
        return Button { select(value) } label: {
            label()
                .font(.subheadline.weight(isSelected ? .semibold : .regular))
                .foregroundStyle(isOff ? Color.secondary : value == .watchman ? PhoneTone.purple.color : Color.primary)
                .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch)
                .background {
                    if isSelected {
                        RoundedRectangle(cornerRadius: Radius.row, style: .continuous).fill(Color(.systemBackground))
                    }
                }
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(isSelected ? .isSelected : [])
        .accessibilityIdentifier(value == .watchman ? "start.runner.watchman" : "start.runner.me")
    }
}

/// The session Watchman already has on the target (mockup O).
struct WatchmanWorkingPanel: View {
    let title: String
    let goal: WatchmanSession.Goal?
    let open: () -> Void

    var body: some View {
        WatchmanPanel {
            HStack(alignment: .top, spacing: Spacing.cozy) {
                WatchmanShield(size: PhoneMetrics.watchmanAvatar)
                VStack(alignment: .leading, spacing: Spacing.small) {
                    Text(title).font(TypeScale.rowEmphasis)
                    if let goal {
                        Text(goal.text).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(2)
                        Text(WatchmanPhoneText.criteriaOf(met: goal.criteria.filter { $0.verdict == .met }.count, total: goal.criteria.count))
                            .font(TypeScale.meta)
                            .foregroundStyle(.secondary)
                    }
                    Button(WatchmanPhoneText.openIt, action: open).buttonStyle(SmallActionStyle())
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }
}

/// Watchman's fields on the start sheet (mockup G, H, I, P): the goal and its draft, the criteria, and the project's
/// choices it still lacks.
struct WatchmanStartFields: View {
    let model: WatchmanStartModel
    /// The task a draft without a target is written from.
    let task: String

    var body: some View {
        if let form = model.form {
            fields(form)
        } else {
            note(model.setupUnreadable ? WatchmanPhoneText.setupUnreadable : WatchmanPhoneText.waitingForSetup)
        }
    }

    @ViewBuilder
    private func fields(_ form: WatchmanGoalForm) -> some View {
        if let refusal = model.refusal { problem(refusal) }
        if model.isReached { note(WatchmanPhoneText.reachedGoal) }
        // Under the task it is written from (mockup H); a target's is under the criteria (mockup P).
        if model.targetID == nil { draftButton(form) }
        if let saved = form.savedElsewhere {
            WatchmanSavedElsewhere(goal: saved.goal, criteria: saved.criteria).card()
        }
        goal(form)
        criteria(form)
        if model.targetID != nil, model.offersDraft { draftButton(form) }
        choices(form)
        if let text = form.problem { problem(text) }
        note(WatchmanPhoneText.startFooter)
    }

    private func draftButton(_ form: WatchmanGoalForm) -> some View {
        let isOff = form.draft == .running || (model.targetID == nil && isBlank(task))
        return Button { model.draftTapped(text: task) } label: {
            Label(WatchmanPhoneText.draftGoal, systemImage: WatchmanShield.symbol)
                .foregroundStyle(isOff ? PhoneTone.secondary.color : PhoneTone.purple.color)
                .frame(maxWidth: .infinity)
        }
        .buttonStyle(SecondaryActionStyle())
        .disabled(isOff)
        .accessibilityIdentifier("start.draft")
    }

    private func isBlank(_ text: String) -> Bool { text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }

    @ViewBuilder
    private func goal(_ form: WatchmanGoalForm) -> some View {
        let source = form.draftedFrom.map { PillItem(text: WatchmanPhoneText.startDraftedFrom($0), tone: .purple) }
        SheetField(label: WatchmanPhoneText.goal, badge: source) {
            WatchmanGoalTextField(form: form, placeholder: WatchmanPhoneText.goalPlaceholder)
        }
        WatchmanDraftLine(draft: form.draft).padding(.horizontal, Spacing.small)
        if let line = model.draftNote { note(line) }
        if let text = form.goalProblem { problem(text) }
    }

    @ViewBuilder
    private func criteria(_ form: WatchmanGoalForm) -> some View {
        SheetField(label: WatchmanPhoneText.doneWhen) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                ForEach(Array(form.criteria.enumerated()), id: \.element.id) { index, criterion in
                    HStack(spacing: Spacing.regular) {
                        TextField(WatchmanPhoneText.criterionPlaceholder, text: binding(criterion, form), axis: .vertical)
                            .accessibilityLabel(WatchmanPhoneText.criterionTitle(index + 1))
                        Button { form.criteria.removeAll { $0.id == criterion.id } } label: {
                            Image(systemName: "minus.circle").foregroundStyle(.secondary)
                                .frame(minWidth: PhoneMetrics.minTouch, minHeight: PhoneMetrics.minTouch)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel("\(WatchmanPhoneText.remove) \(criterion.text)")
                    }
                    Divider()
                }
                Button(WatchmanPhoneText.add, systemImage: "plus") { form.criteria.append(.init()) }
                    .frame(minHeight: PhoneMetrics.minTouch)
            }
        }
        if let text = form.criteriaProblem { problem(text) }
    }

    @ViewBuilder
    private func choices(_ form: WatchmanGoalForm) -> some View {
        if form.asksMerging {
            SheetField(label: WatchmanText.mergingQuestion) {
                WatchmanMergeRows(form: form)
            }
        } else if let line = form.mergingLine {
            note(line)
        }
        if !form.reviewRows.isEmpty {
            SheetField(label: WatchmanText.reviewsBlockTitle) { WatchmanReviewFields(form: form) }
            note(WatchmanText.reviewsCardCaption)
            WatchmanReviewNotes(form: form).font(TypeScale.meta).foregroundStyle(.secondary).padding(.horizontal, Spacing.small)
        } else if let line = form.reviewsUnreadableLine {
            problem(line)
        } else if let line = form.approvalsLine {
            note(line)
        }
    }

    /// By id: a row removed while its field ends editing must not write into another.
    private func binding(_ criterion: WatchmanGoalForm.Criterion, _ form: WatchmanGoalForm) -> Binding<String> {
        Binding(
            get: { form.criteria.first { $0.id == criterion.id }?.text ?? "" },
            set: { text in
                guard let index = form.criteria.firstIndex(where: { $0.id == criterion.id }) else { return }
                form.criteria[index].text = text
            }
        )
    }

    private func note(_ text: String) -> some View {
        Text(text).font(TypeScale.meta).foregroundStyle(.secondary).padding(.horizontal, Spacing.small)
    }

    private func problem(_ text: String) -> some View {
        WatchmanProblemText(text).font(TypeScale.meta).padding(.horizontal, Spacing.small)
    }
}
