import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Home's "Waiting for you" (Home switches spec §1): the Inbox feed's
/// waiting rows as Task 6's list model words them under All
/// (`InboxListModel`), split by Go's 7-day flag into New (newest first,
/// each row with its own press) and Older (oldest first, Review only). The
/// counts are Go's: N is the sidebar badge's New count
/// (`InboxRootModel.newBadge`), M the shown folders' `waitingOlder`; Swift
/// never recomputes the cutoff and never counts the rows it lists.
struct HomeWaitingModel: Equatable {
    /// The rows each view shows unless the zone is given more height (D15).
    static let rowsShown = 5

    /// Every New row, newest first by stamp; rows without one last, ties in
    /// list order. Messages the owner's rules raise lead among the messages
    /// (`topMessagesFirst`).
    let newRows: [HomeWaitingRow]
    /// Every listed older row, oldest first; rows without a stamp last. Each press is Review.
    let olderRows: [HomeWaitingRow]
    /// N: Go's New count over the shown folders, the badge's.
    let newCount: Int
    /// M: Go's older count over the shown folders.
    let olderCount: Int
    /// "Dismiss all older than 30 days" shows: this read plans at least one
    /// proposal (`HomeDismissPlan`). The press plans again from a fresh read.
    let showsDismiss: Bool

    /// `records` are the proposals of the New approval rows
    /// (`newApprovalIDs`), read from the database: the Inbox's approve
    /// gate reads them. `calendar`'s zone formats a due reminder's time.
    @MainActor
    init(feed: Feed, records: [Int64: AgentAction], now: Date, calendar: Calendar = .current) {
        let group = Self.waitingGroup(feed, now: now, timeZone: calendar.timeZone)
        func row(_ entry: InboxListEntry, older: Bool) -> HomeWaitingRow {
            let card = feed.cards.first { $0.id == entry.cardID }
            let record = card.flatMap(InboxRowActions.actionID).flatMap { records[$0] }
            return HomeWaitingRow(
                entry: entry, press: older ? .review : Self.press(entry, card: card, record: record),
                who: Self.who(entry, card: card), age: Self.age(entry, card: card, older: older, now: now, calendar: calendar))
        }
        // Under All the group's own entries are the New rows; the fold lists the older ones.
        newRows = Self.topMessagesFirst(Self.sorted(group?.entries ?? [], newestFirst: true)).map { row($0, older: false) }
        olderRows = Self.sorted(group?.olderFold?.entries ?? [], newestFirst: false).map { row($0, older: true) }
        let root = InboxRootModel(feed: feed, platform: .mac)
        newCount = root.newBadge
        olderCount = root.badge - root.newBadge
        showsDismiss = !HomeDismissPlan.ids(feed).isEmpty
    }

    /// The rows a view shows under `cap`.
    func rows(_ view: HomeWaitingView, cap: Int) -> [HomeWaitingRow] {
        Array(all(view).prefix(cap))
    }

    /// What "N more new ›" or "N more in Inbox ›" counts: Go's count past the rows shown.
    func more(_ view: HomeWaitingView, cap: Int) -> Int {
        let count = view == .new ? newCount : olderCount
        return max(0, count - rows(view, cap: cap).count)
    }

    private func all(_ view: HomeWaitingView) -> [HomeWaitingRow] {
        view == .new ? newRows : olderRows
    }

    /// How many rows fit in `available` once `chrome` is taken: never fewer
    /// than `rowsShown` (D15), and `rowsShown` before a row has been measured.
    static func rowCap(available: CGFloat, chrome: CGFloat, rowHeight: CGFloat) -> Int {
        guard rowHeight > 0 else { return rowsShown }
        let fit = ((available - chrome) / rowHeight).rounded(.down)
        return max(rowsShown, fit.isFinite ? Int(fit) : rowsShown)
    }

