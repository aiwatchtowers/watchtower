import ChatUI
import ChatWire
import Foundation
import Observation
import OSLog
import WatchtowerSync

/// One message of this phone the Mac took while a turn ran, kept in the offline copy (`chat_taken`) until the chat has
/// its row or its text is the owner's again (CHAT-01).
struct ChatTakenRow: Codable, Equatable, Sendable {
    enum State: String, Codable, Sendable {
        /// The Mac holds it: a bubble with Take back.
        case waiting
        /// Take back is asked and not answered: the text stays out of the field.
        case takingBack
        /// The text is this phone's again: it goes into the chat's draft once a run.
        case owed
        /// The owner sent or removed the returned text: it never comes back.
        case used
    }

    let turnID: String
    let conversationID: Int64
    var text: String
    let hadFiles: Bool
    /// The newest owner message when it went: its own row comes after that one.
    var ownerMessageFloor: Int64?
    var at: Date
    var state: State
    /// The Mac's record named it once: gone from the record without a row, it is asked about.
    var listed = false
    /// What the chat says over the field about its return; nil for a Take back of a message with no files.
    var line: String?
    /// The owner took it back: the session's screen says nothing of a return they asked for.
    var askedByOwner = false
    /// The owner saw that it came back (the chat was open, or the session screen's line was dismissed).
    var announced = false
    /// The Mac no longer holds its row.
    var deletedOnMac = false
}

/// The Watchman chats' messages the Mac took and has not started. The Mac's `taken` list is the truth of what waits;
/// this keeps what the phone needs past a relaunch: the text of a message on its way back, and whether it came back.
///
/// The returned text reaches the chat's draft in one place (`place`), once a run, keyed by turn id. Only after it is
/// saved does the phone ask the Mac to delete a failed row, so a kill at any step repeats the return, never loses it.
@MainActor
@Observable
final class ChatTakenMessages {
    struct Waiting: Equatable, Identifiable {
        let id: String
        let text: String
        let canTakeBack: Bool
    }

    /// `stopped`: the Mac took a Stop pressed while the Take back was out; the Take back still answers for the text.
    enum TakeBackEnd: Equatable { case returned, inChat, stopped, refused(ChatActionFailure), unanswered }

    @ObservationIgnored var deviceID: String?
    @ObservationIgnored weak var center: ChatsCenter?

