import SwiftUI
import WatchtowerDesign
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// A screen pushed on the Inbox tab's stack.
enum InboxRoute: Hashable {
    case folder(Int64)
    case card(String)
    /// A ref row's detail: its card and the row's key (`InboxRefRowModel.key`).
    case row(cardID: String, row: String)
    /// A past brief day from the brief's History, by date ("2026-11-27"), opened from its record.
    case briefDay(String)
    /// The outbox's Not delivered list (relay client mockup 5a), from Now's row or the Inbox's line.
    case notDelivered
}

/// What the Inbox screens read off the hub besides the feed: the `inbox` capability (nil from an older hub), the
/// hub's name, when the Mac was last seen while it is away, this phone's grants, and the time.
struct InboxInputs {
    var capability: String?
    var hubName: String
    var macAway: Date?
    var grants: Grants
    var now: Date
    /// The Mac or a server tower: the approval card's "Retry on the Mac" / "on your tower".
    var host: TowerHost = .mac
    /// The hub takes Allow always on a chat's built-in call (#2595, `builtin_always`); an older hub offers Allow only.
    var builtinAlways = false
    /// This phone may start sessions and run automations with start form values (#2683): Run Now's form needs it.
    var startSessions = false
    /// Why this phone's grant could not be read (no grant decoded): Run Now's refusal says so, not "not allowed".
    var grantProblem: String?
    /// The workspace's line at the Inbox top (AOH Task 31, UI spec §5.2): the host copying the workspace again or
    /// waiting for its key; nil outside a workspace.
    var workspaceLine: String?

    /// In a workspace the tab reads the holder side's hub (`AppEnvironment.inboxSession`): its heartbeat says
    /// whether the Inbox is on and when it was last heard; the name and the grant stay the hub on screen's, the
    /// tower the owner linked.
    @MainActor
    static func current(_ env: AppEnvironment, now: Date) -> Self {
        let snapshot = env.workbenchReplica.snapshot
        let source = env.inboxSession.workbenchReplica.snapshot.heartbeat
        let heartbeat = snapshot.heartbeat
        let grant = snapshot.grant(for: env.linkedDevice?.deviceID)
        return Self(
            // No heartbeat yet is the first fetch, not an older hub.
            capability: source == nil ? InboxCapability.on : source?.capabilities?.inbox,
            hubName: env.activeSession.hubName ?? heartbeat?.macName ?? "",
            macAway: MacReachability.of(heartbeat: source, linked: env.linkedDevice != nil, now: now).asOf,
            grants: Grants(permissions: grant?.permissionsAllowed == true, typing: grant?.typingAllowed == true),
            now: now,
            host: TowerHost(heartbeat, device: grant?.deviceID),
            builtinAlways: source?.capabilities?.builtinAlwaysOn == true,
            startSessions: StartGrant(grant).startSessionsAllowed,
            grantProblem: grantProblem(grant: grant, in: snapshot),
            workspaceLine: env.aohInboxStatusLine
        )
    }

    /// The line for a grant that did not read: only while this phone has no grant (a readable one answers for
    /// itself), naming the hub as the workbench's Automations do.
    static func grantProblem(grant: DeviceGrant?, in snapshot: WorkbenchReplicaSnapshot) -> String? {
        grant == nil ? snapshot.grantProblem?.text(snapshot.heartbeat?.macName ?? "") : nil
    }
}

enum InboxCapability {
    static let on = "on"
    /// The organization's workbench_only policy turns the Inbox off on the Mac (and the usage line with it).
    static let policyOff = "policy_off"
}

/// The screenshot tour's Inbox: its own center (a feed and press states) and inputs, and the frame's extras.
struct InboxShot {
    let center: InboxCenter
    var inputs: InboxInputs
    /// Row keys drawn swiped open, and to which side.
    var revealed: [String: HorizontalEdge] = [:]
    /// The card screen opens with its ⋯ menu up.
    var showsCardMenu = false
    /// The brief's screen opens scrolled to its History.
    var scrollsToHistory = false
}

