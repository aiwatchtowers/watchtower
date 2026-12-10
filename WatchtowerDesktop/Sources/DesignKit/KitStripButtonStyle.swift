import SwiftUI

/// A button or a menu of the session strip at one fixed width, drawn like a
/// `KitStripToggle` alone in its `.segmentCapsule()`: a neutral capsule, or
/// with `tint` a coloured one (Watchman's, while it has the session). Set
/// it on a menu under `.menuStyle(.button)`.
public struct KitStripButtonStyle: ButtonStyle {
    let width: CGFloat
    let tint: Color?
    @Environment(\.isEnabled) private var isEnabled

    public init(width: CGFloat, tint: Color? = nil) {
        self.width = width
        self.tint = tint
    }

    public func makeBody(configuration: Configuration) -> some View {
        let shape = RoundedRectangle(cornerRadius: Radius.row, style: .continuous)
        return configuration.label
            .font(.system(size: 13, weight: tint == nil ? .medium : .semibold))
            .foregroundStyle(tint ?? Color.secondary)
            .lineLimit(1)
            .padding(.horizontal, Spacing.small)
            .frame(width: width, height: 26)
            .background(tint?.opacity(ChipTint.fillOpacity) ?? SegmentCapsule.fill, in: shape)
            .overlay {
                shape.strokeBorder(tint?.opacity(ChipTint.strokeOpacity) ?? Stroke.hairlineColor, lineWidth: Stroke.hairline)
            }
            .contentShape(shape)
            .opacity(configuration.isPressed ? 0.7 : isEnabled ? 1 : 0.5)
    }
}

extension ButtonStyle where Self == KitStripButtonStyle {
    public static func kitStrip(width: CGFloat, tint: Color? = nil) -> KitStripButtonStyle {
        KitStripButtonStyle(width: width, tint: tint)
    }
}
