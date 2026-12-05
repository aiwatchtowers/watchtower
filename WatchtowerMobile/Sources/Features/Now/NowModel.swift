import Foundation
import WatchtowerKit

/// The Now tab (spec §5.5, mockup 1; #1785): the Mac status chip, the outbox's
/// Waiting to send and Not delivered (relay client mockup 5a), then Waiting for
/// you across every workbench — only what waits for the owner's decision: open
/// asks with their answer line (`NowAnswer`), pending permission requests and
/// failed sessions this phone can continue (`SessionInputModel.waitsToContinue`,
/// in their red failed look), newest first, 20 shown —, then Working (live
/// working sessions with timers), then Ended (sessions that stopped, finished
/// or failed in the last 24 h, unless they wait above, an open ask of theirs
/// already shows or the owner marked them seen on this phone). The next
/// meeting is `NextMeetingCardModel` (Calendar).
struct NowModel {
    static let waitingLimit = 20
    /// A stopped, finished or failed session shows under Ended this long
    /// after its state changed.
    static let endedSessionWindow: TimeInterval = 24 * 3_600
    static let endedTitle = "Ended"
    static let seenTitle = "Seen"
    /// The Ended header's action: every row shown is marked seen.
    static let clearTitle = "Clear"
    static let emptyWaitingText = "Nothing is waiting for you"

    let mac: MacReachability
    let chip: MacStatusChipModel
    let waitingForYou: [NowWaitingRow]
    /// Rows past the first 20.
    let waitingMore: Int
    /// "Nothing is waiting for you" when nothing is.
    let emptyText: String?
    let working: [NowWorkingRow]
    /// Ended sessions not marked seen, newest first.
    let ended: [NowWaitingRow]
    let waitingHeaderTone = PhoneTone.waitingForYou
    /// Waiting to send and Not delivered; nil when neither shows.
    let outbox: NowOutboxRows?

    /// `backlog`: the session's outbox state (`OutboxBacklog`). Waiting to send and Not delivered take their rows
    /// and counts from the snapshot's own `pending` rows, so they always agree with each other; the parked row
    /// takes the parked mark and the `sent` count from the backlog, which needs no keys to read. `macName`: the
    /// hub on screen (`NowHubName.of`, the banner's rule). `seenEnded`: the ended rows the owner marked seen on
    /// this phone (`NowEndedSeenStore`). `answering`: an answer to the ask is being written to the outbox right
    /// now (`AskAnswerer.isSending`), before its row exists. `typing`: whether this phone may type into the hub's
    /// sessions, which makes a live failed session wait for Continue.
    init(
        snapshot: WorkbenchReplicaSnapshot,
        linked: Bool,
        now: Date,
        backlog: OutboxBacklog = .empty,
        macName: String = "",
        calendar: Calendar = .current,
        seenEnded: Set<NowEndedKey> = [],
        typing: PhoneTyping = .off,
        answering: (Int64) -> Bool = { _ in false }
    ) {
        outbox = NowOutboxRows(
            lastFlushStopped: backlog.lastFlushStopped, queued: OutboxItem.rows(snapshot.pending, .queued),
            undelivered: OutboxItem.rows(snapshot.pending, .undelivered), snapshot: snapshot, now: now, calendar: calendar,
            parked: backlog.parked.map { NowParkedRow(macName: macName, sent: $0.sent) })
        mac = .of(heartbeat: snapshot.heartbeat?.updatedAt, linked: linked, now: now)
        chip = MacStatusChipModel(macName: snapshot.heartbeat?.macName ?? "", state: mac.chipState(linked: linked), now: now)
        let openAsks = snapshot.openAsks()
        let online = mac == .online
        let asks: [NowWaitingRow] = openAsks.map { ask in
            let answer = NowAnswer.of(
                ask, pending: snapshot.pending, flushStopped: backlog.lastFlushStopped, macOnline: online,
                writing: answering(ask.id), overlay: snapshot.answerOverlay(ask.id))
            return NowWaitingRow(ask, snapshot: snapshot, now: now, answer: answer)
        }
        let requests: [NowWaitingRow] = snapshot.pendingPermissions.map { NowWaitingRow($0, snapshot: snapshot, now: now) }
        let toContinue = snapshot.sessionsToContinue(typing: typing)
        let continues: [NowWaitingRow] = toContinue.map { NowWaitingRow(ended: $0, snapshot: snapshot, now: now) }
        let all = (asks + requests + continues).sorted(by: NowWaitingRow.newestFirst)
        waitingForYou = Array(all.prefix(Self.waitingLimit))
        waitingMore = max(0, all.count - Self.waitingLimit)
        emptyText = all.isEmpty ? Self.emptyWaitingText : nil
        // One row per thing (ask #622): an ended session with an open ask shows as that ask only.
        let shown = Set(openAsks.compactMap(\.sessionID)).union(toContinue.map(\.id))
        ended = snapshot.sessions
            .filter { [.stopped, .finished, .failed].contains($0.stateKind) && !shown.contains($0.id) }
            .map { NowWaitingRow(ended: $0, snapshot: snapshot, now: now) }
            .filter { now.timeIntervalSince($0.at) <= Self.endedSessionWindow }
            .filter { row in row.endedKey.map { !seenEnded.contains($0) } ?? true }
            .sorted(by: NowWaitingRow.newestFirst)
        let asOf = mac.asOf
        working = snapshot.sessions
            .filter { $0.live && [.working, .running].contains($0.stateKind) }
            .sorted { $0.lastActiveAt != $1.lastActiveAt ? $0.lastActiveAt > $1.lastActiveAt : $0.id < $1.id }
            .map { NowWorkingRow($0, snapshot: snapshot, asOf: asOf, now: now) }
    }

