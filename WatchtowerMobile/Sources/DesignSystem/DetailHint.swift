import SwiftUI

/// The detail column with nothing open (iPhone Duo spec §5): one centred secondary line — "Pick a card",
/// "Pick a chat", "Pick a workbench", "Pick a session". Nothing opens by itself. It is the detail stack's root and
/// shows only in `.columns`; it has no bar.
struct DetailHint: View {
    let text: String

    init(text: String) {
        self.text = text
    }

    var body: some View {
        Text(text)
            .font(TypeScale.rowTitle)
            .foregroundStyle(.secondary)
            .multilineTextAlignment(.center)
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Color(.systemBackground))
            .toolbar(.hidden, for: .navigationBar)
    }

    static let card = "Pick a card"
    static let chat = "Pick a chat"
    static let workbench = "Pick a workbench"
    static let session = "Pick a session"
}

extension View {
    /// A screen on a tab's detail stack (iPhone Duo spec §1, §5). In `.columns` the first one, while it is the only
    /// screen (`isFirst`), has no Back (and so no swipe back): there is no Back to the hint; screens above it keep
    /// theirs. In `.stack` and `.overlay` Back stays on every screen — it leads to the list, the stack's root there.
    /// In `.overlay` every detail screen carries the leading "Show list" button that slides the tab's list over it:
    /// the toolbar item has to be on a screen inside the detail's stack, `TabColumns` cannot reach in.
    func detailRoot(isFirst: Bool) -> some View {
        modifier(DetailRootModifier(isFirst: isFirst))
    }

    /// A list row that opened the detail (`AppNavigation.isOpen(_:in:)`), marked in `.columns` and `.overlay` with
    /// the kit's selected fill and the selected trait. In `.stack` the detail covers the list, so nothing is marked.
    func selectedRow(_ isSelected: Bool) -> some View {
        modifier(SelectedRowModifier(isSelected: isSelected))
    }
}

private struct DetailRootModifier: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnMode) private var mode
    @Environment(\.columnTab) private var tab

    let isFirst: Bool

    func body(content: Content) -> some View {
        content
            .navigationBarBackButtonHidden(mode == .columns && isFirst)
            .toolbar {
                if mode == .overlay, let tab {
                    ToolbarItem(placement: .topBarLeading) {
                        Button(Self.showList, systemImage: "sidebar.left") {
                            env.navigation.listOverlay.insert(tab)
                        }
                    }
                }
            }
    }

    static let showList = "Show list"
}

private struct SelectedRowModifier: ViewModifier {
    @Environment(\.columnMode) private var mode

    let isSelected: Bool

    func body(content: Content) -> some View {
        let marked = isSelected && mode != .stack
        content
            .background(marked ? Fill.selected : .clear, in: RoundedRectangle(cornerRadius: Radius.row))
            .accessibilityAddTraits(marked ? .isSelected : [])
    }
}
