import SwiftUI

/// A small capsule that turns one thing on or off (the Notifications
/// screen's **Mac** and **iPhone** chips). On is an accent capsule; off is a
/// hairline outline; mixed (a header over rows that differ) is drawn with a
/// dashed outline and turns everything on when pressed; disabled is dimmed
/// and does nothing (the thing does not exist there).
public struct ToggleChip: View {
    public enum State: Equatable, Sendable {
        case on
        case off
        case mixed
        case disabled

        /// What a press asks for: on from off or mixed, off from on (a
        /// disabled chip takes no press).
        public var turnsOn: Bool {
            self != .on
        }
    }

    let title: String
    let state: State
    /// A longer title is cut with an ellipsis; nil shows it whole.
    let maxTitleWidth: CGFloat?
    let action: () -> Void

    public init(title: String, state: State, maxTitleWidth: CGFloat? = nil, action: @escaping () -> Void) {
        self.title = title
        self.state = state
        self.maxTitleWidth = maxTitleWidth
        self.action = action
    }

    public var body: some View {
        Button(action: action) {
            label
                .padding(.horizontal, Spacing.regular)
                .padding(.vertical, Spacing.tight)
                .frame(minWidth: 52)
                .foregroundStyle(state == .on || state == .mixed ? AnyShapeStyle(.primary) : AnyShapeStyle(.secondary))
                .background(fill, in: Capsule())
                .overlay { outline }
                .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .disabled(state == .disabled)
        .opacity(state == .disabled ? 0.4 : 1)
        .accessibilityLabel(title)
        .accessibilityValue(accessibilityValue)
        .accessibilityAddTraits(state == .on ? .isSelected : [])
    }

    @ViewBuilder private var label: some View {
        let text = Text(title).font(.caption.weight(.medium)).lineLimit(1)
        if let maxTitleWidth {
            CappedWidth(maxWidth: maxTitleWidth) { text }
        } else {
            text.fixedSize()
        }
    }

    private var fill: Color {
        switch state {
        case .on: Fill.on
        case .mixed: Fill.selected
        case .off, .disabled: Color.clear
        }
    }

    @ViewBuilder private var outline: some View {
        switch state {
        case .on:
            Capsule().strokeBorder(Color.accentColor, lineWidth: Stroke.hairline * 2)
        case .mixed:
            Capsule().strokeBorder(Color.accentColor,
                                   style: StrokeStyle(lineWidth: Stroke.hairline * 2, dash: [3, 2]))
        case .off, .disabled:
            Capsule().strokeBorder(Color.secondary.opacity(ChipTint.strokeOpacity * 2), lineWidth: Stroke.hairline * 2)
        }
    }

    private var accessibilityValue: String {
        switch state {
        case .on: "On"
        case .off: "Off"
        case .mixed: "Mixed"
        case .disabled: "Not available"
        }
    }
}