    private var rows: [String: ChatTakenRow] = [:]
    /// The owed rows whose text this run holds: in the draft, or in a send of it that is on its way. Known by turn id,
    /// never by the words: "ok" is in "look", and two messages may say the same.
    private var placed: Set<String> = []
    /// Of these, the ones inside a send a previous run left, until it is applied or given back.
    @ObservationIgnored private var carried: Set<String> = []
    /// One `tune_cancel` at a time for a turn.
    @ObservationIgnored private var inFlight: Set<String> = []
    /// The Mac refused these for good this run: not asked again unasked.
    @ObservationIgnored private var settled: Set<String> = []
    /// Turns whose Mac row a Stop's plain cancel deleted while their Take back was out.
    @ObservationIgnored private var deletedByStop: Set<String> = []
    /// The last refusal line each chat was given, and whose it is.
    @ObservationIgnored private var refusalLines: [Int64: (turnID: String, text: String)] = [:]
    @ObservationIgnored private var unsaved: Set<String> = []
    @ObservationIgnored private var isStepping = false
    /// The chat of each session, for the session screen (which starts no chat). Observed: a screen drawn before its chat
    /// was known reads nothing else here (`returnedLine`), so only this change redraws it.
    private var chats: [Int64: Int64] = [:]
    /// Where a session's goal went before its chat was known, for the start's answer (`carryChat`).
    @ObservationIgnored private var moves: [Int64: (goal: Int64, to: Int64)] = [:]
    @ObservationIgnored private let copy: ChatOfflineCopy
    /// False on an in-memory copy standing in for a file that did not open: then the Mac's failed row is the only
    /// lasting copy of the text, and the phone leaves it there.
    @ObservationIgnored private let isDurable: Bool
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "ChatTakenMessages")

    init(copy: ChatOfflineCopy, isDurable: Bool) {
        self.copy = copy
        self.isDurable = isDurable
        do {
            for row in try copy.takenRows() { rows[row.turnID] = row }
            chats = try copy.watchmanChats()
            carried = Set(try copy.outgoing().sends.flatMap { $0.returned ?? [] }.filter { rows[$0]?.state == .owed })
        } catch {
            Self.log("kept taken messages unreadable", error)
        }
        placed = carried
    }

    /// The Mac names a phone's turn after its client key.
    static func turnID(_ clientKey: String) -> String { "hub-" + clientKey }

    // MARK: - What the feed draws

    /// The messages of `conversation` that wait, oldest first: the Mac's list, then this phone's own the record does not
    /// name yet. A message whose row the record has is not among them.
    func waiting(_ conversation: Int64) -> [Waiting] {
        let record = record(conversation)
        if let record, record.taken == nil { return [] }
        let entries = record?.taken ?? []
        let listed = entries.compactMap { entry -> Waiting? in
            let row = rows[entry.turnID]
            let own = row != nil || entry.isOwn(deviceID: deviceID)
            if let row, row.state == .used || (row.state == .owed && placed.contains(row.turnID)) { return nil }
            // Failed: another phone's is not shown here; this phone's stays until its text is in the field.
            guard entry.error.isEmpty else { return own ? item(entry.turnID, entry.text, canTakeBack: false) : nil }
            let canTakeBack = own && (row?.state ?? .waiting) == .waiting && !isOnItsWay(entry.turnID, conversation)
            return item(entry.turnID, entry.text, canTakeBack: canTakeBack)
        }
        let unlisted = rows.values
            .filter { row in
                row.conversationID == conversation && row.state != .used && !placed.contains(row.turnID)
                    && !entries.contains { $0.turnID == row.turnID } && !hasRow(row, in: record)
            }
            .sorted { ($0.at, $0.turnID) < ($1.at, $1.turnID) }
            .map { item($0.turnID, $0.text, canTakeBack: $0.state == .waiting) }
        return listed + unlisted
    }

    /// Whether `clientKey`'s message is one the Mac took (its bubble is `waiting`'s, not the composer's).
    func knows(_ clientKey: String, conversation: Int64) -> Bool {
        let id = Self.turnID(clientKey)
        return rows[id] != nil || record(conversation)?.taken?.contains { $0.turnID == id } == true
    }

    private func item(_ id: String, _ text: String, canTakeBack: Bool) -> Waiting {
        Waiting(id: id, text: Self.isBlank(text) ? WatchmanPhoneText.filesOnly : text, canTakeBack: canTakeBack)
    }

    private func record(_ conversation: Int64) -> TuneFeed? { center?.snapshot.tuneFeeds[conversation] }

    private func isOnItsWay(_ turnID: String, _ conversation: Int64) -> Bool {
        guard let turn = center?.sending.pending[conversation], !turn.isApplied, let key = turn.clientKey else { return false }
        return Self.turnID(key) == turnID
    }

    /// The chat has the message's own row: its turn started.
    private func hasRow(_ row: ChatTakenRow, in record: TuneFeed?) -> Bool {
        Self.hasRow(row.text, after: row.ownerMessageFloor, in: record?.feed.messages ?? [])
    }

    static func hasRow(_ text: String, after floor: Int64?, in messages: [ChatFeed.Message]) -> Bool {
        let turn = ChatProvisionalTurn(clientKey: "", text: text, ownerMessageFloor: floor)
        if ChatProvisionalTurn.isMatched(turn, in: messages) { return true }
        // A long message's row is clipped in the record.
        return messages.contains { message in
            guard message.role == "user", message.textCut, message.id > floor ?? 0 else { return false }
            let start = message.text.hasSuffix("…") ? String(message.text.dropLast()) : message.text
            return !start.isEmpty && text.hasPrefix(start)
        }
    }

    // MARK: - What happened

    /// A Tune or Watchman send the hub applied, before its kept copy is forgotten. With no owner message yet the Mac took
    /// it: it is kept here from now on. A returned text this send carried is used.
    func applied(_ send: ChatOutgoingSend, result: [String: JSONValue]?) {
        guard send.tune == true, send.mode == ChatTurnMode.send.rawValue else { return }
        var id = Self.turnID(send.clientKey)
        if case let .string(named)? = result?["turn_id"], !named.isEmpty { id = named }
        for returned in send.returned ?? [] {
            carried.remove(returned)
            guard returned != id, rows[returned]?.state == .owed else { continue }
            change(returned) { $0.state = .used }
        }
        if case let .integer(message)? = result?["owner_message_id"], message > 0 { return }
        if let record = record(send.conversationID), record.taken == nil { return }
        if let row = rows[id] {
            // Sent again under its own key after its text came back: it waits anew.
            guard row.state == .used || (row.state == .owed && placed.contains(id)) else { return }
            remove(id)
        }
        save(ChatTakenRow(
            turnID: id, conversationID: send.conversationID, text: send.text, hadFiles: !send.files.isEmpty,
            ownerMessageFloor: send.ownerMessageFloor, at: send.createdAt, state: .waiting
        ))
    }

    /// The returned messages whose text the field of `conversation` holds, for the send of that field to carry.
    func returnsInDraft(_ conversation: Int64) -> [String] {
        rows.values
            .filter { $0.conversationID == conversation && $0.state == .owed && placed.contains($0.turnID) && !Self.isBlank($0.text) }
            .map(\.turnID)
            .sorted()
    }

    /// A previous run's send went back into the draft, with the returned texts it carried.
    func restored(_ send: ChatOutgoingSend) {
        carried.subtract(send.returned ?? [])
    }

    /// The kept draft of `conversation` changed: emptied with no send of it on its way, its returned texts were removed
    /// by the owner. While other words stay, a return is owed until they are sent.
    func draftChanged(_ conversation: Int64) {
        guard let center, !center.isSendUnsettled(conversation),
              Self.isBlank(center.drafts.draft(conversation).followUp.text) else { return }
        for id in returnsInDraft(conversation) where !carried.contains(id) {
            change(id) { $0.state = .used }
        }
    }

    private static func isBlank(_ text: String) -> Bool { text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }

    /// Reads the records and drives what is due: a failed message's text back into the draft, a started one forgotten,
    /// an unanswered request asked again. Every event that can change one of these calls it; it never waits.
    func step() {
        guard !isStepping, let center else { return }
        isStepping = true
        defer { isStepping = false }
        for id in unsaved { if let row = rows[id] { save(row) } }
        for (conversation, record) in center.snapshot.tuneFeeds { read(record, conversation) }
        for row in rows.values.filter({ $0.state == .owed && !placed.contains($0.turnID) }).sorted(by: { $0.at > $1.at }) {
            // The newest first: each goes ahead of the field, so the oldest ends on top.
            place(row, center)
        }
        announceShown(center)
        for row in rows.values where !inFlight.contains(row.turnID) && !settled.contains(row.turnID) && center.isReachable {
            if row.state == .takingBack {
                Task { await ask(row.turnID) }
            } else if row.state == .used || placed.contains(row.turnID), !row.deletedOnMac, isDurable, !unsaved.contains(row.turnID) {
                Task { await deleteFailed(row.turnID) }
            }
        }
    }

    private func read(_ record: TuneFeed, _ conversation: Int64) {
        guard let entries = record.taken else {
            // An older Mac takes nothing: its chat shows every message itself. A text owed to the owner stays.
            for row in rows.values where row.conversationID == conversation && row.state == .waiting { remove(row.turnID) }
            return
        }
        for entry in entries where rows[entry.turnID] != nil || entry.isOwn(deviceID: deviceID) {
            if entry.error.isEmpty {
                change(entry.turnID) {
                    $0.listed = true
                    $0.at = entry.createdAt
                }
                continue
            }
            var row = rows[entry.turnID] ?? made(entry, conversation, in: record)
            guard row.state == .waiting || row.state == .takingBack else { continue }
            row.text = entry.text
            row.listed = true
            row.at = entry.createdAt
            row.state = .owed
            row.line = WatchmanPhoneText.couldNotStart(entry.error, hadFiles: row.hadFiles)
            row.askedByOwner = false
            save(row)
        }
        for row in rows.values where row.conversationID == conversation && !entries.contains(where: { $0.turnID == row.turnID }) {
            if row.state == .used, row.deletedOnMac {
                remove(row.turnID)
            } else if row.state == .waiting {
                if hasRow(row, in: record) {
                    remove(row.turnID)
                } else if row.listed, !settled.contains(row.turnID) {
                    // It was in the list and is not, and no row shows: the Mac says whether it is in the chat.
                    change(row.turnID) { $0.state = .takingBack }
                }
            }
        }
    }

    private func made(_ entry: TuneFeed.Taken, _ conversation: Int64, in record: TuneFeed) -> ChatTakenRow {
        ChatTakenRow(
            turnID: entry.turnID, conversationID: conversation, text: entry.text, hadFiles: false,
            ownerMessageFloor: record.feed.messages.last { $0.role == "user" }?.id, at: entry.createdAt, state: .waiting, listed: true
        )
    }

    /// The returned text into the chat's draft, ahead of what is there, once a run. Never while a send of the chat is
    /// on its way: its answer settles the draft first.
    private func place(_ row: ChatTakenRow, _ center: ChatsCenter) {
        let chat = row.conversationID
        guard !center.isSendUnsettled(chat) else { return }
        // Files alone never come back: the line says so, and it is owed until the owner has seen it (`seen`).
        if !Self.isBlank(row.text) {
            center.keepOpenDraft(chat)
            let kept = center.drafts.draft(chat).followUp
            if let key = kept.held?.key, Self.turnID(key) == row.turnID, !Self.isBlank(kept.text) {
                // Its send came back unanswered, though the Mac had taken it: the text is there. A new Send is a new message.
                center.drafts.update(chat) {
                    $0.followUp.clientKey = nil
                    $0.followUp.carried = nil
                }
            } else {
                center.mergeReturned(ChatComposerDraft(text: row.text, quotes: []), conversation: chat, keepsEditApart: true)
            }
        }
        placed.insert(row.turnID)
        if let line = row.line { center.drafts.setNotice(line, conversation: chat) }
    }

    // MARK: - Asking the Mac

    /// Take back: the text is saved as on its way back first, and shown only after the Mac answers that it had not started.
    /// `stops` is the Stop of the reply being prepared for it, which also ends that reply.
    @discardableResult
    func takeBack(_ turnID: String, conversation: Int64, stops: Bool = false) async -> TakeBackEnd {
        guard !inFlight.contains(turnID) else {
            guard stops, rows[turnID]?.state == .takingBack else { return .unanswered }
            return await stopBeside(turnID, conversation: conversation)
        }
        if rows[turnID] == nil, let record = record(conversation), let entry = record.taken?.first(where: { $0.turnID == turnID }) {
            rows[turnID] = made(entry, conversation, in: record)
        }
        guard var row = rows[turnID] else { return .unanswered }
        guard row.state == .waiting || row.state == .takingBack else { return .returned }
        row.state = .takingBack
        row.askedByOwner = true
        settled.remove(turnID)
        guard isDurable, save(row) else {
            // Not kept past this run: the Mac's row is the only lasting copy, and a kill after the answer would lose the
            // text. Nothing is asked.
            row.state = .waiting
            row.askedByOwner = false
            rows[turnID] = row
            let failure = ChatActionFailure(reason: nil, message: ChatSendCoordinator.couldNotSend)
            center?.drafts.setNotice(failure.message, conversation: conversation)
            return .refused(failure)
        }
        return await ask(turnID, stops: stops)
    }

    /// A plain cancel beside the Take back on its way, so a Stop is not lost. It gives no text back itself.
    private func stopBeside(_ turnID: String, conversation: Int64) async -> TakeBackEnd {
        guard let center else { return .unanswered }
        switch await center.sending.request(TuneCancelParams(conversationID: conversation, turnID: turnID)) {
        case .applied:
            rowDeletedByStop(turnID, conversation: conversation)
            return .stopped
        case let .failed(failure): return .refused(failure)
        case .lost: return .unanswered
        }
    }

    /// The applied plain cancel deleted the Mac's row. A Take back still out is marked; one already refused (or lost) is
    /// asked again, so the text comes back.
    private func rowDeletedByStop(_ turnID: String, conversation: Int64) {
        if inFlight.contains(turnID) {
            deletedByStop.insert(turnID)
            return
        }
        guard let row = rows[turnID], row.state == .waiting || row.state == .takingBack else { return }
        // This Take back's refusal line no longer holds; a line that took its place stays.
        if let line = refusalLines[conversation], line.turnID == turnID, center?.drafts.draft(conversation).notice == line.text {
            center?.drafts.setNotice(nil, conversation: conversation)
        }
        settled.remove(turnID)
        change(turnID) {
            $0.state = .takingBack
            $0.askedByOwner = true
        }
        step()
    }

    @discardableResult
    private func ask(_ turnID: String, stops: Bool = false) async -> TakeBackEnd {
        guard let center, let row = rows[turnID], inFlight.insert(turnID).inserted else { return .unanswered }
        let conversation = row.conversationID
        let isDone = TuneCancelParams(conversationID: conversation, turnID: turnID, waiting: true)
        var echo = await center.sending.request(stops ? TuneCancelParams(conversationID: conversation, turnID: turnID) : isDone)
        if stops, case .applied = echo, rows[turnID]?.state == .takingBack {
            // A plain cancel answers the same for a message it deleted and for a reply it stopped after the message was in
            // the chat. The Mac says which: only the first gives the text back.
            echo = await center.sending.request(isDone)
        }
        inFlight.remove(turnID)
        let rowGone = deletedByStop.remove(turnID) != nil
        guard let now = rows[turnID] else { return .inChat }
        let isLate = now.state != .takingBack
        switch echo {
        case let .applied(result):
            if isLate {
                // It failed to start meanwhile and its text came back that way: one copy.
                change(turnID) { $0.deletedOnMac = true }
                return .returned
            }
            if case .bool(true)? = result?["already"] {
                remove(turnID)
                return .inChat
            }
            giveBack(turnID)
            return .returned
        case let .failed(failure):
            guard let reason = failure.reason, !isLate else { return .unanswered }
            if reason == .notFound {
                giveBack(turnID)
                return .returned
            }
            // Refused, but the Mac has no row to leave waiting: asked again, once. A second refusal leaves the bubble waiting
            // until another Take back or a relaunch.
            if rowGone { return await ask(turnID) }
            settled.insert(turnID)
            change(turnID) {
                $0.state = .waiting
                $0.askedByOwner = false
            }
            center.drafts.setNotice(failure.message, conversation: conversation)
            refusalLines[conversation] = (turnID, failure.message)
            return .refused(failure)
        case .lost:
            return .unanswered
        }
    }

    /// Asked by the owner, only its files need a word. Found gone from the Mac's list, its return needs a reason.
    private func giveBack(_ turnID: String) {
        change(turnID) {
            $0.state = .owed
            let aboutFiles = $0.hadFiles ? WatchmanPhoneText.attachAgain : nil
            $0.line = $0.askedByOwner ? aboutFiles : WatchmanPhoneText.couldNotStart("", hadFiles: $0.hadFiles)
            $0.deletedOnMac = true
        }
        step()
    }

    /// The phone has the text of a message that could not start: the Mac deletes its row, so it is not told again.
    private func deleteFailed(_ turnID: String) async {
        guard let center, let row = rows[turnID], inFlight.insert(turnID).inserted else { return }
        let echo = await center.sending.request(TuneCancelParams(conversationID: row.conversationID, turnID: turnID))
        inFlight.remove(turnID)
        switch echo {
        case .applied: change(turnID) { $0.deletedOnMac = true }
        case let .failed(failure):
            if failure.reason == .notFound {
                change(turnID) { $0.deletedOnMac = true }
            } else if failure.reason != nil {
                settled.insert(turnID)
            }
        case .lost: break
        }
    }

    // MARK: - The session's screen

    /// The chat `watchman_chat_start` answered for a session's goal: also of each session the goal was shown by since.
    func started(_ conversation: Int64, session: Int64, goal: Int64) {
        var session = session
        remember(session: session, conversation: conversation)
        while let move = moves.removeValue(forKey: session), move.goal == goal {
            session = move.to
            remember(session: session, conversation: conversation)
        }
    }

    func remember(session: Int64, conversation: Int64) {
        guard chats[session] != conversation else { return }
        chats[session] = conversation
        do {
            try copy.saveWatchmanChat(session: session, conversation: conversation)
        } catch {
            Self.log("Watchman chat not kept", error)
        }
    }

    /// The goal `old` showed is shown by `new` now: its chat is the goal's, so its returns are told there too.
    func carryChat(of goal: Int64, from old: Int64, to new: Int64) {
        if let chat = chats[old] {
            moves[old] = nil
            remember(session: new, conversation: chat)
        } else {
            moves[old] = (goal, new)
        }
    }

    /// The session's screen opened: the record of the chat it is known to have, so a message that could not start comes
    /// back there too. No chat is started for it.
    func requestRecord(session: Int64) {
        guard let conversation = chats[session], let center, center.isReachable else { return }
        let sender = center.sender
        Task {
            do {
                try await sender(TuneFeedRequestParams(conversationID: conversation, purpose: .open))
            } catch {
                Self.log("record request not queued", error)
            }
        }
    }

    /// The session screen's line for a message that came back while its chat was closed; nil once the owner knows.
    func returnedLine(session: Int64) -> String? {
        guard let chat = chats[session] else { return nil }
        let unseen = rows.values.filter {
            $0.conversationID == chat && $0.state == .owed && $0.line != nil && !$0.askedByOwner && !$0.announced
        }
        guard !unseen.isEmpty else { return nil }
        let hasText = unseen.contains { !Self.isBlank($0.text) }
        return hasText ? WatchmanPhoneText.messageReturned : WatchmanPhoneText.messageReturnedFiles
    }

    func dismissReturnedLine(session: Int64) {
        if let chat = chats[session] { seen(chat) }
    }

    /// The owner sees the chat, with its text and the line over the field.
    func seen(_ conversation: Int64) {
        for row in rows.values where row.conversationID == conversation && row.state == .owed {
            change(row.turnID) {
                $0.announced = true
                // Files alone have no text to send or remove: told once, they are done.
                if Self.isBlank($0.text), placed.contains($0.turnID) { $0.state = .used }
            }
        }
    }

    private func announceShown(_ center: ChatsCenter) {
        for chat in Set(rows.values.map(\.conversationID)) where center.isTuneChatShown(chat) { seen(chat) }
    }

    // MARK: - Keeping

    private func change(_ turnID: String, _ change: (inout ChatTakenRow) -> Void) {
        guard var row = rows[turnID] else { return }
        change(&row)
        if row != rows[turnID] { save(row) }
    }

    @discardableResult
    private func save(_ row: ChatTakenRow) -> Bool {
        if rows[row.turnID] != row { rows[row.turnID] = row }
        do {
            try copy.saveTaken(row)
            unsaved.remove(row.turnID)
            return true
        } catch {
            unsaved.insert(row.turnID)
            Self.log("taken message not kept", error)
            return false
        }
    }

    private func remove(_ turnID: String) {
        rows[turnID] = nil
        placed.remove(turnID)
        carried.remove(turnID)
        unsaved.remove(turnID)
        do {
            try copy.deleteTaken(turnID)
        } catch {
            Self.log("taken message not deleted", error)
        }
    }

    nonisolated private static func log(_ what: String, _ error: Error) {
        logger.error("\(what, privacy: .public): \(String(describing: type(of: error)), privacy: .public)")
    }
}
