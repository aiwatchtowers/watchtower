import Foundation
import WatchtowerKit
import WatchtowerSync

/// The words of the Watchman segment (orchestrator spec §4.2, §5; the iPhone screen of the mockup).
enum WatchmanSegmentText {
    static let composerPlaceholder = "Message the Watchman…"
    static let policyOff = "Your organization turned the chat on iPhone off"
    static let answerFailed = "The Watchman could not answer. Check what this turn did before you send it again"
    static let unreadableChange = "This change can't be shown here — Cancel it, or confirm it on the tower"
    static let earlierActions = "Earlier actions (chat cleared)"
    static let empty = "Nothing from the Watchman yet."
    static let checking = "Checking…"
    static let undo = "undo"
    static let undone = "undone"
    static let undoTooLate = "Too old — nothing changed"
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
    /// The compose turn lock refuses a second send while a turn runs (`turn_running`).
    static let turnRunning = "A turn is running — send when it finishes"
    /// Now lags: an event that rebuilds it came after the paragraph.
    static func stale(_ time: String) -> String {
        "Summary from \(time) — the feed below has newer events. Refresh to update."
    }

    /// "parked — why" (`outcome = 'parked'`, whatever its state).
    static func parked(_ reason: String) -> String { reason.isEmpty ? "parked" : "parked — \(reason)" }
    static let today = "Today"
    static let yesterday = "Yesterday"

    static func banner(_ mac: MacReachability, hubName: String, now: Date) -> String? {
        switch mac {
        case .online: nil
        case let .asleep(lastSeen, dataAt):
            "\(TowerText.sentenceName(hubName)) is asleep · last seen \(LastSeen.phrase(lastSeen, now: now))."
                + " The feed is as of \(LastSeen.phrase(dataAt, now: now))."
        case .offline: "\(TowerText.sentenceName(hubName)) is offline. The feed is as of the last contact."
        }
    }

    static func open(_ session: Int64) -> String { "Open #\(session)" }

    /// The grant of this phone has not reached it, or does not read: the chat stays hidden until it does.
    static func grantUnread(_ problem: GrantProblem?, hubName: String) -> String {
        problem?.text(hubName) ?? "Waiting for \(TowerText.name(hubName)) to send this phone's permissions…"
    }

    static func actionCount(_ count: Int) -> String { "\(count) \(count == 1 ? "action" : "actions")" }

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
        // -1: the tower could not read whether a PR exists, so the line names none.
        return "\(card.title.isEmpty ? "This work" : card.title) is \(approved). Merging it into \(card.base) is yours."
    }

    /// The owner pastes it into a shell: a ref with a shell character goes in single quotes. Git refuses a ref
    /// that starts with "-", so neither can read as an option.
    static func mergeCommand(_ card: OrchestratorMerge.Card) -> String {
        "git switch \(shellWord(card.base)) && git pull --ff-only && git merge \(shellWord(card.branch)) && git push"
    }

    static func shellWord(_ word: String) -> String {
        let plain = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-+@,:=")
        if !word.isEmpty, word.unicodeScalars.allSatisfy(plain.contains) { return word }
        return "'" + word.replacingOccurrences(of: "'", with: #"'\''"#) + "'"
    }
}

/// A pending Watchman setting change as the owner reads it (D20, D22), from the arguments the Confirm hash covers:
/// the titles and labels of `internal/orchestrator`'s `settingTitles` / `settingLabel`. Nil = it does not read, and
/// Confirm stays off.
enum WatchmanSettingChange {
    static let titles = [
        "auto_merge": "Who merges", "review_design": "Who approves the design", "review_spec": "Who approves the spec",
        "review_plan": "Who approves the plan", "checkin_every": "Progress report"
    ]
    /// The tower's defaults (`watchmanProjectSettingDefault`): an empty `from` is the default in force.
    static let defaults = [
        "auto_merge": "all", "review_design": "watchman", "review_spec": "watchman", "review_plan": "watchman",
        "checkin_every": "2h"
    ]