/// The screenshot tour's overrides of Now's parts on the Inbox root: a Relay banner and term rows in place of the
/// live ones, and how far Now's clock runs ahead (the next-meeting frame).
struct NowShot {
    var banner: RelayBannerModel?
    var termRows: [NowTermRow]?
    var clockOffset: TimeInterval = 0
}

/// A card's meta line, as the card screen's header reads it (mobile Inbox mockup §1): "4 waiting · updated 6 min
/// ago" on Waiting for me, "ϟ run #12 · 2 h ago" on an automation's card, "Updated 12 min ago · living" on a living
/// one, else the source and time.
struct InboxCardRowModel: Equatable {
    let meta: String
    /// Rows that wait on the owner on a pinned card (Waiting for me); nil when none.
    let waiting: Int?

    init(_ card: InboxCardModel, now: Date) {
        let raw = card.card
        let waits = raw.refFacts.filter { $0.open && $0.waits }.count
        waiting = raw.pinned && waits > 0 ? waits : nil
        let at = Self.date(raw.stamp)
        if let waiting, let at {
            meta = InboxText.waitingSubtitle(waiting, updated: at, now: now)
        } else if raw.living, let at {
            meta = "\(InboxText.updatedAgo(at, now: now)) · \(InboxText.living)"
        } else if let run = raw.automation?.runID, run > 0, let at {
            meta = InboxText.runLine(run: Int(run), at: at, now: now)
        } else {
            meta = card.sourceLine
        }
    }

    static func date(_ stamp: String) -> Date? {
        try? Date.ISO8601FormatStyle().parse(stamp)
    }

    /// Drawn as a decision card rather than a row: an approval or a reminder.
    static func isDecision(_ card: InboxCard) -> Bool {
        card.approval != nil || card.cardKind == .approvalNative || card.cardKind == .reminder
    }
}

/// The Inbox tab (mobile Inbox spec §7, mockup §6; Inbox redesign mockup final.html §5; three tabs spec §2): the
/// root with Now merged in over the Inbox's list (`InboxRootScreen`), one pull-to-refresh that fetches both Now's
/// records and the Inbox feed, and every screen either pushes on its stack.
struct InboxTabView: View {
    @Environment(AppEnvironment.self) private var env
    private let shot: InboxShot?
    private let nowShot: NowShot?

    init(shot: InboxShot? = nil, nowShot: NowShot? = nil) {
        self.shot = shot
        self.nowShot = nowShot
    }

    private var center: InboxCenter { shot?.center ?? env.inbox }

    /// The tab in `TabColumns` (iPhone Duo spec §2): the list column is the root in its own stack; the detail is the
    /// Inbox stack, whose root is the same list in `.stack` and `.overlay` (Back leads to it) and the hint in
    /// `.columns`. A fold re-lays these views and leaves `inboxPath` alone.
    var body: some View {
        @Bindable var navigation = env.navigation
        TabColumns(tab: .inbox, hasDetail: !navigation.inboxPath.isEmpty) {
            NavigationStack { root.refreshable { await env.refresh(.pull) } }
        } detail: {
            NavigationStack(path: $navigation.inboxPath) {
                ColumnDetailRoot(hint: DetailHint.card) { root }
                    .navigationDestination(for: InboxRoute.self) { route in
                        // One screen per route (review C1): `open` replaces the route at the same depth, where SwiftUI
                        // would keep the last screen's state (a card's mark-read) under the new route.
                        InboxDestination(route: route, center: center, shot: shot)
                            .id(route)
                            .detailRoot(isFirst: navigation.inboxPath.count == 1)
                            .onAppear { navigation.noteInboxRoot(route) }
                    }
                    // A route a `RouteLink` pushed above the first screen, at its place (`InboxPathSlot`).
                    .navigationDestination(for: InboxPathSlot.self) { slot in
                        Group {
                            if let route = slot.route.base as? InboxRoute {
                                InboxDestination(route: route, center: center, shot: shot)
                                    .id(slot)
                                    .detailRoot(isFirst: false)
                            } else {
                                NowStackRouteView(route: slot.route, replica: env.workbenchReplica)
                            }
                        }
                        .environment(\.localPushScope, slot.scope)
                    }
                    .nowDestinations(replica: env.workbenchReplica)
                    // `refresh(.pull)` fetches every slice in one pass: Now's replica and the Inbox feed alike. Here,
                    // over the destinations, every pushed screen has it too, as before the columns.
                    .refreshable { await env.refresh(.pull) }
            }
            // On the detail stack, so every pushed screen's `RouteLink` pushes at its place (`InboxPathSlot`); the
            // list column keeps the plain links.
            .environment(\.routeWrap, .inbox)
        }
    }

