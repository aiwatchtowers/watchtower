import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Home's "Waiting for you" (Inbox redesign spec §5, mockup `final.html`
/// §6): the Inbox feed's waiting rows, as Task 6's list model words and
/// orders them under All (`InboxListModel`), the first five each with its
/// primary button. Its count is the waiting group's, which is the sidebar
/// badge's (`Folder.waiting`), never re-derived here.
struct HomeWaitingModel: Equatable {
    static let rowsShown = 5

    let rows: [HomeWaitingRow]
    /// The header's number: every row that waits (folded threads too).
    let count: Int
    /// The waiting rows past the five shown ("N more ›").
    let more: Int

    /// `records` are the proposals of the shown approval rows
    /// (`shownApprovalIDs`), read from the database: the Inbox's approve
    /// gate reads them.
    init(feed: Feed, records: [Int64: AgentAction], now: Date, timeZone: TimeZone = .current) {
        let group = Self.waitingGroup(feed, now: now, timeZone: timeZone)
        // Every waiting row, the Older fold's included, until Home splits New and Older.
        let entries = group?.listedEntries ?? []
        rows = entries.prefix(Self.rowsShown).map { entry in
            let card = feed.cards.first { $0.id == entry.cardID }
            let record = card.flatMap(InboxRowActions.actionID).flatMap { records[$0] }
            return HomeWaitingRow(entry: entry, press: Self.press(entry, card: card, record: record))
        }
        count = group?.count ?? 0
        let folded = group?.folds.reduce(0) { $0 + $1.hidden } ?? 0
        more = entries.count + folded - rows.count
    }

    /// The proposals the approve gate needs: those of the approval rows
    /// among the five shown.
    static func shownApprovalIDs(_ feed: Feed, now: Date, timeZone: TimeZone = .current) -> [Int64] {
        let entries = waitingGroup(feed, now: now, timeZone: timeZone)?.listedEntries.prefix(rowsShown) ?? []
        return entries.compactMap { entry in
            feed.cards.first { $0.id == entry.cardID && InboxCardClass($0) == .approval }.flatMap(InboxRowActions.actionID)
        }
    }

    /// Task 6's waiting group under All.
    private static func waitingGroup(_ feed: Feed, now: Date, timeZone: TimeZone) -> InboxListGroup? {
        InboxListModel(feed: feed, filter: .all, platform: .mac, hidden: InboxHiddenRows(), now: now, timeZone: timeZone)
            .groups.first { $0.group == .waiting }
    }

    /// A row's one button, as the Inbox's own row offers it:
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
/// ("N more ›"), on All with the Older fold open (Older's "N more in
/// Inbox ›"), on a card's row (Review), or on a thread row with its Reply
/// composer. All but the first show All, and none of them overwrites the
/// owner's saved filter.
enum HomeInboxDestination: Equatable {
    case inbox
    case all
    case allOlder
    case card(String)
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

struct HomeWaitingZoneView: View {
    let state: HomeWaitingState
    /// A row's own press (Home's center sends it).
    let onAct: (HomeWaitingRow) -> Void
    /// Where a press opens the Inbox (`HomeInboxDestination`).
    let onOpen: (HomeInboxDestination) -> Void
    let onRetry: () -> Void

    var body: some View {
        HomeZone(title: "Waiting for you", detail: countDetail) {
            Button("Inbox ›") { onOpen(.inbox) }
        } content: {
            if state.readFailed {
                failedLine
            } else if let waiting = state.waiting {
                if waiting.rows.isEmpty {
                    allClearLine
                } else {
                    ForEach(waiting.rows) { row in
                        rowView(row, prominent: row.id == waiting.rows.first?.id)
                    }
                    if waiting.more > 0 {
                        Button("\(waiting.more) more ›") { onOpen(.all) }
                            .buttonStyle(.kitQuiet)
                            .controlSize(.small)
                            .homeZoneInset()
                    }
                }
            } else {
                // Before the first read: one quiet line (the page's spinner is the snapshot's).
                Text("Reading the Inbox…")
                    .foregroundStyle(.secondary)
                    .padding(.vertical, Spacing.small)
                    .homeZoneInset()
            }
        }
    }

    /// The count, while the rows shown are current and some wait.
    private var countDetail: String? {
        guard !state.readFailed, let count = state.waiting?.count, count > 0 else { return nil }
        return "\(count)"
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
        HStack(spacing: Spacing.regular) {
            Image(systemName: "exclamationmark.triangle")
                .foregroundStyle(Tone.warning)
                .accessibilityHidden(true)
            Text("Couldn't read the Inbox.")
                .foregroundStyle(.secondary)
            Button("Retry", action: onRetry)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .padding(.vertical, Spacing.small)
        .homeZoneInset()
    }

    private func rowView(_ row: HomeWaitingRow, prominent: Bool) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            HStack(spacing: Spacing.regular) {
                Image(systemName: row.entry.symbol)
                    .foregroundStyle(row.entry.tint.color)
                    .accessibilityHidden(true)
                Text(row.entry.title)
                    .lineLimit(1)
                    .layoutPriority(1)
                Text(row.entry.detail)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Spacer(minLength: Spacing.regular)
                Text(row.entry.meta)
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
                button(row, prominent: prominent)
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

    @ViewBuilder
    private func button(_ row: HomeWaitingRow, prominent: Bool) -> some View {
        let action = {
            switch row.press {
            case .approve, .reminderDone, .ref: onAct(row)
            case .review: onOpen(.card(row.entry.cardID))
            case let .reply(itemID): onOpen(.reply(cardID: row.entry.cardID, itemID: itemID))
            }
        }
        Group {
            if prominent {
                Button(row.press.label, action: action).buttonStyle(.kitPrimary)
            } else {
                Button(row.press.label, action: action).buttonStyle(.kitSecondary)
            }
        }
        .controlSize(.small)
        .disabled(state.busy.contains(row.id))
    }
}