    static func label(_ key: String, _ value: String) -> String? {
        let value = value.isEmpty ? defaults[key] ?? "" : value
        if key == "auto_merge" {
            return ["off": "you", "umbrella": "Watchman, into the umbrella", "all": "Watchman, main included"][value]
        }
        if key == "checkin_every" {
            return WatchmanCheckinEvery(rawValue: value).map { WatchmanSettingsText.checkin($0).lowercased() }
        }
        return titles[key] == nil ? nil : ["me": "you", "watchman": "Watchman"][value]
    }

    /// An empty side is no stored row: the first choice reads as one, and a return to no choice names the default
    /// it brings back.
    static func line(key: String, from: String, to: String) -> String? {
        guard let title = titles[key], let old = label(key, from), let new = label(key, to) else { return nil }
        let before = from.isEmpty ? "not chosen yet" : old
        let after = to.isEmpty ? "not chosen (\(new))" : new
        return "\(title): \(before) → \(after)"
    }

    private struct Args: Decodable {
        var key: String?
        var value: String?
        var from: String?
        var actionID: Int64?
        /// An undo's own change, which the tower fills in under the Confirm hash.
        var setting: Setting?

        struct Setting: Decodable {
            var key: String
            var from: String?
            var value: String
        }

        enum CodingKeys: String, CodingKey {
            case key, value, from, setting
            case actionID = "action_id"
        }
    }

    /// `set_watchman_setting` shows its change; `undo` of one shows the change turned back. Anything else, or
    /// arguments that do not decode, is nil.
    static func line(_ action: OrchestratorAction, actions: [Int64: OrchestratorAction]) -> String? {
        guard let args = decode(action.argsJSON) else { return nil }
        switch action.tool {
        case "set_watchman_setting":
            guard let key = args.key, let value = args.value else { return nil }
            return line(key: key, from: args.from ?? "", to: value)
        case "undo":
            guard let id = args.actionID else { return nil }
            // The hashed change the tower put in; else the undone row, while the record still holds it.
            if let setting = args.setting {
                return line(key: setting.key, from: setting.from ?? "", to: setting.value).map { "Undo #\(id) · \($0)" }
            }
            guard let undone = actions[id], undone.tool == "set_watchman_setting",
                  let old = decode(undone.argsJSON), let key = old.key, let value = old.value,
                  let change = line(key: key, from: value, to: old.from ?? "")
            else { return nil }
            return "Undo #\(id) · \(change)"
        default:
            return nil
        }
    }

    private static func decode(_ json: String) -> Args? {
        try? JSONDecoder().decode(Args.self, from: Data(json.utf8))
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
        var grant: Grant = .allowed
        /// The organization's `workbench_only` (the heartbeat's chat off for policy).
        var policyOff = false
        /// The tower cannot run a turn (not on Relay, too old, its runner down): the chat shows, the composer does not.
        var towerChatOff: String?
        var mac: MacReachability = .online
        var host: TowerHost = .mac
        var hubName = ""
        var now: Date
        var calendar = Calendar.current
        var messages: [WatchmanChatClient.Outgoing] = []
        var taps: [WatchmanChatClient.Tap] = []
        /// The folded days the owner opened.
        var openDays: Set<String> = []
    }

    /// This phone's Chat grant as the replica holds it.
    enum Grant: Equatable {
        case allowed
        case off
        /// Not arrived, or does not read: this line, and the chat stays hidden.
        case unread(String)
    }

    enum Composer: Equatable {
        case open
        /// No composer, this line in its place.
        case off(String)
    }

    struct NowCard: Equatable {
        let time: String
        /// "Now · 14:02, after #5 finished".
        let header: String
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
        /// A folded day's Confirms still owed, drawn under its line.
        var pinned: [Row] = []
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
        /// A failed send, or an answer that ended on an error.
        var failed = false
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
        /// A take-back's undo window: the view redraws at it and checks it again on the tap.
        let undoUntil: Date?
        /// A pending action: Confirm / Cancel, pinned to the hash the phone shows.
        let confirm: String?
        /// The change Confirm allows, read from the arguments the hash covers; nil = Confirm stays off.
        let change: String?
        let confirmSending: Bool
        let followUp: FollowUp?
        /// A tap on this line the tower refused, or one too old.
        let tapFailure: String?
    }

