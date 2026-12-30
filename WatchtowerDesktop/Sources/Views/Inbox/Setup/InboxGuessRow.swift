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

    /// The least the name and the reason get beside the buttons; in a narrower
    /// pane the buttons go under them.
    private static let wordsWidth: CGFloat = 150

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Spacing.medium) {
                words.frame(idealWidth: Self.wordsWidth, maxWidth: .infinity, alignment: .leading)
                buttons
            }
            VStack(alignment: .leading, spacing: Spacing.compact) {
                words.frame(maxWidth: .infinity, alignment: .leading)
                buttons
            }
        }
        .padding(.vertical, Spacing.compact)
        .accessibilityElement(children: .contain)
        .accessibilityLabel(Self.title(guess))
    }

    private var words: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(Self.title(guess)).fontWeight(.semibold)
            Text(Self.reason(guess)).foregroundStyle(.secondary)
        }
        .fixedSize(horizontal: false, vertical: true)
    }

    private var buttons: some View {
        HStack(spacing: Spacing.medium) {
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
        .fixedSize()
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
