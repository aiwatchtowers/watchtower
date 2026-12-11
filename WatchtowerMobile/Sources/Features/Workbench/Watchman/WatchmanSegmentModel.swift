import Foundation
import WatchtowerKit
import WatchtowerSync

/// The words of the Watchman segment (orchestrator spec §4.2, §5; the iPhone screen of the mockup).
enum WatchmanSegmentText {
    static let composerPlaceholder = "Message the Watchman…"
    static let policyOff = "Your organization turned the chat on iPhone off"
    static let chatGrantOff = "Chat is off for this iPhone. Turn it on in Watchtower on your Mac."
    static let decideOnMac = "Decide on the Mac"
    static let olderOnMac = "Older entries are on the Mac."
    static let empty = "Nothing from the Watchman yet."
    static let checking = "Checking…"
    static let undo = "undo"
    static let undone = "undone"
    static let refresh = "Refresh"
    static let clearChat = "Clear chat"
    static let clearQuestion = "Clear the chat with the Watchman?"
    static let clearDetail = "Its messages go on every device. What it did stays in the feed."
    static let confirm = "Confirm"
    static let cancel = "Cancel"
    static let openPR = "Open PR"
    static let copy = "Copy"
    static let merged = "I merged it"
    static let settleAnyway = "Settle anyway"
    static let checkAgain = "Check again"
    static let openSession = "Open session"
    static let resend = "Send again"
    static let chooseWhoMerges = "Choose who merges"
    static let openProjectSetup = "Open Project setup"
    static let interrupted = "interrupted — result unknown"
    static let refreshing = "Refreshing…"
    static let paused = "paused"
    static let today = "Today"
    static let yesterday = "Yesterday"

    static func banner(_ mac: MacReachability, hubName: String, now: Date) -> String? {
        switch mac {
        case .online: nil
        case let .asleep(lastSeen):
            "\(TowerText.sentenceName(hubName)) is asleep · last seen \(LastSeen.phrase(lastSeen, now: now)). The feed is as of then."
        case .offline: "\(TowerText.sentenceName(hubName)) is offline. The feed is as of the last contact."
        }
    }

    static func open(_ session: Int64) -> String { "Open #\(session)" }

    static func daySummary(events: Int, messages: Int) -> String {
        "\(events) \(events == 1 ? "event" : "events"), \(messages) \(messages == 1 ? "message" : "messages")"
    }

    static func mergeLine(_ card: OrchestratorMerge.Card) -> String {
        if !card.notLandedAt.isEmpty {
            return "Not in \(card.base) yet. Watchman could not see this merge. Settle it on your word?"
        }
        let approved = card.hasCI ? (card.pr > 0 ? "approved and green" : "approved") : "approved (this repo has no CI)"
        if card.pr > 0 {
            return "PR #\(card.pr) is \(approved). Merging into \(card.base) is yours on this project."
        }
        if card.pr == 0 {
            return "Task \(card.title) is \(approved). Merging it into \(card.base) is yours:"
        }
        return "Task \(card.title) is \(approved). Merging it into \(card.base) is yours."
    }

    static func mergeCommand(_ card: OrchestratorMerge.Card) -> String {
        "git switch \(card.base) && git pull --ff-only && git merge \(card.branch) && git push"
    }
}

/// What the Watchman segment draws, built from the two hub records, the phone's own sends and taps, the grant, the
/// policy and the Mac's reachability. A value: the tests read it as the screen would.
struct WatchmanSegmentState: Equatable {
    struct Inputs {
        var workbenchID: Int64
        var log: OrchestratorRecord?
        var chat: OrchestratorRecord?
        /// This phone's Chat grant: the chat record may be present for another phone.
        var chatAllowed = true
        /// The organization's `workbench_only` (the heartbeat's chat off for policy).
        var policyOff = false
        var mac: MacReachability = .online
        var hubName = ""
        var now: Date
        var calendar = Calendar.current
        var messages: [WatchmanChatClient.Outgoing] = []
        var taps: [WatchmanChatClient.Tap] = []
        /// The folded days the owner opened.
        var openDays: Set<String> = []
    }

    enum Composer: Equatable {
        case open
        /// No composer, this line in its place.
        case off(String)
    }