    /// The proposals the approve gate needs: every New approval row's.
    static func newApprovalIDs(_ feed: Feed, now: Date, timeZone: TimeZone = .current) -> [Int64] {
        let entries = waitingGroup(feed, now: now, timeZone: timeZone)?.entries ?? []
        return entries.compactMap { entry in
            feed.cards.first { $0.id == entry.cardID && InboxCardClass($0) == .approval }.flatMap(InboxRowActions.actionID)
        }
    }

    /// Task 6's waiting group under All, every card's thread rows unfolded:
    /// Home sorts the rows by stamp, so a card's sixth row may be the newest.
    private static func waitingGroup(_ feed: Feed, now: Date, timeZone: TimeZone) -> InboxListGroup? {
        InboxListModel(feed: feed, filter: .all, platform: .mac, hidden: InboxHiddenRows(), now: now, timeZone: timeZone,
                       expanding: Set(feed.cards.map(\.id)))
            .groups.first { $0.group == .waiting }
    }

    /// By stamp, stable: rows without a stamp after every stamped row.
    private static func sorted(_ entries: [InboxListEntry], newestFirst: Bool) -> [InboxListEntry] {
        let ordered = entries.enumerated().sorted { lhs, rhs in
            switch (lhs.element.stamp, rhs.element.stamp) {
            case let (left?, right?) where left != right: newestFirst ? left > right : left < right
            case (.some, .none): true
            case (.none, .some): false
            default: lhs.offset < rhs.offset
            }
        }
        return ordered.map(\.element)
    }

    /// The raised messages first among the messages (quiet start D24, C29):
    /// they take the first places messages hold, so no approval, reminder or
    /// other row moves.
    private static func topMessagesFirst(_ entries: [InboxListEntry]) -> [InboxListEntry] {
        let messages = entries.filter(\.isMessage)
        var next = (messages.filter(\.top) + messages.filter { !$0.top }).makeIterator()
        return entries.map { $0.isMessage ? next.next() ?? $0 : $0 }
    }

    /// Who or where: a Slack draft's addressee ("→ #release-acme"), else the row's title.
    private static func who(_ entry: InboxListEntry, card: Card?) -> String? {
        guard let approval = card?.approval, approval.tool == "send_slack_message", !approval.recipient.isEmpty else {
            return nil
        }
        return "→ " + approval.recipient
    }

    /// A New due reminder's time ("16:00"); else the row's age ("25 min",
    /// "3 h", "2 d"), an Older reminder's too (spec §1: "with the age in
    /// amber"); "" without a stamp.
    @MainActor
    private static func age(_ entry: InboxListEntry, card: Card?, older: Bool, now: Date, calendar: Calendar) -> String {
        guard let stamp = entry.stamp else { return "" }
        if !older, card?.cardKind == .reminder, entry.refKey == nil { return FeedTime.string(stamp, "HH:mm", calendar) }
        return HomeAge.short(from: stamp, now: now)
    }

    /// A New row's one button, as the Inbox's own row offers it:
    /// - an approval: Approve only through the list's gate
    ///   (`InboxRowActions.approveDigest`: `canDecideInline` and the native
    ///   card's offer, STRIP-03), at the digest the feed showed; else Review;
    /// - a reminder: Done on the reminder;
    /// - a thread row (P3b): Reply while it can be replied to (the Inbox's
    ///   composer opens), else its first own press (Done, a verdict) on that
    ///   row's ref only;
    /// - anything else: Review, which opens its card.
    static func press(_ entry: InboxListEntry, card: Card?, record: AgentAction?) -> HomeWaitingPress {
        guard let card else { return .review }
        switch InboxCardClass(card) {
        case .approval:
            guard let id = InboxRowActions.actionID(card),
                  let digest = InboxRowActions.approveDigest(entry, card: card, record: record) else { return .review }
            return .approve(id: id, digest: digest)
        case .reminder where entry.refKey == nil:
            guard let id = ActionStripViewModel.reminderID(card) else { return .review }
            return .reminderDone(id: id)
        case .reminder, .other:
            break
        }
        guard let key = entry.refKey, let facts = card.refFacts.first(where: { InboxRefRowModel.key($0) == key }) else {
            return .review
        }
        let model = InboxRefRowModel(facts: facts, platform: .mac, grants: Grants(permissions: true, typing: true))
        if facts.kind == .inboxItem, model.canReply, !facts.replyWaiting { return .reply(itemID: Int(facts.id)) }
        guard let first = InboxRowActions.threadPresses(model).first,
              let request = entry.refRequest(first.verb, requestID: "") else { return .review }
        return .ref(label: first.label, request)
    }
}