    /// How many things wait for the owner's decision in `snapshot`: its open asks, pending permission requests and
    /// failed sessions to continue, exactly the rows of Waiting for you (the ones past the first 20 too), without
    /// building the screen: the badges' count (`WorkbenchReplicaSnapshot.waitingCount(typing:)`).
    static func waitingCount(in snapshot: WorkbenchReplicaSnapshot, typing: PhoneTyping = .off) -> Int {
        snapshot.waitingCount(typing: typing)
    }

    /// What the Ended header's **Clear** marks seen: exactly the Ended rows shown.
    var endedKeys: [NowEndedKey] {
        ended.compactMap(\.endedKey)
    }

    /// The header's count, equal to `waitingCount(in:)` of the snapshot; nil when nothing waits.
    var waitingCount: Int? {
        let total = waitingForYou.count + waitingMore
        return total > 0 ? total : nil
    }

    var toneUses: [ToneUse] {
        [chip.toneUse, ToneUse(element: "waiting header", tone: waitingHeaderTone, role: .waiting)]
            + waitingForYou.flatMap { [$0.toneUse] + $0.answer.toneUses(row: "\($0.id)") }
            + working.map { ToneUse(element: "working session \($0.id) dot", tone: .green, role: .session(isWaiting: false)) }
            + ended.map(\.toneUse)
            + (outbox?.toneUses ?? [])
    }
}

/// Now's outbox group (relay client mockup 5a, Ruling 12): the parked feed's row (S58) while the relay feed waits
/// for the Mac's new keys; **Waiting to send** with the count and the oldest queued actions, only while something
/// is queued and the last flush stopped on a refusal; **Not delivered** with the count, a link to the list, while
/// anything is listed there. Never orange.
struct NowOutboxRows: Equatable {
    static let queuedLimit = 3

    let waitingTitle = "Waiting to send"
    /// nil: Waiting to send is hidden.
    let waitingCount: Int?
    /// The oldest queued actions, at most `queuedLimit`.
    let queued: [NowQueuedRow]
    /// "2 more" past the first rows.
    let moreText: String?
    /// "Not delivered · 2"; nil: the row is hidden.
    let notDeliveredText: String?
    /// The parked feed's row, above the rest; nil while the feed reads.
    let parked: NowParkedRow?

    /// `queued` and `undelivered`: the ordered rows in those states, oldest first (`OutboxItem.rows`).
    init?(
        lastFlushStopped: Bool,
        queued items: [OutboxItem],
        undelivered: [OutboxItem],
        snapshot: WorkbenchReplicaSnapshot,
        now: Date,
        calendar: Calendar,
        parked: NowParkedRow? = nil
    ) {
        let waiting = !items.isEmpty && lastFlushStopped
        guard waiting || !undelivered.isEmpty || parked != nil else { return nil }
        self.parked = parked
        waitingCount = waiting ? items.count : nil
        let format = RecordingsFormat(calendar: calendar, now: now)
        let shown = waiting ? Array(items.prefix(Self.queuedLimit)) : []
        queued = shown.map { NowQueuedRow(id: $0.id, summary: ActionSummary.text(for: $0, snapshot: snapshot), time: format.when($0.createdAt)) }
        let more = waiting ? items.count - shown.count : 0
        moreText = more > 0 ? "\(more) more" : nil
        notDeliveredText = undelivered.isEmpty ? nil : "\(NotDeliveredModel.title) · \(undelivered.count)"
    }

