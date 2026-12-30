import DesignKit
import SwiftUI
import WatchtowerCore

/// The panel's merging row: who merges for this goal; a press opens the owner's choices.
struct WatchmanMergeRow: View {
    @Bindable var model: WatchmanSessionViewModel
    /// The goal the row is about.
    let target: Int64
    let menu: WatchmanGoalMerge

    var body: some View {
        WatchmanPanelRow(mark: "→", tone: WatchmanMarks.stage(.planned).1, text: menu.text, meta: "⌄", note: menu.note) {
            model.openMergeMenu(on: target)
        }
        // A narrow panel cuts the end, which is what tells two rules apart.
        .help(menu.text)
        .disabled(model.isSavingMerge)
        .popover(item: $model.mergeMenu, arrowEdge: .bottom) { opened in
            WatchmanMergeChoices(menu: menu) { cap in
                model.mergeMenu = nil
                // Not tied to the view: the panel may close while the rule is saved.
                Task { await model.setMergeCap(cap, on: opened.id) }
            }
            .disabled(model.isSavingMerge)
            .popoverSurface()
        }
        .onDisappear { model.mergeMenu = nil }
        if let error = model.mergeError {
            WriteErrorBanner(message: error, onClose: model.dismissMergeError)
                .padding(.horizontal, Spacing.regular)
        }
    }
}

/// The open menu: one row for each rule the project allows, the goal's own ticked.
struct WatchmanMergeChoices: View {
    let menu: WatchmanGoalMerge
    let choose: (WatchmanMergeCap) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            ForEach(menu.entries) { entry in
                let mark = WatchmanMarks.choice(entry.isCurrent)
                WatchmanPanelRow(mark: mark.0, tone: mark.1, text: entry.text) { choose(entry.cap) }
                    .accessibilityAddTraits(entry.isCurrent ? .isSelected : [])
            }
        }
        .fixedSize()
        .padding(Spacing.regular)
    }
}