    private var root: some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            let inputs = shot?.inputs ?? InboxInputs.current(env, now: context.date)
            InboxRootScreen(
                center: center, inputs: inputs, now: context.date.addingTimeInterval(nowShot?.clockOffset ?? 0), nowShot: nowShot,
                revealed: shot?.revealed ?? [:]
            )
        }
        .tabRoot()
        .hubSwitcher()
    }
}

/// A pushed Inbox screen, reading its inputs as the root does.
struct InboxDestination: View {
    @Environment(AppEnvironment.self) private var env
    let route: InboxRoute
    let center: InboxCenter
    let shot: InboxShot?

    var body: some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            let inputs = shot?.inputs ?? InboxInputs.current(env, now: context.date)
            switch route {
            case let .folder(id):
                InboxFolderView(center: center, folderID: id, inputs: inputs)
            case let .card(id):
                InboxCardDetailView(center: center, cardID: id, inputs: inputs, shot: shot)
                    .accessibilityIdentifier(ScreenID.inboxCard)
            case let .row(cardID, row):
                InboxRowDetailView(center: center, cardID: cardID, rowKey: row, grants: inputs.grants)
            case let .briefDay(date):
                InboxCardDetailView(
                    center: center, cardID: InboxBriefHistory.cardID(date), inputs: inputs, shot: shot, gone: InboxCardDetailView.goneLine(route)
                )
            case .notDelivered:
                NotDeliveredView(hubID: env.inboxSession.hubID).accessibilityIdentifier(ScreenID.notDelivered)
            }
        }
    }
}

extension InboxTabState {
    /// The states that draw the list (and so its menu).
    var showsList: Bool {
        switch self {
        case .ready, .macAway: true
        default: false
        }
    }
}

/// "All ▾" (mockup final.html §5): the filters and the folders (a subfolder indented), each with its number, the
/// chosen one checked.
struct InboxFilterPicker: View {
    let menu: InboxFilterMenu
    @Binding var filter: InboxListFilter

    var body: some View {
        Menu {
            Picker(selection: $filter) {
                ForEach(menu.items) { item in
                    Label(Self.title(item), systemImage: item.symbol)
                        .accessibilityLabel(Self.spokenTitle(item))
                        .tag(item.filter)
                }
            } label: {
                EmptyView()
            }
        } label: {
            Text(InboxPhoneText.filterMenuLabel(menu.items.first { $0.filter == filter }?.title ?? InboxText.filterAll))
                .font(TypeScale.rowTitle)
        }
    }

    /// "Needs approval  4", "   QA".
    static func title(_ item: InboxFilterMenu.Item) -> String {
        let indent = String(repeating: "   ", count: item.depth)
        return item.number > 0 ? "\(indent)\(item.title)  \(item.number)" : "\(indent)\(item.title)"
    }

    /// What VoiceOver reads: "Needs approval, 4 waiting", "Release acme 2.0, 2", "QA".
    static func spokenTitle(_ item: InboxFilterMenu.Item) -> String {
        guard item.number > 0 else { return item.title }
        return item.waits ? "\(item.title), \(InboxPhoneText.waitingCount(item.number))" : "\(item.title), \(item.number)"
    }
}

/// A state's centred title and line (mockup §6), from `InboxTabState.copy`.
struct InboxStateMessage: View {
    let state: InboxTabState
    let spinner: Bool