    struct NowCard: Equatable {
        let time: String
        let body: String
        /// The stale or failed build's line, or "paused".
        let line: String?
        let refreshing: Bool
        let refreshFailure: String?
    }

    struct Day: Equatable, Identifiable {
        let id: String
        let title: String
        let folded: Bool
        let summary: String
        let rows: [Row]
    }

    enum Row: Equatable, Identifiable {
        case message(MessageRow)
        case action(ActionRow)
        case group(GroupRow)
        case merge(MergeRow)
        case coach(CoachRow)

        var id: String {
            switch self {
            case let .message(row): row.id
            case let .action(row): row.id
            case let .group(row): row.id
            case let .merge(row): row.id
            case let .coach(row): row.id
            }
        }
    }

    struct MessageRow: Equatable {
        let id: String
        let owner: Bool
        let text: String
        /// A send of this phone not answered yet: on its way, waiting for the Mac, or failed.
        let status: String?
        /// The outbox row a failed send is sent again from.
        let resendID: String?
    }

    struct ActionRow: Equatable {
        enum FollowUp: Equatable { case setupCard, projectSetup }
        enum Undo: Equatable {
            case none
            case available
            case sending
            case done
        }

        let id: String
        let actionID: Int64
        /// ✓ / ⊘ / ✗ / …
        let marker: String
        let line: String
        let diff: String?
        let openSession: Int64?
        let undo: Undo
        /// A pending action: Confirm / Cancel, pinned to the hash the phone shows.
        let confirm: String?
        let confirmSending: Bool
        let followUp: FollowUp?
        /// A tap on this line the tower refused, or one too old.
        let tapFailure: String?
    }

    struct GroupRow: Equatable {
        struct Item: Equatable, Identifiable {
            let id: Int64
            let text: String
            /// An unsure decision: OK / Correct… exist only on the Mac (D21).
            let decideOnMac: Bool
        }

        let id: String
        let sessionID: Int64
        let title: String
        let summary: String
        let parked: Bool
        let items: [Item]
    }

    struct MergeRow: Equatable {
        enum Button: Equatable { case openPR, copy, merged, settleAnyway, checkAgain }

        let id: String
        let itemID: Int64
        let sessionID: Int64
        let line: String
        let command: String?
        let checking: Bool
        let buttons: [Button]
        let failure: String?
    }

    struct CoachRow: Equatable {
        let id: String
        let title: String
        let why: String
    }

    let banner: String?
    let now: NowCard?
    let composer: Composer
    let days: [Day]
    let more: Bool
    let clearSending: Bool
    let clearFailure: String?
    let turnRunning: Bool

    var isEmpty: Bool { days.isEmpty && now == nil }

    init(_ inputs: Inputs) {
        let chat = inputs.chatAllowed && !inputs.policyOff ? inputs.chat : nil
        banner = WatchmanSegmentText.banner(inputs.mac, hubName: inputs.hubName, now: inputs.now)
        composer = if inputs.policyOff {
            .off(WatchmanSegmentText.policyOff)
        } else if !inputs.chatAllowed {
            .off(WatchmanSegmentText.chatGrantOff)
        } else {
            .open
        }
        let refresh = inputs.taps.last { $0.command == .nowRefresh && $0.workbenchID == inputs.workbenchID }
        now = (chat?.now).map { now in
            let time = now.builtAtDate.map { $0.formatted(date: .omitted, time: .shortened) } ?? ""
            let line: String? = now.paused ? WatchmanSegmentText.paused : (now.error.isEmpty ? nil : now.error)
            return NowCard(
                time: time, body: now.body, line: line, refreshing: refresh.map { !$0.state.isFailed } ?? false,
                refreshFailure: refresh?.state.failure)
        }
        let clear = inputs.taps.last { $0.command == .clear && $0.workbenchID == inputs.workbenchID }
        clearSending = clear.map { !$0.state.isFailed } ?? false
        clearFailure = clear?.state.failure
        turnRunning = chat?.turnRunning ?? false
        more = (inputs.log?.more ?? false) || (chat?.more ?? false)
        let entries = OrchestratorFeed.merge(logRecord: inputs.log, chatRecord: chat)
        days = Self.days(entries, inputs: inputs, chatShown: inputs.chatAllowed && !inputs.policyOff)
    }

