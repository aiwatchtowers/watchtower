import SwiftUI

/// How a tab lays out its list and the item opened from it (iPhone Duo spec §1), chosen by the tab's width alone —
/// never by size class or device model, so a hosted test at a window size and the Duo agree.
enum ColumnMode: Equatable {
    /// One stack, as on every iPhone and the Duo's outer display (< 600 pt).
    case stack
    /// The opened item full width, the list over it on demand: the Duo's inner display in portrait (600–899 pt).
    case overlay
    /// The list beside the opened item: the Duo's inner display in landscape (≥ 900 pt).
    case columns

    init(width: CGFloat) {
        if width >= PhoneMetrics.columnsMinWidth {
            self = .columns
        } else if width >= PhoneMetrics.overlayMinWidth {
            self = .overlay
        } else {
            self = .stack
        }
    }
}

/// Where a `RouteLink` sits: in a stack (it pushes) or in a tab's list column (it replaces the detail).
enum RouteColumn {
    case stack, list
}

/// What a `RouteLink` in a stack pushes: the plain route, the route as a `WorkbenchScreen` on the Workbench's
/// typed path, or, above the Inbox's first screen, the route at its place (`InboxPathSlot`).
enum RouteWrap {
    case none, workbench, inbox
}

extension EnvironmentValues {
    /// The tab's layout, published by `TabColumns`; `.stack` outside one.
    @Entry var columnMode: ColumnMode = .stack
    /// The tab a `TabColumns` lays out, for the parts inside it that act on that tab (the Show list button, a
    /// `RouteLink`); nil outside one.
    @Entry var columnTab: AppTab?
    @Entry var routeColumn: RouteColumn = .stack
    @Entry var routeWrap: RouteWrap = .none
}

/// A tab's list and the item opened from it, laid out by the tab's width (iPhone Duo spec §1, §2). The tab's path
/// stays the only truth: a change of width (a fold) re-lays the same views and leaves the path alone.
///
/// - `.stack`: `detail` alone, as it is. The caller's detail stack has the list as its root there, so this is today's
///   tab.
/// - `.overlay`: with nothing open (`hasDetail` false) the list full width; with an item open the detail full width,
///   and while `AppNavigation.listOverlay` holds the tab the list over it, `listColumn` wide, above a dimmed
///   backdrop that closes it, sliding in and out; the covered detail is hidden from accessibility meanwhile and the
///   overlay is modal. The Show list button is the detail screens' (`detailRoot(isFirst:)`): a toolbar
///   item has to be inside the detail's stack.
/// - `.columns`: the list column, a hairline, the detail.
///
/// The list is drawn with `\.routeColumn == .list`, so its `RouteLink`s replace the detail instead of pushing.
/// `hasDetail` is the detail path being non-empty (for the Workbench, `workbenchDetailPath`).
struct TabColumns<List: View, Detail: View>: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    let tab: AppTab
    let hasDetail: Bool
    private let list: List
    private let detail: Detail

    init(tab: AppTab, hasDetail: Bool, @ViewBuilder list: () -> List, @ViewBuilder detail: () -> Detail) {
        self.tab = tab
        self.hasDetail = hasDetail
        self.list = list()
        self.detail = detail()
    }

    var body: some View {
        GeometryReader { proxy in
            // The tab's whole width, its safe-area insets included: a landscape iPhone's camera inset must not move
            // the mode off the window's width the spec measures (§1).
            let mode = ColumnMode(width: proxy.size.width + proxy.safeAreaInsets.leading + proxy.safeAreaInsets.trailing)
            layout(mode)
                .environment(\.columnMode, mode)
                .environment(\.columnTab, tab)
        }
    }

    @ViewBuilder
    private func layout(_ mode: ColumnMode) -> some View {
        switch mode {
        case .stack:
            // Today's tab, untouched: no frame, no accessibility container around the stack.
            detail
        case .overlay:
            if hasDetail {
                let shown = env.navigation.listOverlay.contains(tab)
                ZStack(alignment: .leading) {
                    // Covered by the list, the detail is out of VoiceOver's reach as it is out of the finger's.
                    detailColumn.accessibilityHidden(shown)
                    // Above the detail while it slides out too: a removed ZStack child is otherwise drawn behind it.
                    if shown { overlay.zIndex(1) }
                }
                // Reduce Motion: the list appears and goes without the slide.
                .animation(reduceMotion ? nil : Motion.panel, value: shown)
            } else {
                listColumn(width: nil)
            }
        case .columns:
            HStack(spacing: 0) {
                listColumn(width: PhoneMetrics.listColumn)
                Rectangle()
                    .fill(Stroke.hairlineColor)
                    .frame(width: Stroke.hairline)
                    .ignoresSafeArea(edges: .vertical)
                    .accessibilityHidden(true)
                detailColumn
            }
        }
    }

    /// The list at `width`, or across the whole tab when nil.
    private func listColumn(width: CGFloat?) -> some View {
        list
            .environment(\.routeColumn, .list)
            .frame(width: width)
            .frame(maxWidth: width == nil ? .infinity : nil, maxHeight: .infinity)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier(TabColumnsID.list)
    }

    private var detailColumn: some View {
        detail
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier(TabColumnsID.detail)
    }

    /// The list slid over the opened item; a tap on the dimmed rest closes it.
    private var overlay: some View {
        ZStack(alignment: .leading) {
            Color.black.opacity(PhoneOpacity.backdrop)
                .ignoresSafeArea()
                .contentShape(Rectangle())
                .onTapGesture { env.navigation.listOverlay.remove(tab) }
                .accessibilityElement()
                .accessibilityLabel(TabColumnsID.closeList)
                .accessibilityAddTraits(.isButton)
                .accessibilityAction { env.navigation.listOverlay.remove(tab) }
            listColumn(width: PhoneMetrics.listColumn)
                .background(Color(.systemBackground))
        }
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isModal)
        .transition(.move(edge: .leading))
    }
}

/// `TabColumns`' accessibility names (a generic type holds no stored statics).
enum TabColumnsID {
    static let list = "tabColumns.list"
    static let detail = "tabColumns.detail"
    static let closeList = "Close list"
}

extension View {
    /// Measures the layout mode from this view's width, safe-area insets included (as `TabColumns` does), into
    /// `AppNavigation.columnMode`: its one writer. Put above the tab view, which is on screen whichever tab is
    /// selected, so a fold on the Apps tab still reaches `show()`.
    func measuresColumnMode() -> some View {
        modifier(ColumnModeMeter())
    }
}

private struct ColumnModeMeter: ViewModifier {
    @Environment(AppEnvironment.self) private var env

    func body(content: Content) -> some View {
        content.background {
            GeometryReader { proxy in
                let mode = ColumnMode(width: proxy.size.width + proxy.safeAreaInsets.leading + proxy.safeAreaInsets.trailing)
                Color.clear
                    .accessibilityHidden(true)
                    .onChange(of: mode, initial: true) { env.navigation.columnMode = mode }
            }
        }
    }
}