/// One waiting row on Home and its button.
struct HomeWaitingRow: Equatable, Identifiable {
    let entry: InboxListEntry
    let press: HomeWaitingPress
    /// Who or where: a Slack draft's "→ #release-acme", else the row's title.
    let who: String
    /// "25 min", "3 h", "2 d"; a due reminder's "16:00"; "" without a stamp.
    let age: String

    init(entry: InboxListEntry, press: HomeWaitingPress, who: String? = nil, age: String = "") {
        self.entry = entry
        self.press = press
        self.who = who ?? entry.title
        self.age = age
    }

    var id: String { entry.id }
}

/// What a Home row's button does.
enum HomeWaitingPress: Equatable {
    /// Approve at the digest the feed showed.
    case approve(id: Int64, digest: String)
    /// Done on a reminder.
    case reminderDone(id: Int64)
    /// A thread row's own press on its ref (P3b); its request id is the writer's.
    case ref(label: String, ActRequest)
    /// Opens the card in the Inbox.
    case review
    /// Opens the Inbox on the row with its inline Reply composer.
    case reply(itemID: Int)

    var label: String {
        switch self {
        case .approve: "Approve"
        case .reminderDone: "Done"
        case let .ref(label, _): label
        case .review: "Review"
        case .reply: "Reply"
        }
    }

    /// The `inbox.act` the press is, sent as is when no Inbox view model
    /// sends it (`HomeInboxSender`); nil for a press that only opens the Inbox.
    var request: ActRequest? {
        switch self {
        case let .approve(id, digest):
            ActRequest(requestID: "", target: "a\(id)", verb: .approval,
                       params: ActParams(approvalVerb: .approve, argsSHA256: digest))
        case let .reminderDone(id):
            ActRequest(requestID: "", target: "r\(id)", verb: .ref,
                       params: ActParams(refKind: .reminder, refID: id, refVerb: .done))
        case let .ref(_, request): request
        case .review, .reply: nil
        }
    }
}

/// Where Home opens the Inbox: as the owner left it ("Inbox ›"), on All
/// ("N more new ›"), on All with the Older fold open (Older's "N more in
/// Inbox ›"), on a card's row (Review), or on a thread row with its Reply
/// composer. All but the first show All, and none of them overwrites the
/// owner's saved filter.
enum HomeInboxDestination: Equatable {
    case inbox
    case all
    case allOlder
    case card(String)
    /// Whole brief ›: a day's card with "What else happened" open.
    case brief(cardID: String)
    case reply(cardID: String, itemID: Int)
}

/// What the zone draws: the rows (nil before the first read), whether the
/// last read failed, and each row's press in flight or refused.
struct HomeWaitingState: Equatable {
    var waiting: HomeWaitingModel?
    var readFailed = false
    /// Go's sentence for a refused press, by row.
    var failures: [String: String] = [:]
    var busy: Set<String> = []
}

/// The height the grid gives the zone, the part of it that is not rows,
/// and one row's height with the spacing under it: the zone's row cap
/// (`HomeWaitingModel.rowCap`). Zero until measured, which caps at five.
struct HomeWaitingSpace: Equatable {
    var height: CGFloat = 0
    var chrome: CGFloat = 0
    var rowHeight: CGFloat = 0