    var body: some View {
        VStack(spacing: Spacing.regular) {
            if spinner {
                ProgressView()
            }
            if case .empty = state {
                Image(systemName: "checkmark").font(.largeTitle).foregroundStyle(.secondary)
            }
            if let copy = state.copy {
                if spinner {
                    Text(copy.title).font(TypeScale.rowTitle).foregroundStyle(.secondary)
                } else {
                    Text(copy.title).font(TypeScale.screenTitle)
                }
                if !copy.body.isEmpty {
                    Text(copy.body).font(TypeScale.rowTitle).foregroundStyle(.secondary)
                }
            }
        }
        .multilineTextAlignment(.center)
        .padding(.horizontal, Spacing.wide)
        .padding(.top, Spacing.wide * 3)
        .frame(maxWidth: .infinity)
    }
}

/// The root's list (mockup final.html §5, mobile Inbox mockup §6 Mac away): the outbox's Inbox lines, then the
/// list under the chosen filter, and the line counting the cards that stayed on the Mac.
struct InboxRootList: View {
    let center: InboxCenter
    let feed: Feed
    let inputs: InboxInputs
    let filter: InboxListFilter
    var revealed: [String: HorizontalEdge] = [:]
    @AppStorage(InboxPhoneList.earlierFoldedKey) private var earlierFolded = true
    @AppStorage(InboxThreadFolds.key) private var threadFolds = ""

    var body: some View {
        // The Older fold under All (Home switches §8) is the center's `listOlderOpen`, so a fold keeps a card opened
        // from it on screen: closed on every launch, never remembered (C18); it closes again once the list has no
        // fold (another filter, or nothing older left). The folded group's `listFoldedOpen` follows the same rules.
        @Bindable var center = center
        let list = InboxPhoneList(
            feed: feed, filter: filter, hidden: center.hidden, now: inputs.now,
            expanding: InboxThreadFolds.expanding(threadFolds, feedIDs: Set(feed.cards.map(\.id))), earlierFolded: earlierFolded,
            olderOpen: center.listOlderOpen, foldedOpen: center.listFoldedOpen
        )
        VStack(alignment: .leading, spacing: 0) {
            InboxOutboxLines(center: center, macAway: inputs.macAway != nil)
            InboxListView(
                center: center, feed: feed, list: list, inputs: inputs, earlierFolded: $earlierFolded, threadFolds: $threadFolds,
                olderOpen: $center.listOlderOpen, foldedOpen: $center.listFoldedOpen, revealed: revealed
            )
            if let older = InboxListView.olderLine(feed: feed, filter: filter, hidden: center.hidden, now: inputs.now) {
                InboxFootnote(text: older)
            }
        }
        .padding(.horizontal, Spacing.small)
        // On mount too: the last older row may have left while the list was not drawn (the overlay closed).
        .onChange(of: list.hasOlderFold, initial: true) { _, hasFold in
            if !hasFold, center.listOlderOpen { center.listOlderOpen = false }
        }
        .onChange(of: list.folded == nil, initial: true) { _, gone in
            if gone, center.listFoldedOpen { center.listFoldedOpen = false }
        }
    }
}