    var toneUses: [ToneUse] {
        (parked.map { [$0.toneUse] } ?? [])
            + (waitingCount == nil ? [] : [ToneUse(element: "waiting to send count", tone: .secondary, role: .info)])
            + (notDeliveredText == nil ? [] : [ToneUse(element: "not delivered row", tone: .red, role: .status)])
    }
}

/// The parked feed's row (relay client Phase 5, S58, ask #1077): the relay feed met a record sealed with keys this
/// phone does not hold yet and stopped reading after an hour. Written actions stay unanswered until the Mac sends
/// the keys, and Waiting to send covers only queued ones, so this row says so. Its words hold whether the Mac is
/// closed, online with its keys refused, or has cleared this phone. Secondary tone, never orange.
struct NowParkedRow: Equatable {
    static let advice = "If this lasts, open Watchtower on the tower."

    let title: String
    let detail: String
    let tone = PhoneTone.secondary

    /// `macName`: the hub on screen ("your Mac" before it has one); `sent`: its actions written and not yet
    /// answered. With none, the count sentences go.
    init(macName: String, sent: Int) {
        title = "Waiting for new keys from \(TowerText.name(macName))"
        let count = switch sent {
        case ...0: ""
        case 1: "1 action has no answer yet. It finishes once it sends it. "
        default: "\(sent) actions have no answer yet. They finish once it sends them. "
        }
        detail = count + Self.advice
    }

    var toneUse: ToneUse {
        ToneUse(element: "parked feed row", tone: tone, role: .info)
    }
}

/// The name Now gives the hub on screen, in its Relay banner and its parked row alike: the link's Mac name, else
/// the switcher's (`HubSession.hubName`), else empty (each line has its own wording for no name).
/// Now's quiet row for a Mac whose relay-only link the relay refuses (relay client Phase 5, Task 17, S61): any other
/// refused Mac, and the Mac on screen when its banner does not speak of the term itself ("Update Watchtower…", an
/// unknown phase). Its name and the term's line in the secondary tone; the row opens Apps → Settings → Towers and has
/// no button.
struct NowTermRow: Equatable, Identifiable {
    /// The hub id.
    let id: String
    let title: String
    let line: String
    let tone = PhoneTone.secondary

    /// The row's tap: Settings → Towers on the Apps stack, the list (no hub's own screen).
    @MainActor
    func open(_ navigation: AppNavigation) {
        navigation.showTowerSettings(hubID: id, detail: false)
    }

    var toneUse: ToneUse {
        ToneUse(element: "term row \(id)", tone: tone, role: .info)
    }

    /// The rows in registry order: every linked Mac with a term line (`RelayBannerModel.termLine(surface: .now)`), the one
    /// on screen only when `activeBanner` does not speak of the term.
    static func rows(
        links: [HubRow], activeHubID: String?, activeBanner: RelayBannerModel?, hold: RelayTermHold, now: Date
    ) -> [Self] {
        links.compactMap { row in
            guard row.state == .linked else { return nil }
            if row.hubID == activeHubID, activeBanner?.speaksOfTerm == true { return nil }
            guard let line = RelayBannerModel.termLine(for: row.link, surface: .now, now: now, heldPurchase: hold) else { return nil }
            return Self(id: row.hubID, title: row.link.macName, line: line)
        }
    }
}

enum NowHubName {
    static func of(links: [HubRow], hubID: String, hubName: String?) -> String {
        links.first { $0.hubID == hubID }?.link.macName ?? hubName ?? ""
    }
}

/// One queued action under Waiting to send: its summary and "Today 09:58".
struct NowQueuedRow: Equatable, Identifiable {
    let id: String
    let summary: String
    let time: String
}

/// One Waiting-for-you or Ended row of Now (mockup 1): a state mark, the title, a
/// mono line for a permission prompt's command, the meta line and the age;
/// an ask carries its answer line (`NowAnswer`).
struct NowWaitingRow: Equatable, Identifiable {
    enum Key: Hashable {
        case ask(Int64)
        case request(Int64)
        case session(Int64)
    }

