import SwiftUI

/// The one sign of Watchman on the phone (#3675): a white shield on purple. It stands wherever a session is
/// Watchman's, so purple is never the only mark ("Ready to check" is purple too).
struct WatchmanShield: View {
    static let symbol = "shield.lefthalf.filled"

    let size: CGFloat

    init(size: CGFloat) {
        self.size = size
    }

    var body: some View {
        Image(systemName: Self.symbol)
            .resizable()
            .scaledToFit()
            .foregroundStyle(.white)
            .frame(width: size / 2, height: size / 2)
            .frame(width: size, height: size)
            .background(PhoneTone.purple.color, in: Circle())
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(WatchmanPhoneText.watchmanAccessibility)
            .accessibilityAddTraits(.isImage)
    }
}

/// The shield as a header button's face: purple on a purple tint, at a round header button's size.
struct WatchmanShieldFace: View {
    var body: some View {
        Image(systemName: WatchmanShield.symbol)
            .foregroundStyle(PhoneTone.purple.color)
            .frame(width: PhoneMetrics.addButton, height: PhoneMetrics.addButton)
            .background(PhoneTone.purple.color.opacity(ChipTint.fillOpacity), in: Circle())
            .frame(minWidth: PhoneMetrics.minTouch, minHeight: PhoneMetrics.minTouch)
            .contentShape(Rectangle())
    }
}

/// Watchman's panel: a tinted, edged card in purple; green once the goal is reached.
struct WatchmanPanel<Content: View>: View {
    let tone: PhoneTone
    let padding: EdgeInsets
    let content: Content

    init(tone: PhoneTone = .purple, padding: EdgeInsets = Card.padding, @ViewBuilder content: () -> Content) {
        self.tone = tone
        self.padding = padding
        self.content = content()
    }

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Card.radius, style: .continuous)
        content
            .padding(padding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(tone.color.opacity(ChipTint.fillOpacity), in: shape)
            .overlay(shape.strokeBorder(tone.color.opacity(ChipTint.strokeOpacity), lineWidth: Stroke.hairline))
    }
}
