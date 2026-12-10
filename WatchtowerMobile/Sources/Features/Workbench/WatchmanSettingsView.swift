import SwiftUI
import WatchtowerKit

/// The Watchman section behind the gear (watchman-settings mockup 4): who merges and the goal save on the edit;
/// limits and learning are read-only here.
struct WatchmanSettingsView: View {
    let model: WatchmanSettingsModel

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                if model.record != nil {
                    WatchmanMergePicker(selection: model.autoMerge, isEnabled: model.canEdit) { model.setAutoMerge($0) }
                    WatchmanGoalField(model: model) { model.saveGoal() }
                    WatchmanSaveStatus(model: model)
                    Text(WatchmanSettingsText.limits).font(TypeScale.sectionHeader)
                    limits
                    Text(WatchmanSettingsText.learning).font(TypeScale.sectionHeader)
                    Text(model.learningLine).font(.subheadline).watchmanWell()
                } else {
                    Text(model.problem ?? BoardWriteText.waitingForMac).font(.footnote).foregroundStyle(.secondary)
                }
            }
            .card(.watchman)
            .padding(Spacing.large)
        }
        .scrollDismissesKeyboard(.interactively)
        .background(Color(.systemBackground))
        .navigationTitle(WatchmanSettingsText.sectionTitle)
        .navigationBarTitleDisplayMode(.inline)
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
