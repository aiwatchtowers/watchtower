import SwiftUI

/// The "?" of the menu's top row, the same on every tab: help with the screen beside it. `isOn` while its card is open.
public struct ScreenHelpButton: View {
    private let isOn: Bool
    private let action: () -> Void

    public init(isOn: Bool, action: @escaping () -> Void) {
        self.isOn = isOn
        self.action = action
    }

    public var body: some View {
        Button(action: action) {
            Image(systemName: "questionmark.circle")
                .foregroundStyle(isOn ? Color.accentColor : Color.secondary)
        }
        .buttonStyle(.borderless)
        .help("Help with this screen")
        .accessibilityLabel("Help with this screen")
        .accessibilityAddTraits(isOn ? .isSelected : [])
    }
}