    var cap: Int {
        HomeWaitingModel.rowCap(available: height, chrome: chrome, rowHeight: rowHeight)
    }
}

struct HomeWaitingZoneView: View {
    static let olderLead = "Older than 7 days, oldest first. Nothing here is sent until you approve it."

    let state: HomeWaitingState
    /// The switch's view (`HomeSwitches.waiting`) and the owner's press on it.
    let view: HomeWaitingView
    let onView: (HomeWaitingView) -> Void
    /// A row's own press (Home's center sends it).
    let onAct: (HomeWaitingRow) -> Void
    /// Where a press opens the Inbox (`HomeInboxDestination`).
    let onOpen: (HomeInboxDestination) -> Void
    let onRetry: () -> Void
    /// Older's Dismiss (`HomeInboxCenter.dismiss`): its dialog, progress and lines.
    let dismiss: HomeDismissState
    /// "Dismiss all older than 30 days" and the Retry under it: plan from a fresh read.
    let onDismiss: () -> Void
    /// The dialog's "Dismiss K", handed the plan the dialog presented, and "Cancel".
    let onConfirmDismiss: ([Int64]) -> Void
    let onCancelDismiss: () -> Void
    /// Measured on screen; a test hands its own in.
    @State private var space: HomeWaitingSpace
    @State private var zoneHeight: CGFloat = 0
    @State private var rowsHeight: CGFloat = 0

    init(
        state: HomeWaitingState,
        view: HomeWaitingView,
        onView: @escaping (HomeWaitingView) -> Void,
        onAct: @escaping (HomeWaitingRow) -> Void,
        onOpen: @escaping (HomeInboxDestination) -> Void,
        onRetry: @escaping () -> Void,
        dismiss: HomeDismissState = HomeDismissState(),
        onDismiss: @escaping () -> Void = {},
        onConfirmDismiss: @escaping ([Int64]) -> Void = { _ in },
        onCancelDismiss: @escaping () -> Void = {},
        space: HomeWaitingSpace = HomeWaitingSpace()
    ) {
        self.state = state
        self.view = view
        self.onView = onView
        self.onAct = onAct
        self.onOpen = onOpen
        self.onRetry = onRetry
        self.dismiss = dismiss
        self.onDismiss = onDismiss
        self.onConfirmDismiss = onConfirmDismiss
        self.onCancelDismiss = onCancelDismiss
        _space = State(initialValue: space)
    }

    var body: some View {
        HomeZone(title: "Waiting for you") {
            picker
        } trailing: {
            Button("Inbox ›") { onOpen(.inbox) }
        } content: {
            if state.readFailed {
                failedLine
            } else if let waiting = state.waiting {
                switch view {
                case .new: newView(waiting)
                case .older: olderView(waiting)
                }
            } else {
                // Before the first read: one quiet line (the page's spinner is the snapshot's).
                quietLine("Reading the Inbox…")
            }
        }
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { height in
            zoneHeight = height
            measure()
        }
        .confirmationDialog(
            "Dismiss \(dismiss.confirm?.count ?? 0) proposals older than 30 days?",
            isPresented: Binding(get: { dismiss.confirm != nil }, set: { if !$0 { onCancelDismiss() } }),
            titleVisibility: .visible,
            presenting: dismiss.confirm
        ) { ids in
            // The presented plan, never `dismiss.confirm`: closing the dialog clears that (#1163).
            Button("Dismiss \(ids.count)", role: .destructive) { onConfirmDismiss(ids) }
            Button("Cancel", role: .cancel, action: onCancelDismiss)
        } message: { _ in
            Text("They are rejected and nothing is sent. They leave the Inbox and Home.")
        }
    }

