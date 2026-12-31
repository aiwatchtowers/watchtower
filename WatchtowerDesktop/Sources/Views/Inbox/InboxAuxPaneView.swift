import GRDB
import SwiftUI
import WatchtowerCore

/// The reaction cheat sheet, Learned Rules or Assistant Profile in the
/// reading pane, under a title with a close button back to the card.
struct InboxAuxPaneView: View {
    let pane: InboxAuxPane
    let cheatSheet: ReactionCheatSheetView?
    let learnedRulesDB: DatabasePool?
    /// The Inbox rules' tower, and the setup that is read again after a removal.
    var inboxRulesTower: (any InboxSetupTower)?
    var setup: InboxSetupViewModel?
    let profile: SecretaryProfileViewModel?
    let onClose: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Text(pane.title).font(.headline)
                Spacer()
                Button(action: onClose) { Image(systemName: "xmark") }
                    .buttonStyle(.kitIcon(isOn: false))
                    .help("Close")
                    .accessibilityLabel("Close")
            }
            .padding(.horizontal, Spacing.medium)
            .padding(.vertical, Spacing.regular)
            content
        }
    }

    @ViewBuilder
    private var content: some View {
        switch pane {
        case .reactionCommands:
            if let cheatSheet {
                ScrollView {
                    cheatSheet.padding(Spacing.medium)
                }
            } else {
                unavailable
            }
        case .learnedRules:
            if let learnedRulesDB {
                InboxLearnedRulesView(db: learnedRulesDB, tower: inboxRulesTower) { [setup] in await setup?.load() }
            } else {
                unavailable
            }
        case .profile:
            if let profile {
                SecretaryProfileView(vm: profile)
            } else {
                unavailable
            }
        }
    }

    private var unavailable: some View {
        Text("Database unavailable")
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}
