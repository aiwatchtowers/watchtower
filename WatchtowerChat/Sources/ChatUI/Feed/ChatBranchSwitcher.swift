import SwiftUI
import WatchtowerDesign

/// The `‹ 2/3 ›` switcher between a message's versions (branch siblings): the main chat's row and the Watchman goal
/// chat draw it (#3014 D7b). `index` is 1-based; `onSelect` gets the 1-based index an arrow steps to.
public struct ChatBranchSwitcher: View {
    static let previousLabel = "Previous version"
    static let nextLabel = "Next version"

    public let index: Int
    public let count: Int
    /// Both arrows off (a turn is running: a select would move the branch under it).
    public let isDisabled: Bool
    public let onSelect: (Int) -> Void

    public init(index: Int, count: Int, isDisabled: Bool = false, onSelect: @escaping (Int) -> Void) {
        self.index = index
        self.count = count
        self.isDisabled = isDisabled
        self.onSelect = onSelect
    }

    /// The 1-based index `step` places from `index` (-1 = ‹, +1 = ›); nil past either end.
    public static func target(_ step: Int, from index: Int, count: Int) -> Int? {
        let next = index + step
        return (1...max(count, 1)).contains(next) ? next : nil
    }

    public var body: some View {
        HStack(spacing: Spacing.small) {
            arrow(-1, systemImage: "chevron.left", label: Self.previousLabel)
            Text("\(index)/\(count)").monospacedDigit()
            arrow(1, systemImage: "chevron.right", label: Self.nextLabel)
        }
    }

    private func arrow(_ step: Int, systemImage: String, label: String) -> some View {
        let target = Self.target(step, from: index, count: count)
        return Button { target.map(onSelect) } label: {
            Image(systemName: systemImage)
        }
        .buttonStyle(.borderless)
        .disabled(isDisabled || target == nil)
        .accessibilityLabel(label)
    }
}
