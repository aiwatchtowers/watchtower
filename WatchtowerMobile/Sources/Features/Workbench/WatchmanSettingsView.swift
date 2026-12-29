import SwiftUI
import WatchtowerKit

/// The Watchman section behind the gear (watchman-settings mockup 4): who approves, who merges and the goal save on
/// the edit; limits and learning are read-only here.
struct WatchmanSettingsView: View {
    let model: WatchmanSettingsModel

    var body: some View {
        ScrollView {
            WatchmanSettingsSection(model: model)
                .padding(Spacing.large)
        }
        .scrollDismissesKeyboard(.interactively)
        .background(Color(.systemBackground))
        .navigationTitle(WatchmanSettingsText.sectionTitle)
        .navigationBarTitleDisplayMode(.inline)
    }
}

/// The section itself, for a page that scrolls on its own (Project setup).
struct WatchmanSettingsSection: View {
    let model: WatchmanSettingsModel

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            if model.record != nil {
                if model.showsReviews {
                    WatchmanSectionLabel(text: WatchmanText.whoApproves)
                    WatchmanCaption(text: WatchmanText.whoApprovesCaption)
                    WatchmanReviewRows(docs: WatchmanReviewDoc.allCases, selection: model.review, isEnabled: model.canEdit) {
                        model.setReview($0, $1)
                    }
                }
                WatchmanMergePicker(selection: model.autoMerge, isEnabled: model.canEdit) { model.setAutoMerge($0) }
                if let checkin = model.checkinEvery {
                    WatchmanCheckinPicker(selection: checkin, isEnabled: model.canEdit) { model.setCheckinEvery($0) }
                }
                if let sessions = model.parallelSessions {
                    WatchmanSessionsPicker(selection: sessions, isEnabled: model.canEdit) { model.setParallelSessions($0) }
                }
                WatchmanGoalField(model: model, submit: { model.saveGoal() }, leave: { model.leaveGoal() })
                WatchmanSaveStatus(model: model)
                WatchmanSectionLabel(text: WatchmanSettingsText.limits)
                limits
                WatchmanSectionLabel(text: WatchmanSettingsText.learning)
                Text(model.learningLine).font(.subheadline).watchmanWell()
            } else {
                Text(model.problem ?? BoardWriteText.waitingForMac).font(.footnote).foregroundStyle(.secondary)
            }
        }
        .card(.watchman)
        .onDisappear { model.forgetSeenFailure() }
    }

    private var limits: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(model.limits) { limit in
                Text(limit.pattern).font(.subheadline.monospaced())
            }
            Text(WatchmanLimitsText.footer).font(TypeScale.meta).foregroundStyle(.secondary)
        }
        .watchmanWell()
    }
}