    struct GroupRow: Equatable {
        struct Item: Equatable, Identifiable {
            /// The source and its id: journal items and session decisions number apart.
            let id: String
            let text: String
            /// An unsure decision: OK / Correct… exist only on the tower (D21).
            let decideElsewhere: Bool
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
        /// Open PR's page; nil hides Open PR.
        let prURL: URL?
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
    /// Clear chat and Refresh: taps, not turns, shown while the chat shows and the tower publishes it.
    let chatTaps: Bool
    let days: [Day]
    let more: Bool
    let clearSending: Bool
    let clearFailure: String?
    let turnRunning: Bool
    /// Why Send waits; nil while it can send.
    var sendLine: String? { turnRunning ? WatchmanSegmentText.turnRunning : nil }
    /// The next take-back undo window that closes: the view redraws then.
    let nextUndoDeadline: Date?

    var isEmpty: Bool { days.isEmpty && now == nil }

    init(_ inputs: Inputs) {
        let chatShown = inputs.grant == .allowed && !inputs.policyOff
        let chat = chatShown ? inputs.chat : nil
        // A tower that publishes the Watchman chat record takes its taps (Clear chat, Refresh): an older one does not.
        chatTaps = chatShown && inputs.chat != nil
        banner = WatchmanSegmentText.banner(inputs.mac, hubName: inputs.hubName, now: inputs.now)
        composer = if inputs.policyOff {
            .off(WatchmanSegmentText.policyOff)
        } else if inputs.grant == .off {
            .off(WatchmanTowerText.chatGrantOff(inputs.host))
        } else if case let .unread(line) = inputs.grant {
            .off(line)
        } else if let line = inputs.towerChatOff {
            .off(line)
        } else {
            .open
        }
        let refresh = inputs.taps.last { $0.command == .nowRefresh && $0.workbenchID == inputs.workbenchID }
        now = (chat?.now).map { now in
            let time = now.builtAtDate.map { $0.formatted(date: .omitted, time: .shortened) } ?? ""
            let meta = [time, now.trigger].filter { !$0.isEmpty }.joined(separator: ", ")
            let line: String? = if now.paused {
                WatchmanSegmentText.paused
            } else if !now.error.isEmpty {
                now.error
            } else {
                now.stale ? WatchmanSegmentText.stale(time) : nil
            }
            return NowCard(
                time: time, header: meta.isEmpty ? "Now" : "Now · \(meta)", body: now.body, line: line,
                refreshing: refresh.map { !$0.state.isFailed } ?? false,
                refreshFailure: refresh?.state.failure)
        }
        let clear = inputs.taps.last { $0.command == .clear && $0.workbenchID == inputs.workbenchID }
        clearSending = clear.map { !$0.state.isFailed } ?? false
        // No Clear chat without the taps: no line about one either.
        clearFailure = chatTaps ? clear?.state.failure : nil
        // turn_running is the tower's word as of its last publish: one asleep or offline never clears it, so
        // it holds Send only while the tower is online (the banner's own rule for an as-of feed).
        turnRunning = inputs.mac.isOnline && (chat?.turnRunning ?? false)
        more = (inputs.log?.more ?? false) || (chat?.more ?? false)
        let entries = OrchestratorFeed.merge(logRecord: inputs.log, chatRecord: chat)
        days = Self.days(entries, inputs: inputs, chatShown: chatShown)
        let undoDeadlines = days.flatMap(\.rows).compactMap { row -> Date? in
            if case let .action(action) = row, action.undo == .available { action.undoUntil } else { nil }
        }
        nextUndoDeadline = undoDeadlines.min()
    }

    /// An undo tapped after its window closed, before the redraw hid it: nothing is sent, this line says so.
    static func lateUndo(until: Date?, now: Date) -> String? {
        guard let until, now >= until else { return nil }
        return WatchmanSegmentText.undoTooLate
    }

    /// The composer's line when the tower cannot run a turn; nil while it can, or before its heartbeat came (a
    /// send then queues). The policy has its own line.
    static func towerChatOff(_ heartbeat: HeartbeatPayload?, host: TowerHost) -> String? {
        guard let heartbeat else { return nil }
        let capabilities = heartbeat.capabilities
        if capabilities?.chat == nil || capabilities?.chatOffReason == .desktopTooOld { return ChatText.updateLine(host) }
        if heartbeat.chatOffered { return nil }
        switch capabilities?.chatOffReason {
        case .policy: return nil
        case .notRelay: return ChatText.relayLine
        default: return ChatText.unavailableLine(host)
        }
    }

