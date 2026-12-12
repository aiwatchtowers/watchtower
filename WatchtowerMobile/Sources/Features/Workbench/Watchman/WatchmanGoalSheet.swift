import SwiftUI
import WatchtowerKit

/// The hand-over sheet (mockup 6) and its siblings: the goal of a session Watchman has, and the instruction. The
/// form is the Kit's; the sheet only draws it. A refusal that comes back while it is open shows in it; a change made
/// elsewhere stops the button until Reload.
struct WatchmanGoalSheet: View {
    let model: WatchmanSessionViewModel
    @Bindable var form: WatchmanGoalForm
    let sessionID: Int64

    var body: some View {
        NavigationStack {
            Form {
                if let line = form.limitsLineIfHandOver {
                    Section { Text(line).font(.footnote).foregroundStyle(.secondary) }
                }
                if form.isStale {
                    Section {
                        HStack {
                            Text(WatchmanText.changedElsewhere).font(.footnote)
                            Spacer()
                            if model.canReload { Button(WatchmanPhoneText.reload) { model.reload() } }
                        }
                    }
                }
                // Shown whenever there is one, stale or not: a restored or reloaded text over a goal saved elsewhere
                // keeps the saved one in view, so nothing is overwritten unseen.
                if let saved = form.savedElsewhere {
                    Section {
                        VStack(alignment: .leading, spacing: Spacing.small) {
                            Text(WatchmanPhoneText.savedElsewhere).font(.footnote.weight(.semibold))
                            Text(saved.goal).font(.footnote)
                            ForEach(Array(saved.criteria.enumerated()), id: \.offset) { _, text in
                                Text("• \(text)").font(.footnote).foregroundStyle(.secondary)
                            }
                        }
                    }
                }
                if form.purpose == .instruction {
                    Section {
                        TextField(WatchmanPhoneText.instructionPlaceholder, text: $form.instruction, axis: .vertical)
                            .lineLimit(3...10)
                            .disabled(form.isReadOnly)
                    } footer: {
                        problemText(form.instructionProblem)
                    }
                } else {
                    goalSections
                }
                if let problem = form.problem {
                    Section {
                        HStack {
                            Text(problem).font(.footnote).foregroundStyle(PhoneTone.red.color)
                            // Refused for who approves: Reload takes it from the record and keeps what is typed.
                            if form.waitsForReviews, !form.isStale {
                                Spacer()
                                if model.canReload { Button(WatchmanPhoneText.reload) { model.reload() } }
                            }
                        }
                    }
                }
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(WatchmanPhoneText.cancel) { model.closeForm() }
                }
                if form.offersSubmit {
                    ToolbarItem(placement: .confirmationAction) {
                        Button(submitTitle) { model.submit() }
                            .disabled(!form.canSubmit)
                            .accessibilityIdentifier("watchman.submit")
                    }
                }
            }
        }
        .presentationDetents([.large])
    }

    @ViewBuilder private var goalSections: some View {
        Section {
            TextField(WatchmanPhoneText.goal, text: $form.goal, axis: .vertical).lineLimit(2...6)
                .disabled(form.isReadOnly)
            if form.draft == .running {
                Label(WatchmanText.drafting, systemImage: "sparkles").font(.footnote).foregroundStyle(.secondary)
            } else if form.draft == .failed {
                Text(WatchmanText.draftFailed).font(.footnote).foregroundStyle(.secondary)
            }
        } header: {
            HStack(spacing: Spacing.small) {
                Text(WatchmanPhoneText.goal)
                // The criteria came from the target's draft; the tower notes it on the new goal (task 10b).
                if let target = form.draftedFrom {
                    Pill(text: WatchmanPhoneText.draftedFrom(target), tone: .blue).textCase(nil)
                }
            }
        } footer: {
            problemText(form.goalProblem)
        }
        Section {
            ForEach($form.criteria) { $criterion in
                TextField(WatchmanPhoneText.criterionPlaceholder, text: $criterion.text, axis: .vertical)
                    .disabled(form.isReadOnly)
            }
            .onDelete { if !form.isReadOnly { form.criteria.remove(atOffsets: $0) } }
            .onMove { form.moveCriteria(fromOffsets: $0, toOffset: $1) }
            .deleteDisabled(form.isReadOnly)
            .moveDisabled(form.isReadOnly)
            Button(WatchmanPhoneText.add, systemImage: "plus") { form.criteria.append(.init()) }
                .disabled(form.isReadOnly)
        } header: {
            Text(WatchmanPhoneText.doneWhen)
        } footer: {
            if let problem = form.criteriaProblem {
                problemText(problem)
            } else if !form.isFilled, form.purpose == .handOver {
                Text(WatchmanText.needsGoal)
            }
        }
        if !form.reviewRows.isEmpty {
            Section {
                WatchmanReviewRows(docs: form.reviewRows, selection: form.reviewPick, isEnabled: !form.isReadOnly) {
                    form.pickReview($0, $1)
                }
            } header: {
                Text(WatchmanText.reviewsBlockTitle)
            } footer: {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    if let meanwhile = form.reviewsSetMeanwhile { Text(meanwhile) }
                    if let hint = form.reviewHint { Text(hint) }
                }
            }
        } else if let line = form.reviewsUnreadableLine {
            Section { Text(line).font(.footnote).foregroundStyle(PhoneTone.red.color) }
        } else if let line = form.approvalsLine {
            Section { Text(line).font(.footnote).foregroundStyle(.secondary) }
        }
        if form.asksMerging {
            Section(WatchmanText.mergingQuestion) {
                Picker(WatchmanText.mergingQuestion, selection: $form.mergePick) {
                    ForEach(WatchmanAutoMerge.allCases, id: \.self) { choice in
                        Text(WatchmanText.mergingChoice(choice)).tag(Optional(choice))
                    }
                }
                .pickerStyle(.inline)
                .labelsHidden()
                .disabled(form.isReadOnly)
            }
        } else if let line = form.mergingLine {
            Section { Text(line).font(.footnote).foregroundStyle(.secondary) }
        }
    }

    @ViewBuilder private func problemText(_ text: String?) -> some View {
        if let text { Text(text).foregroundStyle(PhoneTone.red.color) }
    }

    private var title: String {
        switch form.purpose {
        case .handOver: WatchmanPhoneText.handOverTitle(sessionID)
        case .goalOfArmed, .goal: WatchmanPhoneText.goalTitle
        case .instruction: WatchmanPhoneText.instructionTitle
        }
    }

    private var submitTitle: String { form.purpose == .handOver ? WatchmanPhoneText.handOver : WatchmanPhoneText.save }
}

private extension WatchmanGoalForm {
    var limitsLineIfHandOver: String? { purpose == .handOver ? limitsLine : nil }
}