    let id: Key
    /// Where a tap goes: the ask's form, or the session's workchat.
    let destination: WaitingCardModel.Destination
    let glyph: String
    let tone: PhoneTone
    let title: String
    /// The first line of a permission prompt's summary, drawn mono.
    let code: String?
    /// "Acme · Archive closed targets · ask #109".
    let meta: String
    let age: String
    /// What an ask's row offers under its text; `.none` for every other row.
    let answer: NowAnswer
    let at: Date
    private let role: ToneRole

    /// Ties at the same moment: asks, then requests, then sessions.
    private var order: Int {
        switch id {
        case .ask: 0
        case .request: 1
        case .session: 2
        }
    }

    static func newestFirst(_ lhs: Self, _ rhs: Self) -> Bool {
        lhs.at != rhs.at ? lhs.at > rhs.at : lhs.order < rhs.order
    }

    /// An ended session's seen mark; nil for an ask or a request.
    var endedKey: NowEndedKey? {
        guard case let .session(id) = id else { return nil }
        return NowEndedKey(sessionID: id, at: at)
    }

    init(_ ask: OwnerAsk, snapshot: WorkbenchReplicaSnapshot, now: Date, answer: NowAnswer) {
        id = .ask(ask.id)
        destination = .ask(ask.id)
        glyph = ask.kind == .question ? "questionmark" : AskKindStyle.icon(ask.kind)
        tone = .waitingForYou
        title = ask.title
        code = nil
        meta = ([ask.workbenchName, ask.sessionID.flatMap(snapshot.session)?.title, "ask #\(ask.id)"] as [String?])
            .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
        at = ask.createdAt
        age = CompactAge.string(from: at, now: now)
        self.answer = answer
        role = .ask
    }

    init(_ request: PermissionRequest, snapshot: WorkbenchReplicaSnapshot, now: Date) {
        id = .request(request.id)
        destination = .session(request.sessionID)
        glyph = "hand.raised.fill"
        tone = .waitingForYou
        title = "Needs approval: \(request.toolName)"
        code = request.summary.split(separator: "\n", maxSplits: 1).first.map(String.init)
        meta = [snapshot.workbench(request.workbenchID)?.name, snapshot.session(request.sessionID)?.title]
            .compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
        at = request.createdAt
        age = CompactAge.string(from: at, now: now)
        answer = .none
        role = .waiting
    }

    /// A stopped, finished or failed session (Ended): its turn is over; a
    /// failed one to continue (Waiting for you) keeps the same red look. `at`
    /// is its state's time (`state_at`, else the last activity).
    init(ended session: TerminalSessionState, snapshot: WorkbenchReplicaSnapshot, now: Date) {
        id = .session(session.id)
        destination = .session(session.id)
        let failed = session.stateKind == .failed
        let finished = session.stateKind == .finished
        let fallbackGlyph = failed ? "exclamationmark" : finished ? "checkmark" : "pause.fill"
        glyph = session.stateGlyph.isEmpty ? fallbackGlyph : session.stateGlyph
        tone = PhoneTone(session.stateTone)
        let word = failed ? "failed" : finished ? "finished" : "stopped"
        title = "\(session.title) — \(word)"
        code = nil
        let detail = failed ? session.stateCaption : (session.finishSummary.isEmpty ? "" : "“\(session.finishSummary)”")
        meta = [snapshot.workbench(session.workbenchID)?.name ?? "", detail].filter { !$0.isEmpty }.joined(separator: " · ")
        at = session.stateAt ?? session.lastActiveAt
        age = CompactAge.string(from: at, now: now)
        answer = .none
        // A finished session with an open ask is orange: it waits on that ask.
        role = .session(isWaiting: session.openAsks > 0)
    }

    var toneUse: ToneUse {
        ToneUse(element: "now waiting row \(id)", tone: tone, role: role)
    }
}

/// One Working row of Now (mockup 1): the green dot, the title, "workbench ·
/// caption" and the time in its state, "as of …" while the Mac is asleep.
struct NowWorkingRow: Equatable, Identifiable {
    let id: Int64
    let title: String
    let meta: String
    let time: String?

    init(_ session: TerminalSessionState, snapshot: WorkbenchReplicaSnapshot, asOf: Date?, now: Date) {
        id = session.id
        title = session.title
        meta = [snapshot.workbench(session.workbenchID)?.name ?? "", session.stateCaption]
            .filter { !$0.isEmpty }.joined(separator: " · ")
        time = StateLineModel(
            glyph: nil, tone: .green, caption: session.stateCaption, isWaiting: false, stateAt: session.stateAt,
            now: now, asOf: asOf
        ).time
    }
}