    /// The grant as the segment reads it: absent or unreadable hides the chat.
    static func grant(_ grant: DeviceGrant?, problem: GrantProblem?, hubName: String) -> Grant {
        guard let grant else { return .unread(WatchmanSegmentText.grantUnread(problem, hubName: hubName)) }
        return grant.chatAllowed ? .allowed : .off
    }

    private static func days(_ entries: [OrchestratorEntry], inputs: Inputs, chatShown: Bool) -> [Day] {
        let today = OrchestratorTime.day(inputs.now, calendar: inputs.calendar)
        var order: [String] = []
        var byDay: [String: [OrchestratorEntry]] = [:]
        var cleared: [OrchestratorEntry] = []
        // Cleared actions folded apart still count in their day's line, as the tower counts them.
        var clearedEvents: [String: Int] = [:]
        let pairs = entries.compactMap { entry -> (Int64, OrchestratorAction)? in
            if case let .action(action) = entry.body { (action.actionID, action) } else { nil }
        }
        let actions = Dictionary(pairs) { first, _ in first }
        for entry in entries {
            let day = entry.day(calendar: inputs.calendar)
            // Clear chat keeps the actions as the audit: folded apart from the conversation. A Confirm still owed
            // stays in its day.
            if case let .action(action) = entry.body, action.cleared, action.status != "pending" {
                cleared.append(entry)
                clearedEvents[day, default: 0] += 1
                continue
            }
            if byDay[day] == nil { order.append(day) }
            byDay[day, default: []].append(entry)
        }
        var days = order.map { key -> Day in
            let dayEntries = byDay[key] ?? []
            let messages = dayEntries.filter { if case .message = $0.body { true } else { false } }.count
            // A group counts each of its items: the tower's count.
            let events = dayEntries.reduce(clearedEvents[key] ?? 0) { sum, entry in
                switch entry.body {
                case .message: sum
                case let .watchman(group): sum + group.items.count
                default: sum + 1
                }
            }
            let rows = dayEntries.map { row($0, inputs: inputs, actions: actions) }
            let folded = key != today && !inputs.openDays.contains(key)
            let owed = rows.filter { if case let .action(action) = $0 { action.confirm != nil } else { false } }
            return Day(
                id: key, title: title(key, today: today, inputs: inputs), folded: folded,
                summary: WatchmanSegmentText.daySummary(events: events, messages: messages), rows: rows,
                pinned: folded ? owed : [])
        }
        if !cleared.isEmpty {
            days.insert(Day(
                id: clearedDayID, title: WatchmanSegmentText.earlierActions, folded: !inputs.openDays.contains(clearedDayID),
                summary: WatchmanSegmentText.actionCount(cleared.count),
                rows: cleared.map { row($0, inputs: inputs, actions: actions) }), at: 0)
        }
        // This phone's sends not answered yet stand last, in today, wherever today stands.
        let sends = chatShown
            ? inputs.messages.filter { $0.workbenchID == inputs.workbenchID }.map { send($0, mac: inputs.mac, host: inputs.host) } : []
        if !sends.isEmpty {
            if let index = days.firstIndex(where: { $0.id == today }) {
                let day = days[index]
                days[index] = Day(id: today, title: day.title, folded: false, summary: day.summary, rows: day.rows + sends)
            } else {
                days.append(Day(
                    id: today, title: WatchmanSegmentText.today, folded: false,
                    summary: WatchmanSegmentText.daySummary(events: 0, messages: sends.count), rows: sends))
            }
        }
        return days
    }

    static let clearedDayID = "cleared"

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

    private static func send(_ message: WatchmanChatClient.Outgoing, mac: MacReachability, host: TowerHost) -> Row {
        let status: String
        var resend: String?
        switch message.state {
        case .sending: status = WatchmanChatText.sending
        case .queued: status = mac.isOnline ? WatchmanChatText.sending : WatchmanTowerText.waiting(host)
        case let .failed(text):
            status = text
            resend = message.id
        }
        return .message(MessageRow(
            id: "send-\(message.clientKey)", owner: true, text: message.text, status: status, resendID: resend, failed: resend != nil))
    }