/// The list's groups (mockup final.html §5), as the workbench's sessions list draws its sections: a caps header
/// with its count over one plate of rows; Earlier's header folds it; the hub's waiting cut line under Waiting for
/// you, whose Older fold opens in place under All; "Nothing here right now." when it lists nothing (`showsEmpty`: not under a folder's subfolders).
/// Under All, the setup line below what waits while the Inbox is not set up, and "Folded by your rules" last (quiet
/// start spec §1.4, §1.8): closed until opened, its rows thread rows with their rule as the second line. A card row
/// whose press the hub could not confirm shows Didn't confirm with Refresh in its place. Each row swipes
/// (`InboxSwipeActions`; the same presses in its context menu and to VoiceOver) and shows its last press: dimmed
/// while it goes, the refusal in its meta line; a blocked row swipes only to its way out (Refresh or its named Retry).
struct InboxListView: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.routeColumn) private var column
    let center: InboxCenter
    let feed: Feed
    let list: InboxPhoneList
    let inputs: InboxInputs
    @Binding var earlierFolded: Bool
    @Binding var threadFolds: String
    /// The Older fold's open state (All's; a folder passes a constant `false`, having no fold).
    @Binding var olderOpen: Bool
    /// The folded group's open state (All's; a folder has no such group).
    var foldedOpen: Binding<Bool> = .constant(false)
    var showsEmpty = true
    /// The tour's rows drawn swiped open, by row id.
    var revealed: [String: HorizontalEdge] = [:]
    @Environment(\.columnTab) private var columnTab

    var body: some View {
        content
    }

    @ViewBuilder
    private var content: some View {
        let models = Self.models(for: list, feed: feed, grants: inputs.grants, now: inputs.now, hidden: center.hidden)
        let parts = list.parts
        if showsEmpty, parts.isEmpty {
            InboxFootnote(text: InboxPhoneText.filterEmpty).padding(.top, Spacing.large)
        }
        ForEach(parts) { part in
            switch part {
            case let .section(section):
                self.section(section, models: models)
            case .setupLine:
                InboxSetupLine()
            case let .waitingMore(more):
                InboxFootnote(text: more)
            case let .folded(group):
                folded(group, models: models)
            }
        }
    }

    @ViewBuilder
    private func section(_ section: InboxPhoneList.Section, models: [String: InboxCardModel]) -> some View {
        if section.isFoldable {
            InboxFoldHeader(section: section) {
                withAnimation(Motion.toggle) { earlierFolded.toggle() }
            }
        } else {
            SectionHeader(section.title, count: section.count, tone: section.tone)
        }
        if !section.items.isEmpty {
            plate(section, models: models)
        }
        if section.group == .waiting, let more = list.waitingMoreLine {
            InboxFootnote(text: more)
        }
    }

    /// "▸ Folded by your rules · 11" on a plate of its own; open, its rows follow, then how many more the Mac holds.
    @ViewBuilder
    private func folded(_ group: InboxPhoneList.FoldedGroup, models: [String: InboxCardModel]) -> some View {
        VStack(spacing: 0) {
            foldButton(group.label) { foldedOpen.wrappedValue.toggle() }
            ForEach(group.rows) { row in
                CardRowDivider()
                self.row(row, models: models)
            }
        }
        .card(.plain, padding: PhoneStateRow.plateInsets)
        .padding(.top, Spacing.regular)
        .accessibilityIdentifier("inbox.folded")
        if let more = group.moreLine {
            InboxFootnote(text: more)
        }
    }

    private func plate(_ section: InboxPhoneList.Section, models: [String: InboxCardModel]) -> some View {
        VStack(spacing: 0) {
            ForEach(Array(section.items.enumerated()), id: \.element.id) { index, item in
                if index > 0 {
                    CardRowDivider()
                }
                switch item {
                case let .row(row):
                    self.row(row, models: models)
                case let .fold(fold):
                    foldButton(fold.label) {
                        let ids = Set(feed.cards.map(\.id))
                        threadFolds = InboxThreadFolds.toggled(fold.cardID, in: threadFolds, feedIDs: ids)
                    }
                case let .olderFold(fold):
                    foldButton(fold.label) { olderOpen.toggle() }
                }
            }
        }
        .card(section.group == .waiting ? .waiting : .plain, padding: PhoneStateRow.plateInsets)
    }

    /// A fold's line inside the plate ("▸ 3 more threads", "▸ Older than 7 days · 234"): blue meta text under the
    /// rows' titles, the whole row a touch target.
    private func foldButton(_ label: String, toggle: @escaping () -> Void) -> some View {
        Button(label) {
            withAnimation(Motion.toggle, toggle)
        }
        .font(TypeScale.meta)
        .foregroundStyle(PhoneTone.blue.color)
        .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
        .padding(.leading, PhoneMetrics.iconColumn + Spacing.cozy)
        .contentShape(Rectangle())
        .buttonStyle(.plain)
    }

    @ViewBuilder
    private func row(_ row: InboxPhoneRow, models: [String: InboxCardModel]) -> some View {
        // The cheap check first: the unconfirmed card only for a card row whose own press is unknown.
        if case let .card(id) = row.route, center.rowState(id) == .unknown, let card = models[id], Self.showsUnconfirmed(card.card, .unknown) {
            InboxUnconfirmedCard(center: center, card: card, framed: false)
        } else if let card = models[row.entry.cardID] {
            swipeRow(row, card)
        }
    }

    private func swipeRow(_ row: InboxPhoneRow, _ card: InboxCardModel) -> some View {
        let pressRows = InboxSwipeActions.pressRows(row.entry, card: card)
        let state = InboxSwipeActions.state(pressRows, center: center)
        // A blocked row's table swipes are off; its trailing edge (and menu) holds the way out, if it has one.
        let recovery = InboxSwipeActions.recovery(state, awaitsCard: pressRows.contains { center.awaitingFeed[$0] != nil })
        let blocked = state.isPressBusy || state == .unknown || state?.isUndelivered == true
        let leading = blocked ? [] : swipes(InboxSwipeActions.leading(row.entry, card: card), row, card)
        let trailing = blocked
            ? recovery.map { recovery in [SwipeAction(title: recovery.title, tone: .blue) { recover(recovery, rows: pressRows) }] } ?? []
            : swipes(InboxSwipeActions.trailing(row.entry, card: card), row, card)
        return SwipeRow(leading: leading, trailing: trailing, revealed: revealed[row.id]) {
            RouteLink(row.route) {
                PhoneStateRow(icon: row.icon, title: row.title, metaItems: row.metaItems(pressed: state), time: row.time, detail: row.detail)
            }
            .buttonStyle(.plain)
            .openedRow(row.route, in: .inbox)
            .opacity(state.isPressBusy ? PhoneOpacity.busy : 1)
            .contextMenu {
                ForEach(leading + trailing) { swipe in
                    Button(swipe.title, action: swipe.action)
                }
            }
        }
    }

    /// The row's table swipes as buttons.
    private func swipes(_ kinds: [InboxSwipe], _ row: InboxPhoneRow, _ card: InboxCardModel) -> [SwipeAction] {
        kinds.compactMap { kind in
            guard let press = InboxSwipeActions.press(kind, row.entry, card: card, now: inputs.now) else { return nil }
            return SwipeAction(title: InboxSwipeActions.title(kind), tone: InboxSwipeActions.tone(kind)) { run(press, card) }
        }
    }

    private func run(_ press: InboxSwipePress, _ card: InboxCardModel) {
        switch press {
        case let .open(route):
            // In the list column it replaces the open detail (iPhone Duo spec §3); in a stack it pushes.
            if column == .list {
                env.navigation.open(route, in: .inbox)
            } else {
                env.navigation.inboxPath.append(route)
            }
        case let .reply(row):
            // On the tab's host (`TabSheet.reply`), so a fold keeps the sheet and its text.
            env.navigation.present(.reply(ReplyRequest(center: center, cardID: card.id, row: row)), in: columnTab ?? env.navigation.tab)
        case let .send(build):
            Task { await center.press(build) }
        }
    }

    private func recover(_ recovery: InboxRowRecovery, rows: [String]) {
        switch recovery {
        case .refresh: Task { await center.refresh(rows: rows) }
        case let .retry(_, retry): Task { await center.retry(retry) }
        }
    }

    /// One card model per card the list draws, built once per render. Blocks are not decoded: a row draws no
    /// unsupported banner, and only a press reads them.
    static func models(
        for list: InboxPhoneList, feed: Feed, grants: Grants, now: Date, hidden: InboxHiddenRows
    ) -> [String: InboxCardModel] {
        let ids = Set(list.sections.flatMap(\.items).compactMap { item -> String? in
            if case let .row(row) = item { return row.entry.cardID }
            return nil
        } + (list.folded?.rows.map(\.entry.cardID) ?? []))
        var models: [String: InboxCardModel] = [:]
        for card in feed.cards where ids.contains(card.id) && models[card.id] == nil {
            models[card.id] = InboxCardModel(card: card, platform: .phone, grants: grants, blocksReadable: true, now: now, hidden: hidden)
        }
        return models
    }

    /// Didn't confirm (with Refresh) for a press on the card itself (Run now) the hub could not confirm, `state`
    /// being the card id's. A decision pressed on that same id (a native approval `a<id>`, a reminder) keeps its row:
    /// its decision card shows Didn't confirm with Refresh. A recipe's artifact is decided through `a<id>`, so an
    /// unknown on its own `o<id>` is its Run now's — and so is one on a recipe card an older tower sent without a
    /// proposal id (no decision target at all: nothing but Run now can be pressed on it).
    static func showsUnconfirmed(_ card: InboxCard, _ state: InboxRowState?) -> Bool {
        state == .unknown && !(InboxCardRowModel.isDecision(card) && InboxApprovalModel.target(of: card) == card.id)
    }

    /// "42 older cards are on your Mac." under All (the root's), Needs approval or a folder (its own); none under
    /// Waiting for me, which is no folder.
    static func olderLine(feed: Feed, filter: InboxListFilter, hidden: InboxHiddenRows, now: Date) -> String? {
        let folderID: Int64? = switch filter {
        case .all: InboxRootModel(feed: feed, platform: .phone).rootFolderID
        case .needsApproval: feed.folders.first { $0.kind == .approvals }?.id
        case let .folder(id): id
        case .waitingForMe: nil
        }
        return folderID.flatMap { InboxFolderModel(feed: feed, folderID: $0, platform: .phone, hidden: hidden, now: now).olderLine }
    }
}