    /// "New · N" / "Older · M"; while the last read failed the counts hide
    /// and both segments grey out.
    private var picker: some View {
        let counts = state.readFailed ? nil : state.waiting
        return KitSegmentedPicker(
            title: "Waiting view",
            selection: Binding(get: { view }, set: { if $0 != view { onView($0) } }),
            segments: [
                KitSegment(value: HomeWaitingView.new, title: counts.map { "New · \($0.newCount)" } ?? "New",
                           isEnabled: !state.readFailed),
                KitSegment(value: HomeWaitingView.older, title: counts.map { "Older · \($0.olderCount)" } ?? "Older",
                           isEnabled: !state.readFailed)
            ])
            .controlSize(.small)
            .fixedSize()
    }

    // MARK: - Views

    @ViewBuilder
    private func newView(_ waiting: HomeWaitingModel) -> some View {
        let rows = waiting.rows(.new, cap: space.cap)
        if rows.isEmpty, waiting.newCount > 0 {
            // Go counts rows this device hides: never "All clear" under "New · N".
            moreButton("\(waiting.newCount) more in Inbox ›", .all)
        } else if rows.isEmpty {
            allClearLine
        } else {
            rowList(rows, older: false)
            let more = waiting.more(.new, cap: space.cap)
            if more > 0 { moreButton("\(more) more new ›", .all) }
        }
        if waiting.olderCount > 0 {
            (Text("\(waiting.olderCount) older than 7 days are under ") + Text("Older").bold() + Text("."))
                .font(.callout)
                .foregroundStyle(.secondary)
                .padding(.top, Spacing.small)
                .homeZoneInset()
        }
    }