    private static func row(_ entry: OrchestratorEntry, inputs: Inputs, actions: [Int64: OrchestratorAction]) -> Row {
        switch entry.body {
        case let .message(message):
            // An accepted turn can still end on an error, with no text: the row says so.
            .message(message.status == "error" && !message.isOwner
                ? MessageRow(id: entry.id, owner: false, text: message.text, status: WatchmanSegmentText.answerFailed, resendID: nil, failed: true)
                : MessageRow(id: entry.id, owner: message.isOwner, text: message.text, status: nil, resendID: nil))
        case let .action(action):
            .action(actionRow(entry.id, action, inputs: inputs, actions: actions))
        case let .watchman(group):
            .group(groupRow(entry.id, group))
        case let .merge(merge):
            .merge(mergeRow(entry.id, merge, inputs: inputs))
        case let .coach(coach):
            .coach(CoachRow(id: entry.id, title: coach.title, why: coach.why))
        }
    }

    private static func actionRow(
        _ id: String, _ action: OrchestratorAction, inputs: Inputs, actions: [Int64: OrchestratorAction]
    ) -> ActionRow {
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
            undoUntil: undo == .available ? result?.undoUntil : nil,
            confirm: pending ? action.argsSHA256 : nil,
            change: pending ? WatchmanSettingChange.line(action, actions: actions) : nil,
            confirmSending: pending && (confirmTap.map { !$0.state.isFailed } ?? false),
            followUp: refused ? followUp : nil,
            tapFailure: (pending ? confirmTap?.state.failure : nil) ?? (undo == .available ? undoTap?.state.failure : nil))
    }

    private static func groupRow(_ id: String, _ group: OrchestratorWatchmanGroup) -> GroupRow {
        // The tower's words: an unsure decision is one of the decided; a park is no decision and never unsure.
        let decided = group.items.filter(\.isDecided).count
        let unsure = group.items.filter(\.isUnsure).count
        var parts: [String] = []
        if decided > 0 { parts.append("Watchman decided \(decided)") }
        if unsure > 0 { parts.append("\(unsure) unsure") }
        parts += group.items.filter(\.isParked).map { WatchmanSegmentText.parked($0.parkReason) }
        let summary = parts.joined(separator: " · ")
        // A group with no session is a target's: say so, or its number reads as a session's.
        let number = group.sessionID > 0 ? "#\(group.sessionID)" : group.targetID > 0 ? "target #\(group.targetID)" : ""
        let title = number.isEmpty ? group.sessionTitle : "\(number) \(group.sessionTitle)".trimmingCharacters(in: .whitespaces)
        let items = group.items.map { item in
            let text: String
            if item.isParked {
                text = WatchmanSegmentText.parked(item.parkReason)
            } else {
                let what = [item.question, item.decision.isEmpty ? item.choice : item.decision].filter { !$0.isEmpty }
                text = what.isEmpty ? item.kind : what.joined(separator: " → ")
            }
            return GroupRow.Item(id: "\(item.source)-\(item.id)", text: text, decideElsewhere: item.owesFeedback)
        }
        return GroupRow(
            id: id, sessionID: group.sessionID, title: title, summary: summary, parked: group.items.contains(where: \.isParked),
            items: items)
    }

    private static func mergeRow(_ id: String, _ merge: OrchestratorMerge, inputs: Inputs) -> MergeRow {
        let card = merge.card
        let tap = inputs.taps.last { $0.command == .merged && $0.params.params.item == merge.itemID }
        let tapping = tap.map { !$0.state.isFailed } ?? false
        let checking = !merge.ask.isEmpty || tapping
        var buttons: [MergeRow.Button] = []
        if !checking {
            if card.pr > 0, card.prURL != nil { buttons.append(.openPR) }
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
            checking: checking, buttons: buttons, prURL: card.prURL, failure: tapping ? nil : tap?.state.failure)
    }
}

private extension WatchmanChatClient.State {
    var isFailed: Bool { failure != nil }

    var failure: String? {
        if case let .failed(text) = self { return text }
        return nil
    }
}