extension InboxRowState? {
    /// A press on its way.
    var isPressBusy: Bool {
        if case .busy? = self { return true }
        return false
    }
}

/// Earlier's header (mockup final.html §5 "EARLIER ▸ 9"): the caps title, and the count with the fold arrow; a tap
/// opens or closes the group.
struct InboxFoldHeader: View {
    let section: InboxPhoneList.Section
    let toggle: () -> Void

    var body: some View {
        Button(action: toggle) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Text(SectionHeader.displayText(section.title, style: .caps))
                    .tracking(Tracking.caps)
                    .foregroundStyle(section.tone.color)
                Spacer(minLength: Spacing.regular)
                Text(InboxPhoneText.earlierFold(section.count, isFolded: section.isFolded))
                    .monospacedDigit()
                    .fontWeight(.medium)
                    .foregroundStyle(.secondary)
            }
            .font(TypeScale.capsHeader)
            .padding(SectionHeader.insets)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(SectionHeader.spokenLabel(section.title, count: section.count))
        .accessibilityAddTraits(.isHeader)
    }
}

/// An owner folder as a flat row: its icon, title, own count and a chevron (a folder's subfolders, mockup §1).
struct InboxFolderLink: View {
    let row: InboxFolderRow

    var body: some View {
        RouteLink(InboxRoute.folder(row.folder.id)) {
            FlatRow(icon: .symbol(row.folder.icon.isEmpty ? "folder" : row.folder.icon, tone: .secondary), title: row.folder.title) {
                EmptyView()
            } trailing: {
                InboxCount(number: row.count, waits: row.waiting > 0)
            }
        }
        .buttonStyle(.plain)
        .openedRow(InboxRoute.folder(row.folder.id), in: .inbox)
    }
}

