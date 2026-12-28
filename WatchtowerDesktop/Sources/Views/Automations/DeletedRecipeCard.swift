import SwiftUI
import WatchtowerCore

/// A recipe deleted on this Mac whose deletion did not reach main: its name,
/// its workbench and the decision it waits for. Nothing here runs or edits.
struct DeletedRecipeCard: View {
    let status: RecipeGitStatus
    let workbenchName: String?
    var isActing = false
    var error: String?
    let onPress: (RecipeGitStatus.Button) -> Void

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.page) {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                        Text(status.displayName)
                            .font(.title3.weight(.semibold))
                            .textSelection(.enabled)
                        Chip(text: workbenchName ?? "Workbench", color: Color.accentColor)
                    }
                    Text(RecipeGitPresentation.deletedLine)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                if let banner = RecipeGitPresentation.deletedBanner(status) {
                    RecipeGitBanner(banner: banner, isActing: isActing, error: error, onPress: onPress)
                }
            }
            .padding(Spacing.wide)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}
