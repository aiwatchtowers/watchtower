import AppKit
import SwiftUI
import WatchtowerCore

/// A merge that waits for the owner, in the journal's Waiting for you
/// (#3058; the project console's card, moved): its line, the merge command
/// of a task with no PR, and Open PR, I merged it / Check again, Settle
/// anyway, Copy. Its buttons go through `WatchmanJournalViewModel.merged`
/// (`watchman.merged`); a failure shows on this card (`mergeError`). With
/// every workbench in the journal, a meta line names the card's workbench.
struct WatchmanMergeCard: View {
    let model: WatchmanJournalViewModel
    let merge: WatchmanOwnerMerge
    /// The PR page from the checkout's `origin` (`WorkbenchesViewModel.pullRequestURL`), when the card has no URL.
    var pullRequestURL: (_ folder: String, _ number: Int) -> URL? = { _, _ in nil }

    static let openPRTitle = "Open PR"
    static let mergedTitle = "I merged it"
    static let checkAgainTitle = "Check again"
    static let settleTitle = "Settle anyway"
    static let copyTitle = "Copy"

    var body: some View {
        let text = OrchestratorMergeCardText(merge)
        VStack(alignment: .leading, spacing: Spacing.regular) {
            if model.mergesNameTheirWorkbench {
                Text(Self.workbenchLine(merge)).font(.caption).foregroundStyle(.secondary)
            }
            Text(text.line).font(.callout).fixedSize(horizontal: false, vertical: true)
            if let command = text.command {
                Text(command)
                    .font(.caption.monospaced())
                    .textSelection(.enabled)
                    .padding(Spacing.regular)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .card()
            }
            if !text.buttons.isEmpty {
                HStack(spacing: Spacing.regular) {
                    ForEach(Array(text.buttons.enumerated()), id: \.offset) { _, button in
                        self.button(button, command: text.command)
                    }
                }
            }
            if let error = model.mergeError, error.itemID == merge.itemID {
                WatchmanJournalNotice(icon: "exclamationmark.triangle.fill", tone: Tone.warning, text: error.line)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    /// The card's workbench, as the scope menu names it: "#id" without a name.
    static func workbenchLine(_ merge: WatchmanOwnerMerge) -> String {
        merge.workbenchName.isEmpty ? "#\(merge.workbenchID)" : merge.workbenchName
    }

    @ViewBuilder private func button(_ button: OrchestratorMergeCardText.Button, command: String?) -> some View {
        switch button {
        case .openPR(let number):
            if let url = OrchestratorMergeCardText.prURL(merge.card) ?? pullRequestURL(merge.folder, number) {
                Link(Self.openPRTitle, destination: url).buttonStyle(.kitSecondary)
            }
        case .iMergedIt:
            Button(Self.mergedTitle) { press(anyway: false) }.buttonStyle(.kitSecondary)
        case .checkAgain:
            Button(Self.checkAgainTitle) { press(anyway: false) }.buttonStyle(.kitSecondary)
        case .settleAnyway:
            Button(Self.settleTitle) { press(anyway: true) }.buttonStyle(.kitQuiet)
        case .copy:
            Button(Self.copyTitle) {
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(command ?? "", forType: .string)
            }
            .buttonStyle(.kitQuiet)
        }
    }

    private func press(anyway: Bool) {
        let id = merge.itemID
        Task { await model.merged(itemID: id, anyway: anyway) }
    }
}
