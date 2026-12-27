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

/// The root of a tab's detail stack (iPhone Duo spec §2, §5): the hint in `.columns`, where the list has its own
/// column; the list itself in `.stack` (today's tab) and `.overlay` (Back from the first detail screen leads to it).
struct ColumnDetailRoot<Root: View>: View {
    @Environment(\.columnMode) private var mode

    let hint: String
    private let root: Root

    init(hint: String, @ViewBuilder root: () -> Root) {
        self.hint = hint
        self.root = root()
    }

    var body: some View {
        if mode == .columns {
            DetailHint(text: hint)
        } else {
            root
        }
    }
}

extension View {
    /// A list-column row that opens `route` (iPhone Duo spec §5): marked while its route is the tab's open detail
    /// (`selectedRow`), only in the list column (the same row in a detail screen is never marked), and given the
    /// route as its scroll id so the list can bring it back into view after a fold (`scrollToOpenedRow`). A second
    /// row for the same route on the same list passes its own `scrollID`, so the list keeps one anchor per route.
    func openedRow(_ route: some Hashable, in tab: AppTab, scrollID: AnyHashable? = nil) -> some View {
        modifier(OpenedRowModifier(route: AnyHashable(route), tab: tab, scrollID: scrollID))
    }

    /// Brings the list's row for `opened` into view when the list appears outside `.stack` (a fold or the overlay
    /// sliding in), centred (iPhone Duo spec §5). `proxy` is the list's `ScrollViewReader`.
    func scrollToOpenedRow(_ opened: AnyHashable?, proxy: ScrollViewProxy) -> some View {
        modifier(ScrollToOpenedModifier(opened: opened, proxy: proxy))
    }
}

private struct OpenedRowModifier: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.routeColumn) private var column

    let route: AnyHashable
    let tab: AppTab
    let scrollID: AnyHashable?

    func body(content: Content) -> some View {
        content
            .selectedRow(column == .list && env.navigation.isOpen(route, in: tab))
            .id(scrollID ?? route)
    }
}

private struct ScrollToOpenedModifier: ViewModifier {
    @Environment(\.columnMode) private var mode
    @Environment(\.routeColumn) private var column

    let opened: AnyHashable?
    let proxy: ScrollViewProxy

    func body(content: Content) -> some View {
        content.onAppear {
            guard mode != .stack, column == .list, let opened else { return }
            proxy.scrollTo(opened, anchor: .center)
        }
    }
}