    private static func days(_ entries: [OrchestratorEntry], inputs: Inputs, chatShown: Bool) -> [Day] {
        let today = OrchestratorTime.day(inputs.now, calendar: inputs.calendar)
        var order: [String] = []
        var byDay: [String: [OrchestratorEntry]] = [:]
        for entry in entries {
            let day = entry.day(calendar: inputs.calendar)
            if byDay[day] == nil { order.append(day) }
            byDay[day, default: []].append(entry)
        }
        var days = order.map { key -> Day in
            let dayEntries = byDay[key] ?? []
            let messages = dayEntries.filter { if case .message = $0.body { true } else { false } }.count
            let rows = dayEntries.map { row($0, inputs: inputs) }
            return Day(
                id: key, title: title(key, today: today, inputs: inputs), folded: key != today && !inputs.openDays.contains(key),
                summary: WatchmanSegmentText.daySummary(events: dayEntries.count - messages, messages: messages), rows: rows)
        }
        // This phone's sends not answered yet stand last, in today.
        let sends = chatShown
            ? inputs.messages.filter { $0.workbenchID == inputs.workbenchID }.map { send($0, mac: inputs.mac) } : []
        if !sends.isEmpty {
            if let last = days.last, last.id == today {
                days[days.count - 1] = Day(id: today, title: last.title, folded: false, summary: last.summary, rows: last.rows + sends)
            } else {
                days.append(Day(
                    id: today, title: WatchmanSegmentText.today, folded: false,
                    summary: WatchmanSegmentText.daySummary(events: 0, messages: sends.count), rows: sends))
            }
        }
        return days
    }

    private static func title(_ key: String, today: String, inputs: Inputs) -> String {
        if key == today { return WatchmanSegmentText.today }
        if let yesterday = inputs.calendar.date(byAdding: .day, value: -1, to: inputs.now),
           OrchestratorTime.day(yesterday, calendar: inputs.calendar) == key {
            return WatchmanSegmentText.yesterday
        }
        let parts = key.split(separator: "-").compactMap { Int($0) }
        guard parts.count == 3, let date = inputs.calendar.date(from: DateComponents(year: parts[0], month: parts[1], day: parts[2]))
        else { return key }
        return date.formatted(.dateTime.weekday(.abbreviated).day().month(.abbreviated))
    }

    private static func send(_ message: WatchmanChatClient.Outgoing, mac: MacReachability) -> Row {
        let status: String
        var resend: String?
        switch message.state {
        case .sending: status = WatchmanChatText.sending
        case .queued: status = mac.isOnline ? WatchmanChatText.sending : WatchmanChatText.waitingForMac
        case let .failed(text):
            status = text
            resend = message.id
        }
        return .message(MessageRow(id: "send-\(message.clientKey)", owner: true, text: message.text, status: status, resendID: resend))
    }

    private static func row(_ entry: OrchestratorEntry, inputs: Inputs) -> Row {
        switch entry.body {
        case let .message(message):
            .message(MessageRow(id: entry.id, owner: message.isOwner, text: message.text, status: nil, resendID: nil))
        case let .action(action):
            .action(actionRow(entry.id, action, inputs: inputs))
        case let .watchman(group):
            .group(groupRow(entry.id, group))
        case let .merge(merge):
            .merge(mergeRow(entry.id, merge, inputs: inputs))
        case let .coach(coach):
            .coach(CoachRow(id: entry.id, title: coach.title, why: coach.why))
        }
    }

