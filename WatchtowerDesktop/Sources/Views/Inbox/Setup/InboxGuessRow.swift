import SwiftUI
import WatchtowerInterface

/// One "is this important?" of the setup: whom or what, why it is asked, and
/// the two answers. **Important** pressed again takes the mark off; **Not
/// really** drops the guess from this setup, so the row leaves.
struct InboxGuessRow: View {
    let guess: InboxGuess
    let isImportant: Bool
    /// true Important, false Not really, nil no mark.
    let onMark: (Bool?) -> Void // swiftlint:disable:this discouraged_optional_boolean

    var body: some View {
        HStack(spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(Self.title(guess)).fontWeight(.semibold)
                Text(Self.reason(guess)).foregroundStyle(.secondary)
            }
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            Button(isImportant ? "Important ✓" : "Important") { onMark(isImportant ? nil : true) }
                .buttonStyle(.kitSecondary)
                .overlay {
                    if isImportant {
                        RoundedRectangle(cornerRadius: Radius.control)
                            .strokeBorder(Color.accentColor, lineWidth: Stroke.selection)
                            .allowsHitTesting(false)
                    }
                }
                .accessibilityAddTraits(isImportant ? .isSelected : [])
            Button("Not really") { onMark(false) }
                .buttonStyle(KitQuietButtonStyle(label: .secondary))
        }
        .padding(.vertical, Spacing.compact)
        .accessibilityElement(children: .contain)
        .accessibilityLabel(Self.title(guess))
    }

    static func title(_ guess: InboxGuess) -> String {
        switch guess.kind {
        case "channel": guess.name.hasPrefix("#") ? guess.name : "#\(guess.name)"
        case "project": "Project \(guess.name)"
        default: guess.name
        }
    }

    /// Go counts from 2 on, so there is no singular.
    static func reason(_ guess: InboxGuess) -> String {
        switch guess.kind {
        case "channel": "You were mentioned \(guess.count) times"
        case "project": "\(guess.count) open tickets are assigned to you"
        default: "You answered them \(guess.count) times"
        }
    }
}