    @ViewBuilder
    private func olderView(_ waiting: HomeWaitingModel) -> some View {
        let rows = waiting.rows(.older, cap: space.cap)
        if rows.isEmpty, waiting.olderCount > 0 {
            // Go counts rows this device hides: never "Nothing older" under "Older · M".
            moreButton("\(waiting.olderCount) more in Inbox ›", .allOlder)
        } else if rows.isEmpty {
            quietLine("Nothing older than 7 days.")
        } else {
            HStack(spacing: Spacing.regular) {
                Text(Self.olderLead)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.regular)
                dismissButton(waiting)
            }
            .padding(.vertical, Spacing.tight)
            .homeZoneInset()
            if dismiss.noTower {
                warningLine(TowerText.couldNotSend, retry: nil)
            } else if let line = dismissLine {
                warningLine(line, retry: onDismiss)
            }
            rowList(rows, older: true)
            let more = waiting.more(.older, cap: space.cap)
            if more > 0 { moreButton("\(more) more in Inbox ›", .allOlder) }
        }
    }

    /// The rows, measured: the grid's natural height counts five of them
    /// (`HomeWaitingRowsLayout`); the height it then gives, less the
    /// zone's other lines, over one row's pitch sets the cap.
    private func rowList(_ rows: [HomeWaitingRow], older: Bool) -> some View {
        HomeWaitingRowsLayout(floor: HomeWaitingModel.rowsShown, spacing: Spacing.tight) {
            ForEach(rows) { row in
                rowView(row, older: older)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { height in
                        if row.id == rows.first?.id { space.rowHeight = height + Spacing.tight }
                    }
            }
        }
        .clipped()
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { height in
            rowsHeight = height
            measure()
        }
    }

    /// The zone's height and what of it is not rows; the last row needs no
    /// spacing under it.
    private func measure() {
        space.height = zoneHeight
        space.chrome = max(0, zoneHeight - rowsHeight - Spacing.tight)
    }

    private func moreButton(_ title: String, _ destination: HomeInboxDestination) -> some View {
        Button(title) { onOpen(destination) }
            .buttonStyle(.kitQuiet)
            .controlSize(.small)
            .homeZoneInset()
    }

    private func quietLine(_ text: String) -> some View {
        Text(text)
            .foregroundStyle(.secondary)
            .padding(.vertical, Spacing.small)
            .homeZoneInset()
    }

    private var allClearLine: some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "checkmark")
                .foregroundStyle(Tone.success)
                .accessibilityHidden(true)
            Text("All clear — nothing waits for you.")
                .foregroundStyle(.secondary)
        }
        .padding(.vertical, Spacing.small)
        .homeZoneInset()
    }

    private var failedLine: some View {
        warningLine("Couldn't read the Inbox.", retry: onRetry)
    }

    /// "Dismiss all older than 30 days" while this read plans a proposal;
    /// "Dismissing… i of K", disabled, while a run goes.
    @ViewBuilder
    private func dismissButton(_ waiting: HomeWaitingModel) -> some View {
        if let done = dismiss.progressDone {
            Button("Dismissing… \(done) of \(dismiss.progressOf ?? done)") {}
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
                .disabled(true)
        } else if waiting.showsDismiss {
            Button("Dismiss all older than 30 days", action: onDismiss)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
    }

    /// The line under the Dismiss button: the fresh read failed, or a run
    /// left some proposals; Retry plans again either way.
    private var dismissLine: String? {
        if dismiss.readFailed { return "Couldn't read the Inbox." }
        return dismiss.resultLine
    }

    /// A warning; Retry only where pressing it again can help (`retry`).
    private func warningLine(_ text: String, retry: (() -> Void)?) -> some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "exclamationmark.triangle")
                .foregroundStyle(Tone.warning)
                .accessibilityHidden(true)
            Text(text)
                .foregroundStyle(.secondary)
            if let retry {
                Button("Retry", action: retry)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        }
        .padding(.vertical, Spacing.small)
        .homeZoneInset()
    }

    /// Who, the gist, the age (amber under Older), one bordered button.
    private func rowView(_ row: HomeWaitingRow, older: Bool) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            HStack(spacing: Spacing.regular) {
                Image(systemName: row.entry.symbol)
                    .foregroundStyle(row.entry.tint.color)
                    .accessibilityHidden(true)
                Text(row.who)
                    .fontWeight(.medium)
                    .lineLimit(1)
                    .layoutPriority(1)
                Text(row.entry.detail)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Spacer(minLength: Spacing.regular)
                Text(row.age)
                    .font(.callout)
                    .monospacedDigit()
                    .foregroundStyle(older ? AnyShapeStyle(Tone.warning) : AnyShapeStyle(HierarchicalShapeStyle.secondary))
                    .lineLimit(1)
                Button(row.press.label) { press(row) }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .disabled(state.busy.contains(row.id))
            }
            if let failure = state.failures[row.id] {
                Text(failure)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .kitRow(isSelected: false)
    }

    private func press(_ row: HomeWaitingRow) {
        switch row.press {
        case .approve, .reminderDone, .ref: onAct(row)
        case .review: onOpen(.card(row.entry.cardID))
        case let .reply(itemID): onOpen(.reply(cardID: row.entry.cardID, itemID: itemID))
        }
    }
}

/// Waiting's rows from the top. Measured with no height (the grid's
/// natural height) it is as tall as its first `floor` rows, so the rows D15
/// adds never raise the grid's row; offered a height, it takes it, and the
/// zone's cap fills it.
struct HomeWaitingRowsLayout: Layout {
    var floor: Int
    var spacing: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let sizes = subviews.map { $0.sizeThatFits(ProposedViewSize(width: proposal.width, height: nil)) }
        let counted = sizes.prefix(floor).map(\.height)
        let natural = counted.reduce(0, +) + spacing * CGFloat(max(0, counted.count - 1))
        let width = proposal.width ?? sizes.map(\.width).max() ?? 0
        return CGSize(width: width, height: max(natural, proposal.height ?? 0))
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        var y = bounds.minY
        for subview in subviews {
            let height = subview.sizeThatFits(ProposedViewSize(width: bounds.width, height: nil)).height
            subview.place(
                at: CGPoint(x: bounds.minX, y: y), anchor: .topLeading,
                proposal: ProposedViewSize(width: bounds.width, height: height))
            y += height + spacing
        }
    }
}