/// A count and the chevron: orange only for what waits on the owner.
struct InboxCount: View {
    let number: Int
    let waits: Bool

    var body: some View {
        HStack(spacing: Spacing.compact) {
            if number > 0 {
                Text("\(number)")
                    .font(TypeScale.time)
                    .foregroundStyle(waits ? PhoneTone.waitingForYou.color : Color.secondary)
            }
            Image(systemName: "chevron.right").font(.footnote).foregroundStyle(.tertiary).accessibilityHidden(true)
        }
    }
}

/// A line under a list: "42 older cards are on your Mac."
struct InboxFootnote: View {
    let text: String

    var body: some View {
        Text(text)
            .font(TypeScale.meta)
            .foregroundStyle(.secondary)
            .padding(RowInsets.flat)
    }
}

/// A card whose press the hub could not confirm (mockup §6 Didn't confirm): it is never sent again; Refresh
/// forgets that card's own press (Run now, `refreshRows`) — no other row's — and reads the Inbox once more.
struct InboxUnconfirmedCard: View {
    let center: InboxCenter
    let card: InboxCardModel
    /// On its own card; false inside a list's plate, which is the card.
    var framed = true

    /// The rows its Refresh forgets: the card's own press (Run now) alone.
    static func refreshRows(_ card: InboxCard) -> [String] {
        [card.id]
    }

