import SwiftUI
import WatchtowerCore

/// What a tab's empty state reads from `AppState`, as values and closures —
/// `AppState.emptyStateContext` builds it, tests pass their own, so the tab
/// empty states stay free of `@Environment(AppState.self)`.
struct EmptyStateContext {
    var readiness: (ReadinessFeature) -> Readiness? = { _ in nil }
    /// The live sync line (`SyncProgress.summary`) while a sync runs.
    var syncLine: String?
    var briefingHour = 8
    var turnOnError: (String) -> String? = { _ in nil }
    var isTurningOn: (String) -> Bool = { _ in false }
    /// Turn on, Connect and Open Settings; a tab's own action is the tab's.
    var perform: (EmptyStateAction) -> Void = { _ in }
    /// A tab whose module is not set up draws `ModuleNotSetUpView`, one whose
    /// module was removed `ModuleRemovedView`; nil, or
    /// a module nothing is known about yet, keeps the empty state below.
    var modules: ModuleStateStore?

    /// Before `AppState` hands a real one in: no readiness line, no
    /// state-gated button.
    static let neutral = Self()
}

/// `FeatureEmptyState` for one sidebar tab (or one Inbox list): its copy
/// (`EmptyStateCopyTable`), its feature's readiness and Turn on state from the
/// context, the tab's own action, and what the tab keeps inside (`extra`).
struct TabEmptyState<Extra: View>: View {
    /// The `EmptyStateCopyTable` key: a `SidebarDestination.rawValue` or an
    /// `InboxLegacyList.emptyCopyKey`.
    let copyKey: String
    /// Replaces the row's icon; nil keeps it.
    let icon: String?
    /// An Inbox owner folder's title for its `{folder}` (`inboxFolder`).
    var folderTitle = ""
    let context: EmptyStateContext
    let onTabAction: () -> Void
    let extra: Extra

    /// No defaulted closure ahead of `extra` on purpose: a trailing
    /// `{ if … }` would otherwise bind to `onTabAction` (it type-checks as a
    /// Void closure) and silently drop the tab's content.
    init(_ destination: SidebarDestination, context: EmptyStateContext, @ViewBuilder extra: () -> Extra) {
        self.init(destination, context: context, onTabAction: {}, extra: extra)
    }

    init(
        _ destination: SidebarDestination,
        context: EmptyStateContext,
        onTabAction: @escaping () -> Void,
        @ViewBuilder extra: () -> Extra
    ) {
        self.init(copyKey: destination.rawValue, context: context, onTabAction: onTabAction, extra: extra)
    }

    init(
        copyKey: String,
        icon: String? = nil,
        folderTitle: String = "",
        context: EmptyStateContext,
        onTabAction: @escaping () -> Void = {},
        @ViewBuilder extra: () -> Extra
    ) {
        self.copyKey = copyKey
        self.icon = icon
        self.folderTitle = folderTitle
        self.context = context
        self.onTabAction = onTabAction
        self.extra = extra()
    }

    var body: some View {
        if let copy = shownCopy, let modules = context.modules, let module = moduleNotSetUp {
            VStack(spacing: Spacing.medium) {
                ModuleNotSetUpView(row: module, store: modules, size: .full, icon: copy.icon)
                // The tab's own content offers to connect or turn on, which
                // the organization does not allow for a closed module.
                if modules.presence(module.id) == .notSetUp { extra }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .padding()
        } else if let modules = context.modules, let module, modules.presence(module.id) == .removed {
            ModuleRemovedView(row: module, store: modules, place: .tab)
                .padding(Spacing.medium)
                .card()
                .frame(maxWidth: PaneWidth.narrowPage)
                .padding()
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else if let copy = shownCopy {
            let readiness = copy.feature.flatMap(context.readiness)
            let featureID = copy.feature.flatMap { feature in
                FeatureReadiness.turnOnFeatureID(
                    for: feature, readiness: readiness,
                    digestsTurnOnFailed: ReadinessFeature.digests.featureID.flatMap(context.turnOnError) != nil)
            }
            FeatureEmptyState(
                copy: copy,
                readiness: readiness,
                syncLine: context.syncLine,
                turnOnError: featureID.flatMap(context.turnOnError),
                isTurningOn: featureID.map(context.isTurningOn) ?? false,
                turnOnFeatureID: featureID,
                onAction: { action in
                    if case .tabAction = action {
                        onTabAction()
                    } else {
                        context.perform(action)
                    }
                },
                extra: { extra }
            )
        } else {
            extra
        }
    }

    private var module: ModuleRow? { ModuleTable.row(tab: copyKey) }

    /// The tab's module while it is not set up or closed by the organization.
    /// "Getting ready", used but empty and unknown keep the empty state.
    private var moduleNotSetUp: ModuleRow? {
        guard let row = module, let presence = context.modules?.presence(row.id),
              presence == .notSetUp || presence == .closedByOrganization else { return nil }
        return row
    }

    private var shownCopy: EmptyStateCopy? {
        guard let copy = EmptyStateCopyTable.copy(
            for: copyKey, briefingHour: context.briefingHour, folderTitle: folderTitle
        ) else { return nil }
        guard let icon else { return copy }
        return EmptyStateCopy(icon: icon, title: copy.title, landsHere: copy.landsHere, feature: copy.feature,
                              primaryAction: copy.primaryAction)
    }
}

extension TabEmptyState where Extra == EmptyView {
    init(_ destination: SidebarDestination, context: EmptyStateContext) {
        self.init(destination, context: context) { EmptyView() }
    }

    init(copyKey: String, icon: String? = nil, context: EmptyStateContext) {
        self.init(copyKey: copyKey, icon: icon, context: context) { EmptyView() }
    }
}

/// For a tab whose own "nothing here" is news while its feature has content
/// (no blockers, nothing upcoming): that view while the feature is `.ready`,
/// the shared empty state otherwise.
struct ContentAwareEmptyState<Own: View>: View {
    let destination: SidebarDestination
    let context: EmptyStateContext
    let own: Own

    init(_ destination: SidebarDestination, context: EmptyStateContext, @ViewBuilder own: () -> Own) {
        self.destination = destination
        self.context = context
        self.own = own()
    }

    var body: some View {
        if hasContent {
            own
        } else {
            TabEmptyState(destination, context: context)
        }
    }

    private var hasContent: Bool {
        let copy = EmptyStateCopyTable.copy(for: destination.rawValue, briefingHour: 8)
        guard let feature = copy?.feature else { return false }
        return context.readiness(feature) == .ready
    }
}
