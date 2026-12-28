import SwiftUI
import WatchtowerCore

/// A banner of an automation's card: its title, its text and its buttons in
/// one row, or stacked when the card is narrow; under it, why the last press
/// failed.
struct RecipeGitBanner: View {
    let banner: CardBanner
    /// A press on this recipe is under way: its buttons wait.
    var isActing = false
    var error: String?
    let onPress: (RecipeGitStatus.Button) -> Void

    /// **Compare…** has no panel to open yet.
    private var buttons: [RecipeGitStatus.Button] { banner.buttons.filter { $0 != .compare } }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.cozy) {
                    icon
                    title.fixedSize()
                    text.frame(minWidth: 240, idealWidth: 240, maxWidth: .infinity, alignment: .leading)
                    buttonRow
                }
                HStack(alignment: .firstTextBaseline, spacing: Spacing.cozy) {
                    icon
                    VStack(alignment: .leading, spacing: Spacing.small) {
                        title.fixedSize(horizontal: false, vertical: true)
                        text
                        buttonRow
                    }
                    Spacer(minLength: 0)
                }
            }
            if let error {
                Label(error, systemImage: "xmark.octagon")
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
        }
        .padding(Spacing.cozy)
        .card()
    }

    private var icon: some View {
        Image(systemName: banner.isConfirmation ? "checkmark.shield" : "exclamationmark.triangle")
            .foregroundStyle(Tone.warning)
    }

    private var title: some View {
        Text(banner.title).font(.callout.weight(.semibold))
    }

    private var text: some View {
        Text(banner.text)
            .font(.callout)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
            .help(banner.tooltip)
    }

    private var buttonRow: some View {
        HStack(spacing: Spacing.regular) {
            if isActing { ProgressView().controlSize(.small) }
            ForEach(buttons, id: \.self) { button in
                Button(button.title) { onPress(button) }
                    .buttonStyle(.kitSecondary)
                    .disabled(isActing)
            }
        }
        .controlSize(.small)
        .fixedSize()
    }
}