    var body: some View {
        let content = VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(InboxPhoneText.runNowTitle(card.card.automation?.name ?? card.title)).font(TypeScale.rowEmphasis)
            Text(card.sourceLine).font(TypeScale.meta).foregroundStyle(.secondary)
            Text(InboxText.didntConfirmPhone).font(TypeScale.rowTitle).foregroundStyle(PhoneTone.red.color)
            Button(InboxText.refresh) { Task { await center.refresh(rows: Self.refreshRows(card.card)) } }
                .buttonStyle(PhoneArtifactButtonStyle(primary: false))
                .padding(.top, Spacing.compact)
        }
        if framed {
            content.card().padding(.vertical, Spacing.compact)
        } else {
            content.frame(maxWidth: .infinity, alignment: .leading).padding(PhoneStateRow.insets)
        }
    }
}

/// The outbox's Inbox lines (mockup §6 Mac away): the presses waiting to go, which apply when the hub wakes, and
/// the ones it never got, which open the Not delivered list.
struct InboxOutboxLines: View {
    let center: InboxCenter
    /// Waiting to send shows while the hub is away; a press to an awake hub shows on its own row.
    let macAway: Bool

    var body: some View {
        let model = center.outbox
        if macAway, let waiting = model.waitingTitle {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(waiting).font(TypeScale.rowEmphasis)
                Text(model.waitingLine).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            .card()
            .padding(.top, Spacing.regular)
        }
        if let title = model.undeliveredTitle {
            RouteLink(InboxRoute.notDelivered) {
                HStack(spacing: Spacing.medium) {
                    Text(title).font(TypeScale.rowTitle).foregroundStyle(PhoneTone.red.color)
                    Spacer(minLength: Spacing.medium)
                    Image(systemName: "chevron.right").font(.footnote).foregroundStyle(.tertiary).accessibilityHidden(true)
                }
                .frame(minHeight: PhoneMetrics.minTouch)
                .contentShape(Rectangle())
                .card(padding: EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium))
            }
            .buttonStyle(.plain)
            .openedRow(InboxRoute.notDelivered, in: .inbox)
            .padding(.top, Spacing.regular)
        }
    }
}

/// The Inbox's outbox lines: "Waiting to send · 2" with what they are ("Done · Approve") and when they apply,
/// and "Not delivered · 1".
struct InboxOutboxModel: Equatable {
    var waitingTitle: String?
    var waitingLine = ""
    var undeliveredTitle: String?
}

extension InboxOutboxModel {
    init(queued: [PendingAction], undelivered: [PendingAction], hubName: String) {
        waitingTitle = queued.isEmpty ? nil : InboxPhoneText.waitingToSend(queued.count)
        let verbs = queued.compactMap { InboxPhoneText.verb(of: $0.action.params) }
        waitingLine = InboxPhoneText.appliesWhenAwake(verbs: verbs, hub: hubName)
        undeliveredTitle = undelivered.isEmpty ? nil : InboxPhoneText.notDeliveredCount(undelivered.count)
    }
}

/// A card's block document as the phone reads it.
enum InboxCardDocument {
    static func decode(_ card: InboxCard) -> ArtifactDecodeResult {
        ArtifactDocument.decode(card.blocks)
    }

    /// The card's blocks draw here: none (a markdown card), or a document this build reads.
    static func readable(_ card: InboxCard) -> Bool {
        switch decode(card) {
        case .none, .document: true
        case .unsupported, .unreadable: false
        }
    }
}

/// A press's partial success (`InboxCenter.notice`): "Allowed once — the rule was not saved: …", with Close.
struct InboxNoticeLine: View {
    let center: InboxCenter

    var body: some View {
        if let notice = center.notice {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Label(notice, systemImage: "exclamationmark.triangle.fill")
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.regular)
                Button(TuneText.close) { center.dismissNotice() }
                    .font(TypeScale.meta)
            }
            .padding(.vertical, Spacing.small)
            .accessibilityIdentifier("inbox.notice")
        }
    }
}
