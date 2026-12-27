import SwiftUI

/// A row's link to a route (iPhone Duo spec §3), for screens that can sit in a tab's list column and shared screens
/// that also run in the Workbench's stack.
///
/// - In a stack (`\.routeColumn == .stack`, the default and every detail column): a `NavigationLink(value:)` —
///   today's push, chevron, swipe back and accessibility. The value is the route, or `WorkbenchScreen(route)` at its
///   place (`WorkbenchPathSlot`) under `\.routeWrap == .workbench`, the Workbench's typed path.
/// - In a list column (`.list`): a button that opens the route as the tab's detail (`AppNavigation.open(_:in:)`),
///   replacing what is open there and closing the list overlay. The tab is the `TabColumns`' one, else the selected
///   tab (a row is tapped on the tab on screen).
struct RouteLink<Route: Hashable, Label: View>: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.routeColumn) private var column
    @Environment(\.routeWrap) private var wrap
    @Environment(\.columnTab) private var columnTab

    private let route: Route
    private let label: Label

    init(_ route: Route, @ViewBuilder label: () -> Label) {
        self.route = route
        self.label = label()
    }

    var body: some View {
        switch column {
        case .list:
            Button {
                env.navigation.open(route, in: columnTab ?? env.navigation.tab)
            } label: {
                label
            }
        case .stack:
            if wrap == .workbench {
                workbenchLink
            } else {
                NavigationLink(value: route) { label }
            }
        }
    }

    /// The push on the Workbench's typed path. A route `WorkbenchScreen` does not name would push nothing there: a
    /// programming error, caught in debug; release keeps the plain link.
    @ViewBuilder
    private var workbenchLink: some View {
        if let screen = workbenchScreen {
            // At its place on the path: above every screen over the workbench now (`WorkbenchPathSlot`).
            let depth = env.navigation.workbenchPath.filter { !$0.isWorkbench }.count
            NavigationLink(value: WorkbenchPathSlot(screen: screen, depth: screen.isWorkbench ? 0 : depth)) { label }
        } else {
            NavigationLink(value: route) { label }
        }
    }

    private var workbenchScreen: WorkbenchScreen? {
        guard let screen = WorkbenchScreen(route) else {
            assertionFailure("RouteLink: \(Route.self) is no WorkbenchScreen")
            return nil
        }
        return screen
    }
}
