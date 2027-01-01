import SwiftUI

struct WorkbenchRoute: Hashable {
    let id: Int64
}

struct BoardTargetRoute: Hashable {
    let id: Int64
}

/// The Workbench tab, level 1 (spec §4.2): one card per workbench with its
/// folder, branch, waiting count, session-state counts and board progress.
/// Read-only. Owns the tab's replica observation; every level below reads
/// the same model, so it survives navigation.
///
/// On the Duo's inner display the tab is two columns or the list over the opened screen (iPhone Duo spec §2): the
/// list column's stack holds the list and at most the workbench (`workbenchListPath`), the detail column's stack the
/// rest (`workbenchDetailPath`). In `.stack` it is one stack over the whole `workbenchPath`, as on every iPhone.
struct WorkbenchListView: View {
    @Environment(AppEnvironment.self) private var env

    private var replica: WorkbenchReplicaModel { env.workbenchReplica }

    /// The workbench the path opened, its first screen: the left column's in two columns.
    private var openedWorkbenchID: Int64? {
        if case let .workbench(route)? = env.navigation.workbenchPath.first { return route.id }
        return nil
    }

    var body: some View {
        @Bindable var navigation = env.navigation
        return TabColumns(tab: .workbench, hasDetail: !navigation.workbenchDetailPath.isEmpty) {
            NavigationStack(path: WorkbenchPathSlot.binding($navigation.workbenchListPath)) {
                root.workbenchDestinations()
            }
        } detail: {
            WorkbenchDetailColumn { root }
        }
        // The path is typed: every `RouteLink` on the tab pushes its route as a `WorkbenchScreen`.
        .environment(\.routeWrap, .workbench)
        // Always on screen while the tab is: the opened workbench's close results land on top even while a target
        // covers its list (`closeQueue`).
        .closeQueue(workbenchID: openedWorkbenchID, replica: replica)
    }

    /// The tab's root: the list with its header row.
    private var root: some View {
        content
            .tabRoot()
            .hubSwitcher()
    }

    @ViewBuilder
    private var content: some View {
        let workbenches = replica.snapshot.orderedWorkbenches
        if workbenches.isEmpty {
            // The switcher stays reachable over an empty hub.
            VStack(alignment: .leading, spacing: 0) {
                header.padding(.horizontal, Spacing.large)
                ContentUnavailableView(
                    "No workbenches yet",
                    systemImage: "hammer",
                    description: Text("Your tower's workbenches show up here.")
                )
            }
        } else {
            ScrollView {
                LazyVStack(alignment: .leading, spacing: Spacing.regular) {
                    header
                    SectionHeader(workbenches.count == 1 ? "1 folder on your tower" : "\(workbenches.count) folders on your tower", style: .title)
                    ForEach(workbenches) { workbench in
                        RouteLink(WorkbenchRoute(id: workbench.id)) {
                            WorkbenchCardView(card: WorkbenchCardModel(workbench))
                        }
                        .buttonStyle(.plain)
                    }
                    Text("Workbenches are folders bound on the tower. New ones are added there.")
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, Spacing.small)
                }
                .padding(.horizontal, Spacing.large)
                .padding(.bottom, Spacing.large)
            }
            .background(Color(.systemBackground))
            .refreshable { await env.refresh(.pull) }
        }
    }

    /// The header row: the hub switcher chip (#1782), asleep by the clock alone, and next to it how old the
    /// data is when the tower's updates stopped (#1873).
    private var header: some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            TabHeaderRow(now: context.date, showsFreshness: true)
        }
        .padding(.top, RowInsets.flat.top)
    }
}

/// The Workbench's detail column (iPhone Duo spec §2, §5). In `.stack` the tab's one stack, with the list as its
/// root. In two columns a stack over `workbenchDetailPath` whose root is the hint — "Pick a workbench" until the list
/// column holds one, then "Pick a session" — and whose first screen has no Back while it is the only one.
private struct WorkbenchDetailColumn<Root: View>: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnMode) private var mode

    @ViewBuilder let root: Root

    var body: some View {
        @Bindable var navigation = env.navigation
        if mode == .stack {
            NavigationStack(path: WorkbenchPathSlot.binding($navigation.workbenchPath)) {
                root.workbenchDestinations()
            }
        } else {
            NavigationStack(path: WorkbenchPathSlot.binding($navigation.workbenchDetailPath)) {
                DetailHint(text: navigation.workbenchListPath.isEmpty ? DetailHint.workbench : DetailHint.session)
                    .workbenchDestinations(detail: navigation.workbenchDetailPath.count)
            }
        }
    }
}