    private static func actionRow(_ id: String, _ action: OrchestratorAction, inputs: Inputs) -> ActionRow {
        let result = action.result
        let refused = !(result?.refused ?? "").isEmpty
        let marker: String
        var line = result?.line ?? ""
        switch action.status {
        case "applied": marker = "✓"
        case "rejected": marker = "⊘"
        case "failed" where refused: marker = "⊘"
        case "failed":
            marker = "✗"
            if !action.interrupted.isEmpty {
                line = "\(WatchmanSegmentText.interrupted) · \(action.interrupted)"
            } else if line.isEmpty {
                line = action.error
            }
        default: marker = "…"
        }
        if line.isEmpty { line = action.reason.isEmpty ? action.tool : action.reason }
        let workbench = inputs.workbenchID
        let undoTap = inputs.taps.last { $0.command == .undo && $0.workbenchID == workbench && $0.params.params.actionID == action.actionID }
        let confirmTap = inputs.taps.last { $0.command == .confirm && $0.params.params.actionID == action.actionID }
        let undo: ActionRow.Undo
        if let record = action.undo, !record.undoneAt.isEmpty {
            undo = .done
        } else if action.undo != nil, action.status == "applied", result?.undoUntil.map({ inputs.now < $0 }) ?? true {
            undo = undoTap.map { $0.state.isFailed } ?? true ? .available : .sending
        } else {
            undo = .none
        }
        let followUp: ActionRow.FollowUp? = switch result?.open {
        case "setup_card": .setupCard
        case "project_setup": .projectSetup
        default: nil
        }
        let pending = action.status == "pending"
        return ActionRow(
            id: id, actionID: action.actionID, marker: marker, line: line, diff: (result?.diff).flatMap { $0.isEmpty ? nil : $0 },
            openSession: (result?.sessionID).flatMap { $0 > 0 ? $0 : nil }, undo: undo,
            confirm: pending ? action.argsSHA256 : nil,
            confirmSending: pending && (confirmTap.map { !$0.state.isFailed } ?? false),
            followUp: refused ? followUp : nil,
            tapFailure: (pending ? confirmTap?.state.failure : nil) ?? (undo == .available ? undoTap?.state.failure : nil))
    }

    private static func groupRow(_ id: String, _ group: OrchestratorWatchmanGroup) -> GroupRow {
        let parked = group.items.last { $0.isParked }
        let unsure = group.items.filter(\.isUnsure).count
        let decided = group.items.count - unsure - group.items.filter(\.isParked).count
        let summary: String
        if let parked {
            summary = "parked · \(parked.parkReason)"
        } else {
            summary = "decided \(decided)" + (unsure > 0 ? " · \(unsure) unsure" : "")
        }
        let title = group.sessionID > 0 ? "#\(group.sessionID) \(group.sessionTitle)" : group.sessionTitle
        let items = group.items.map { item in
            let text: String
            if item.isParked {
                text = "parked — \(item.parkReason)"
            } else {
                let what = [item.question, item.decision.isEmpty ? item.choice : item.decision].filter { !$0.isEmpty }
                text = what.isEmpty ? item.kind : what.joined(separator: " → ")
            }
            return GroupRow.Item(id: item.id, text: text, decideOnMac: item.isUnsure)
        }
        return GroupRow(id: id, sessionID: group.sessionID, title: title, summary: summary, parked: parked != nil, items: items)
    }

    private static func mergeRow(_ id: String, _ merge: OrchestratorMerge, inputs: Inputs) -> MergeRow {
        let card = merge.card
        let tap = inputs.taps.last { $0.command == .merged && $0.params.params.item == merge.itemID }
        let tapping = tap.map { !$0.state.isFailed } ?? false
        let checking = !merge.ask.isEmpty || tapping
        var buttons: [MergeRow.Button] = []
        if !checking {
            if card.pr > 0 { buttons.append(.openPR) }
            if card.pr == 0, card.notLandedAt.isEmpty { buttons.append(.copy) }
            if card.pr == 0, !card.notLandedAt.isEmpty {
                buttons += [.settleAnyway, .checkAgain]
            } else {
                buttons.append(.merged)
            }
        }
        return MergeRow(
            id: id, itemID: merge.itemID, sessionID: merge.sessionID, line: WatchmanSegmentText.mergeLine(card),
            command: card.pr == 0 && card.notLandedAt.isEmpty ? WatchmanSegmentText.mergeCommand(card) : nil,
            checking: checking, buttons: buttons, failure: tapping ? nil : tap?.state.failure)
    }
}

private extension WatchmanChatClient.State {
    var isFailed: Bool { failure != nil }

    var failure: String? {
        if case let .failed(text) = self { return text }
        return nil
    }
}
