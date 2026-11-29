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

    @MainActor
    static func current(_ env: AppEnvironment, now: Date) -> Self {
        let snapshot = env.workbenchReplica.snapshot
        let heartbeat = snapshot.heartbeat
        let grant = snapshot.grant(for: env.linkedDevice?.deviceID)
        return Self(
            // No heartbeat yet is the first fetch, not an older hub.
            capability: heartbeat == nil ? InboxCapability.on : heartbeat?.capabilities?.inbox,
            hubName: env.activeSession.hubName ?? heartbeat?.macName ?? "",
            macAway: env.macReachability(now: now).asOf,
            grants: Grants(permissions: grant?.permissionsAllowed == true, typing: grant?.typingAllowed == true),
            now: now,
            host: TowerHost(heartbeat, device: grant?.deviceID)
        )
    }
}

enum InboxCapability {
    static let on = "on"
}

/// The screenshot tour's Inbox: its own center (a feed and press states) and inputs, and the frame's extras.
struct InboxShot {
    let center: InboxCenter
    var inputs: InboxInputs
    /// Row keys drawn swiped open, and to which side.
    var revealed: [String: HorizontalEdge] = [:]
    /// The card screen opens with its ⋯ menu up.
    var showsCardMenu = false
}

/// One card as a list row (mockup §1): the unread dot, the title (unread keeps its weight), the meta line —
/// "4 waiting · updated 6 min ago" on Waiting for me, "ϟ run #12 · 2 h ago" on an automation's card, "Updated 12 min
/// ago · living" on a living one, else the source and time — the preview in a folder, and the orange count of rows
/// that wait.
struct InboxCardRowModel: Equatable {
    let id: String
    let title: String
    let meta: String
    let preview: String?
    let unread: Bool
    /// Rows that wait on the owner (orange); nil when none.
    let waiting: Int?

    init(_ card: InboxCardModel, now: Date, showsPreview: Bool) {
        id = card.id
        title = card.title
        unread = card.showsUnreadDot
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
        preview = showsPreview && !card.preview.isEmpty ? card.preview : nil
    }

    static func date(_ stamp: String) -> Date? {
        try? Date.ISO8601FormatStyle().parse(stamp)
    }

    /// Drawn as a decision card rather than a row: an approval or a reminder.
    static func isDecision(_ card: InboxCard) -> Bool {
        card.approval != nil || card.cardKind == .approvalNative || card.cardKind == .reminder
    }
}

/// The Inbox tab (mobile Inbox spec §7, mockups §1 and §6): the hub's state, then the root — Needs approval as a
/// waiting card while it holds something, the owner's folders as flat rows, and the root's own entries in the
/// Mac's order.
struct InboxTabView: View {
    @Environment(AppEnvironment.self) private var env
    private let shot: InboxShot?

    init(shot: InboxShot? = nil) {
        self.shot = shot
    }

    private var center: InboxCenter { shot?.center ?? env.inbox }

    var body: some View {
        @Bindable var navigation = env.navigation
        NavigationStack(path: $navigation.inboxPath) {
            TimelineView(.periodic(from: .now, by: 30)) { context in
                let inputs = shot?.inputs ?? InboxInputs.current(env, now: context.date)
                InboxRootScreen(center: center, inputs: inputs)
            }
            .navigationTitle(InboxPhoneText.tabTitle)
            .hubSwitcher()
            .navigationDestination(for: InboxRoute.self) { route in
                InboxDestination(route: route, center: center, shot: shot)
            }
            .navigationDestination(for: NowRoute.self) { _ in NotDeliveredView() }
            .refreshable { await env.refresh(.pull) }
        }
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
            case let .row(cardID, row):
                InboxRowDetailView(center: center, cardID: cardID, rowKey: row, grants: inputs.grants)
            }
        }
    }
}

/// The root over one state (mockup §6): loading, empty, an older hub, the organization's policy, or the list
/// with the "All ▾" menu trailing the title (Inbox redesign mockup final.html §5).
struct InboxRootScreen: View {
    let center: InboxCenter
    let inputs: InboxInputs
    @State private var filter: InboxListFilter = .all