extension View {
    /// Every screen of the Workbench's typed path (iPhone Duo spec §4). `detail` is the depth of the detail column's
    /// stack when these are its destinations: its first screen is then a `detailRoot`, with no Back to the hint in
    /// `.columns` while it is the only one.
    /// Each screen keys its local pushes by its place on the path (`WorkbenchPathSlot.scope`).
    /// `.id(slot)`: one screen put in another's place at the same depth (session A by session B, ask A by ask B) is
    /// a new screen with its own state, not A's view showing B (final review C1, as `InboxDestination`).
    func workbenchDestinations(detail: Int? = nil) -> some View {
        navigationDestination(for: WorkbenchPathSlot.self) { slot in
            if let detail {
                WorkbenchScreenView(screen: slot.screen)
                    .id(slot)
                    .detailRoot(isFirst: detail == 1)
                    .environment(\.localPushScope, slot.scope)
            } else {
                WorkbenchScreenView(screen: slot.screen)
                    .id(slot)
                    .environment(\.localPushScope, slot.scope)
            }
        }
    }
}

/// One screen of the Workbench's path.
struct WorkbenchScreenView: View {
    @Environment(AppEnvironment.self) private var env

    let screen: WorkbenchScreen

    var body: some View {
        let replica = env.workbenchReplica
        switch screen {
        case let .workbench(route):
            WorkbenchView(replica: replica, writer: env.boardWriter, workbenchID: route.id, onPath: true)
        case let .target(route):
            BoardTargetDetailView(replica: replica, writer: env.boardWriter, targetID: route.id)
        case let .session(route):
            SessionScreen(replica: replica, sessionID: route.id, store: env.store, requester: env.chatRequests)
        case let .sessionChat(route):
            SessionChatView(
                replica: replica, route: route, store: env.store, requester: env.chatRequests,
                recordConfirm: env.recordConfirm
            )
        case let .ask(route):
            AskView(replica: replica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: route.id)
        case let .setup(workbenchID):
            ProjectSetupScreen(replica: replica, workbenchID: workbenchID)
        }
    }
}

/// One workbench as a card (design pass spec W1–W3): the name and its pills,
/// the folder and the branch, then compact session counts with the board's
/// progress.
struct WorkbenchCardView: View {
    let card: WorkbenchCardModel

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                Text(card.name).font(TypeScale.rowEmphasis).lineLimit(1)
                Spacer(minLength: Spacing.regular)
                ForEach(card.pills) { pill in
                    Pill(text: pill.text, tone: pill.tone, style: pill.tone == .secondary ? .neutral : .tinted)
                }
                Image(systemName: "chevron.right")
                    .font(TypeScale.meta.weight(.semibold))
                    .foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
            }
            HStack(spacing: Spacing.compact) {
                Text(card.folder)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                if let branch = card.branch {
                    Pill(text: branch, style: .neutral, monospaced: true)
                }
            }
            // Wraps at large Dynamic Type instead of squeezing (Phases 1–2
            // review). The bar and its text are one item, so the bar stays
            // centred on the text.
            FlowRow(spacing: Spacing.regular) {
                ForEach(card.stateCounts) { count in
                    HStack(spacing: Spacing.small) {
                        SessionDot(tone: count.tone, isRing: count.isRing, size: PhoneMetrics.macDot)
                        Text("\(count.amount)").font(TypeScale.time).foregroundStyle(.secondary)
                    }
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel(count.text)
                }
                HStack(spacing: Spacing.compact) {
                    if let progress = card.progress {
                        ThinProgressBar(value: progress, tone: card.progressTone).frame(width: 64)
                    }
                    Text(card.doneLine).font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
        }
        .card()
    }
}
