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
                    Section { WatchmanSavedElsewhere(goal: saved.goal, criteria: saved.criteria) }
                }
                if form.purpose == .instruction {
                    Section {
                        TextField(WatchmanPhoneText.instructionPlaceholder, text: $form.instruction, axis: .vertical)
                            .lineLimit(3...10)
                            .disabled(form.isReadOnly)
                    } footer: {
                        WatchmanProblemText(form.instructionProblem)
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
            WatchmanGoalTextField(form: form)
            WatchmanDraftLine(draft: form.draft)
        } header: {
            HStack(spacing: Spacing.small) {
                Text(WatchmanPhoneText.goal)
                // The criteria came from the target's draft; the tower notes it on the new goal (task 10b).
                if let target = form.draftedFrom {
                    Pill(text: WatchmanPhoneText.draftedFrom(target), tone: .blue).textCase(nil)
                }
            }
        } footer: {
            WatchmanProblemText(form.goalProblem)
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
                WatchmanProblemText(problem)
            } else if !form.isFilled, form.purpose == .handOver {
                Text(WatchmanText.needsGoal)
            }
        }
        if !form.reviewRows.isEmpty {
            Section {
                WatchmanReviewFields(form: form)
            } header: {
                Text(WatchmanText.reviewsBlockTitle)
            } footer: {
                WatchmanReviewNotes(form: form)
            }
        } else if let line = form.reviewsUnreadableLine {
            Section { Text(line).font(.footnote).foregroundStyle(PhoneTone.red.color) }
        } else if let line = form.approvalsLine {
            Section { Text(line).font(.footnote).foregroundStyle(.secondary) }
        }
        if form.asksMerging {
            Section(WatchmanText.mergingQuestion) {
                WatchmanMergeChoice(form: form).pickerStyle(.inline)
            }
        } else if let line = form.mergingLine {
            Section { Text(line).font(.footnote).foregroundStyle(.secondary) }
        }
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