    var body: some View {
        let state = InboxTabState.resolve(
            capability: inputs.capability, fetched: center.fetched, feed: center.feed, hubName: TowerText.label(inputs.hubName),
            macAway: inputs.macAway
        )
        let menu = center.feed.map { InboxFilterMenu(feed: $0, hidden: center.hidden, now: inputs.now) }
        let shown = menu?.shown(filter) ?? .all
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                HubSwitcherChip(now: inputs.now).padding(.horizontal, Spacing.large)
                if case let .macAway(_, asOf) = state {
                    // The cards stay as of the hub's last publish (mockup §6 Mac away).
                    Text(InboxPhoneText.asOf(LastSeen.phrase(asOf, now: inputs.now)))
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, Spacing.large)
                }
                switch state {
                case .ready, .macAway:
                    if let feed = center.feed {
                        InboxRootList(center: center, feed: feed, inputs: inputs, filter: shown)
                    }
                case .loading:
                    InboxStateMessage(state: state, spinner: true)
                default:
                    InboxStateMessage(state: state, spinner: false)
                }
            }
            .padding(.bottom, Spacing.large)
        }
        .toolbar {
            if let menu, state.showsList {
                ToolbarItem(placement: .topBarTrailing) {
                    InboxFilterPicker(menu: menu, filter: Binding { shown } set: { filter = $0 })
                }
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
                    Label(Self.title(item), systemImage: item.symbol).tag(item.filter)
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
    @AppStorage(InboxPhoneList.earlierFoldedKey) private var earlierFolded = true
    @AppStorage(InboxThreadFolds.key) private var threadFolds = ""

    var body: some View {
        let list = InboxPhoneList(
            feed: feed, filter: filter, hidden: center.hidden, now: inputs.now,
            expanding: InboxThreadFolds.expanding(threadFolds, feedIDs: Set(feed.cards.map(\.id))), earlierFolded: earlierFolded
        )
        VStack(alignment: .leading, spacing: 0) {
            InboxOutboxLines(center: center, macAway: inputs.macAway != nil)
            if list.sections.isEmpty, list.waitingMoreLine == nil {
                InboxFootnote(text: InboxPhoneText.filterEmpty).padding(.top, Spacing.large)
            }
            InboxListView(center: center, feed: feed, list: list, inputs: inputs, earlierFolded: $earlierFolded, threadFolds: $threadFolds)
            if let older = InboxListView.olderLine(feed: feed, filter: filter, hidden: center.hidden, now: inputs.now) {
                InboxFootnote(text: older)
            }
        }
        .padding(.horizontal, Spacing.small)
    }
}

/// The list's groups (mockup final.html §5), as the workbench's sessions list draws its sections: a caps header
/// with its count over one plate of rows; Earlier's header folds it; the hub's waiting cut line under Waiting for
/// you. A row whose press the hub could not confirm shows Didn't confirm with Refresh in its place.
struct InboxListView: View {
    let center: InboxCenter
    let feed: Feed
    let list: InboxPhoneList
    let inputs: InboxInputs
    @Binding var earlierFolded: Bool
    @Binding var threadFolds: String

    var body: some View {
        ForEach(list.sections) { section in
            if section.isFoldable {
                InboxFoldHeader(section: section) {
                    withAnimation(Motion.toggle) { earlierFolded.toggle() }
                }
            } else {
                SectionHeader(section.title, count: section.count, tone: section.tone)
            }
            if !section.items.isEmpty {
                plate(section)
            }
            if section.group == .waiting, let more = list.waitingMoreLine {
                InboxFootnote(text: more)
            }
        }
        if !list.sections.contains(where: { $0.group == .waiting }), let more = list.waitingMoreLine {
            InboxFootnote(text: more)
        }
    }

    private func plate(_ section: InboxPhoneList.Section) -> some View {
        VStack(spacing: 0) {
            ForEach(Array(section.items.enumerated()), id: \.element.id) { index, item in
                if index > 0 {
                    CardRowDivider()
                }
                switch item {
                case let .row(row):
                    self.row(row)
                case let .fold(fold):
                    Button(fold.label) {
                        let ids = Set(feed.cards.map(\.id))
                        withAnimation(Motion.toggle) { threadFolds = InboxThreadFolds.toggled(fold.cardID, in: threadFolds, feedIDs: ids) }
                    }
                    .font(TypeScale.meta)
                    .foregroundStyle(PhoneTone.blue.color)
                    .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
                    .padding(.leading, PhoneMetrics.iconColumn + Spacing.cozy)
                    .contentShape(Rectangle())
                    .buttonStyle(.plain)
                }
            }
        }
        .card(section.group == .waiting ? .waiting : .plain, padding: PhoneStateRow.plateInsets)
    }

    @ViewBuilder
    private func row(_ row: InboxPhoneRow) -> some View {
        if case let .card(id) = row.route, center.rowState(id) == .unknown, let card = model(id) {
            InboxUnconfirmedCard(center: center, card: card, framed: false)
        } else {
            NavigationLink(value: row.route) {
                PhoneStateRow(icon: row.icon, title: row.title, metaItems: row.metaItems, time: row.time, detail: row.detail)
            }
            .buttonStyle(.plain)
        }
    }

    private func model(_ id: String) -> InboxCardModel? {
        feed.cards.first { $0.id == id }.map { card in
            InboxCardModel(
                card: card, platform: .phone, grants: inputs.grants, blocksReadable: InboxCardDocument.readable(card), now: inputs.now,
                hidden: center.hidden
            )
        }
    }

    /// "42 older cards are on your Mac." under All (the root's) or a folder (its own); none under the other filters.
    static func olderLine(feed: Feed, filter: InboxListFilter, hidden: InboxHiddenRows, now: Date) -> String? {
        let folderID: Int64? = switch filter {
        case .all: InboxRootModel(feed: feed, platform: .phone).rootFolderID
        case let .folder(id): id
        case .needsApproval, .waitingForMe: nil
        }
        return folderID.flatMap { InboxFolderModel(feed: feed, folderID: $0, platform: .phone, hidden: hidden, now: now).olderLine }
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
        NavigationLink(value: InboxRoute.folder(row.folder.id)) {
            FlatRow(icon: .symbol(row.folder.icon.isEmpty ? "folder" : row.folder.icon, tone: .secondary), title: row.folder.title) {
                EmptyView()
            } trailing: {
                InboxCount(number: row.count, waits: row.waiting > 0)
            }
        }
        .buttonStyle(.plain)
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

/// Cards in a list: a decision card for an approval or a reminder, "Didn't confirm" with Refresh for one whose
/// press the hub could not confirm, else a flat row that opens the card.
struct InboxCardList: View {
    let center: InboxCenter
    let cards: [InboxCardModel]
    let inputs: InboxInputs
    let showsPreview: Bool

    var body: some View {
        ForEach(cards, id: \.id) { card in
            if center.rowState(card.id) == .unknown, !InboxCardRowModel.isDecision(card.card) {
                InboxUnconfirmedCard(center: center, card: card)
            } else if InboxCardRowModel.isDecision(card.card) {
                InboxApprovalCard(center: center, card: card, inputs: inputs)
                    .padding(.vertical, Spacing.compact)
            } else {
                NavigationLink(value: InboxRoute.card(card.id)) {
                    InboxCardRow(row: InboxCardRowModel(card, now: inputs.now, showsPreview: showsPreview))
                }
                .buttonStyle(.plain)
            }
        }
    }
}

/// A flat card row (mockup §1).
struct InboxCardRow: View {
    let row: InboxCardRowModel

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.cozy) {
            Circle()
                .fill(row.unread ? PhoneTone.blue.color : Color.clear)
                .frame(width: IconSize.stateDot, height: IconSize.stateDot)
                .frame(width: PhoneMetrics.iconColumn)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(row.title).font(TypeScale.rowTitle).lineLimit(2)
                Text(row.meta).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(1)
                if let preview = row.preview {
                    Text(preview).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(2)
                }
            }
            Spacer(minLength: Spacing.regular)
            InboxCount(number: row.waiting ?? 0, waits: row.waiting != nil)
        }
        .padding(RowInsets.flat)
        .frame(minHeight: PhoneMetrics.minTouch)
        .contentShape(Rectangle())
        .accessibilityElement(children: .combine)
    }
}

/// A card whose press the hub could not confirm (mockup §6 Didn't confirm): it is never sent again; Refresh
/// reads the Inbox once more.
struct InboxUnconfirmedCard: View {
    let center: InboxCenter
    let card: InboxCardModel
    /// On its own card; false inside a list's plate, which is the card.
    var framed = true

    var body: some View {
        let content = VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(InboxPhoneText.runNowTitle(card.card.automation?.name ?? card.title)).font(TypeScale.rowEmphasis)
            Text(card.sourceLine).font(TypeScale.meta).foregroundStyle(.secondary)
            Text(InboxText.didntConfirmPhone).font(TypeScale.rowTitle).foregroundStyle(PhoneTone.red.color)
            Button(InboxText.refresh) { Task { await center.refresh() } }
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
            NavigationLink(value: NowRoute.notDelivered) {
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
