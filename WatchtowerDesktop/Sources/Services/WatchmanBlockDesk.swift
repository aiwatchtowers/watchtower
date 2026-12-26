import Accessibility
import Foundation
import Observation
import WatchtowerCore

/// One press on a blocked task: the CLI verb behind it.
enum WatchmanBlockAction: Equatable, Sendable {
    /// `seen`, here and below: the key of the question on screen ("" = an older CLI gave none), so nothing is done when
    /// another one stands there by now.
    case allow(item: Int64, seen: String)
    case deny(item: Int64, note: String, seen: String)
    case retry(item: Int64)
    /// `watchman block <verb> <target>`.
    case task(verb: String, target: Int64, note: String, seen: String)

    var arguments: [String] {
        switch self {
        case let .allow(item, seen): ["watchman", "guard", "allow", String(item)] + Self.seenFlag(seen) + ["--json"]
        case let .deny(item, note, seen):
            ["watchman", "guard", "deny", String(item)] + Self.noteFlag(note) + Self.seenFlag(seen) + ["--json"]
        case let .retry(item): ["watchman", "guard", "retry", String(item), "--json"]
        case let .task(verb, target, note, seen):
            ["watchman", "block", verb, String(target)] + Self.noteFlag(note) + Self.seenFlag(seen) + ["--json"]
        }
    }

    private static func noteFlag(_ note: String) -> [String] { note.isEmpty ? [] : ["--note", note] }
    private static func seenFlag(_ seen: String) -> [String] { seen.isEmpty ? [] : ["--seen", seen] }
}

enum WatchmanSettleResult: Equatable, Sendable {
    /// `told`: the agent has the line; otherwise `later` says when it gets it ("" = an older CLI).
    case done(told: Bool, later: String = "")
    /// Somebody was first.
    case settled
    /// The pull request changed, or something else holds the task: nothing was done and the question is new.
    case moved
    case failed(String)

    /// The block is over, whoever ended it.
    var isEnded: Bool {
        switch self {
        case .done, .settled: true
        case .moved, .failed: false
        }
    }

    /// A reply that says `moved`, whatever its `ok`: nothing was done, and that is no failure.
    static func isMoved(_ reply: Data) -> Bool { Self(reply: reply) == .moved }

    /// The reply of a verb that did not fail. An older CLI's has no `told`: then nobody promises it.
    init(reply: Data) {
        // swiftlint:disable discouraged_optional_boolean
        struct Reply: Decodable {
            let settled: Bool?
            let moved: Bool?
            let told: Bool?
            let later: String?
        }
        // swiftlint:enable discouraged_optional_boolean
        guard let reply = try? JSONDecoder().decode(Reply.self, from: reply) else {
            self = .failed(WatchmanSessionCopy.replyUnreadable)
            return
        }
        if reply.settled == true {
            self = .settled
        } else if reply.moved == true {
            self = .moved
        } else {
            self = .done(told: reply.told == true, later: reply.later ?? "")
        }
    }
}

/// The presses on blocked tasks and stopped commands, for the panel's card and the journal's row (spec
/// 2026-12-25-watchman-fewer-handoffs, part 3): what is asked before a button runs, the note, the running action and
/// how it ended. `WatchmanCenter` owns it, so leaving the detail loses none of it.
@MainActor
@Observable
final class WatchmanBlockDesk {
    /// A question on screen: what holds the task, and the task (0 = none, a stop in the journal).
    struct Card: Equatable {
        let block: WatchmanBlock
        let target: Int64
        var inJournal = false

        /// A stopped command is one thing in the panel and in the journal: one press at a time over both.
        fileprivate var key: Key {
            block.row == WatchmanBlock.stopRow && block.itemID > 0 ? .item(block.itemID) : .task(target)
        }
        fileprivate var place: Place { inJournal ? .journal : .task(target) }
    }

    /// What the owner began on a question.
    struct Draft: Equatable {
        /// The pressed button that asks first, runs or failed; nil = the question's own buttons.
        var step: WatchmanBlock.Button?
        var note = ""
        var failure: String?
        /// The press is stored, or the question changed, and the new state is not read yet: only the read may be
        /// tried again, so no yes is given to a question that is not on screen.
        var unread = false
        fileprivate let seen: WatchmanBlock
        /// `failure` is the press's, not only a read's.
        fileprivate var pressFailed = false
        /// The press did not go through: its note stays while the question does, whatever its buttons are now.
        fileprivate var keepsNote = false

        fileprivate init(seen: WatchmanBlock) { self.seen = seen }

        /// What is left of it on the block that stands there now: the unsent note, when only the buttons changed.
        fileprivate func carried(to block: WatchmanBlock) -> Self {
            var next = Self(seen: block)
            if keepsNote, note != seen.prefill, seen.isSameQuestion(as: block) {
                next.note = note
                next.keepsNote = true
            }
            return next
        }
    }

    struct Notice: Equatable {
        let headline: String
        var detail: String?
        /// The question it is about, when that one is not on screen: the journal's row is gone, or the failed press
        /// was on another question.
        var about: String?
        var isFailure = false
        /// The agent did not start: the question it was for may be gone, so the notice offers the start itself.
        var start: Card?

        fileprivate var spoken: String { [about, headline, detail].compactMap(\.self).joined(separator: " ") }
    }

    /// Reads the new state after a press; the line of a failed read, nil once read.
    typealias Reread = () async -> String?
    /// Starts the task's agent; why nobody started, nil once one runs.
    typealias Start = () async -> String?

    fileprivate enum Key: Hashable { case item(Int64), task(Int64) }
    fileprivate enum Place: Hashable { case journal, task(Int64) }

    private var drafts: [Key: Draft] = [:]
    private var running: Set<Key> = []
    private var notices: [Place: Notice] = [:]
    /// A press that did not go through, by where it was made: its reason outlives the question it was made on, which
    /// the read after it may replace or take away.
    private struct Undone {
        let card: Card
        let line: String
        /// Start the agent again, whose agent did not start.
        var isStart = false
        /// The block was ended for that start: nobody works on the task and no card says so. Stays until one starts.
        var isLeftAlone = false

        var notice: Notice {
            Notice(headline: line, about: WatchmanBlockDesk.question(card), isFailure: true, start: isStart ? card : nil)
        }
    }

    private var undone: [Place: Undone] = [:]
    @ObservationIgnored private let settle: @MainActor (WatchmanBlockAction) async -> WatchmanSettleResult

    /// Says how a press ended to VoiceOver: the pressed button is gone by then.
    @ObservationIgnored var announce: @MainActor (String) -> Void = { AccessibilityNotification.Announcement($0).post() }

    init(settle: @escaping @MainActor (WatchmanBlockAction) async -> WatchmanSettleResult) {
        self.settle = settle
    }

    // MARK: - What the card shows

    /// What was begun on this very question; one that changed starts over.
    func draft(_ card: Card) -> Draft {
        guard let draft = drafts[card.key] else { return Draft(seen: card.block) }
        return draft.seen.asksTheSame(as: card.block) ? draft : draft.carried(to: card.block)
    }

    func isRunning(_ card: Card) -> Bool { running.contains(card.key) }

    /// Why the last press here did not go through; on another question than it was made on it is only said.
    func failure(_ card: Card) -> String? {
        if let line = draft(card).failure { return line }
        guard let last = undone[card.place], !card.inJournal || last.card.key == card.key,
              !last.isLeftAlone || last.card.block.isSameQuestion(as: card.block) else { return nil }
        return last.line
    }

    /// The same, when it was on another question than the one that stands here now: it names that one.
    func earlierFailure(_ card: Card) -> Notice? {
        guard draft(card).failure == nil, failure(card) != nil, let last = undone[card.place],
              !last.card.block.isSameQuestion(as: card.block) else { return nil }
        return last.notice
    }

    /// How the last press on the task ended. A failure is its card's to say while there is one (`isHeld`).
    func notice(task: Int64, isHeld: Bool = false) -> Notice? {
        notices[.task(task)] ?? (isHeld ? nil : undone[.task(task)]?.notice)
    }

    /// The journal's, over `rows`.
    func journalNotice(rows: [Card] = []) -> Notice? {
        if let notice = notices[.journal] { return notice }
        guard let last = undone[.journal], !rows.contains(where: { $0.key == last.card.key }) else { return nil }
        return last.notice
    }

    func dismissNotice(task: Int64) { dismiss(.task(task)) }
    func dismissJournalNotice() { dismiss(.journal) }

    /// He read it and left; the note stays with its question.
    private func dismiss(_ place: Place) {
        notices[place] = nil
        if undone[place]?.isLeftAlone != true { undone[place] = nil }
    }

    /// Somebody works on the task again, however it was started (`WorkbenchesViewModel.onWorkStarted`).
    func started(task: Int64) { undone = undone.filter { !$0.value.isStart || $0.value.card.target != task } }

    /// Answer, Decide and Start the agent again lead elsewhere (the view's links): a press too, so the last one's
    /// failure goes.
    func leave(_ card: Card) { undone[card.place] = nil }

    // MARK: - Presses

    func setNote(_ note: String, on card: Card) {
        guard !isRunning(card) else { return }
        var draft = draft(card)
        draft.note = note
        drafts[card.key] = draft
    }

    func cancel(_ card: Card) {
        guard !isRunning(card), !draft(card).unread else { return }
        drafts[card.key] = nil
        undone[card.place] = nil
    }

    /// A button of the question. Allow, Don't allow…, Can't do it… and Unblock ask first (`confirm`); the others run.
    /// `start` starts the agent once Start the agent again has ended the block (`startVerb`), and only then.
    func press(_ button: WatchmanBlock.Button, on card: Card, reread: Reread, start: Start = { nil }) async {
        var draft = draft(card)
        guard !isRunning(card), !draft.unread else { return }
        switch button {
        case .allow, .deny, .cant, .unblock:
            draft.step = button
            draft.failure = nil
            draft.pressFailed = false
            if button == .deny, draft.note.isEmpty { draft.note = card.block.prefill }
            drafts[card.key] = draft
            undone[card.place] = nil
        case .send where Self.trimmed(draft.note).isEmpty:
            return
        case .done, .goOn, .keep, .ask, .send, .retry:
            await run(button, card, draft, reread, start)
        case .startAgain where !card.block.startVerb.isEmpty:
            await run(button, card, draft, reread, start)
        case .startAgain:
            await startAgain(card, start)
        case .answer, .decide: // `leave`.
            return
        }
    }

    /// Starts the agent and nothing else: the block stays, or it was ended before (the button of the notice).
    func startAgain(_ card: Card, _ start: Start) async {
        guard !isRunning(card) else { return }
        running.insert(card.key)
        await launch(card, isLeftAlone: undone[card.place]?.isLeftAlone == true, start)
        running.remove(card.key)
    }

    private func launch(_ card: Card, isLeftAlone: Bool, _ start: Start) async {
        guard let reason = await start() else {
            undone[card.place] = nil
            return
        }
        let line = WatchmanSessionCopy.actionFailed(reason)
        undone[card.place] = Undone(card: card, line: line, isStart: true, isLeftAlone: isLeftAlone)
        announce(line)
    }

    /// The second press, and Try again after a failure.
    func confirm(_ card: Card, reread: Reread, start: Start = { nil }) async {
        let draft = draft(card)
        guard !isRunning(card), let step = draft.step ?? (draft.unread ? .retry : nil) else { return }
        await run(step, card, draft, reread, start)
    }

    private func run(_ button: WatchmanBlock.Button, _ card: Card, _ begun: Draft, _ reread: Reread, _ start: Start) async {
        let key = card.key
        var draft = begun
        if !draft.unread {
            guard let action = Self.action(button, card, note: Self.trimmed(draft.note)) else { return }
            draft.step = button
            draft.failure = nil
            draft.pressFailed = false
            drafts[key] = draft
            running.insert(key)
            notices[card.place] = nil
            undone[card.place] = nil
            let result = await settle(action)
            draft = after(result, button, card, draft)
            if button == .startAgain, result.isEnded { await launch(card, isLeftAlone: true, start) }
        }
        running.insert(key)
        drafts[key] = draft
        if let line = await reread() {
            // The press's own line says more than the read's.
            draft.failure = draft.failure ?? line
        } else {
            draft.unread = false
            if draft.step == nil, !draft.pressFailed { draft.failure = nil }
        }
        drafts[key] = draft.failure == nil && !draft.keepsNote ? nil : draft
        running.remove(key)
    }

    /// The draft once a press ended. The new state is to be read either way: a failure often means it changed.
    private func after(_ result: WatchmanSettleResult, _ button: WatchmanBlock.Button, _ card: Card, _ pressed: Draft) -> Draft {
        var draft = pressed
        switch result {
        case let .failed(reason):
            let line = WatchmanSessionCopy.actionFailed(reason)
            draft.failure = line
            draft.pressFailed = true
            draft.keepsNote = true
            // Its own button is the question's: they all stay.
            if button == .retry { draft.step = nil }
            undone[card.place] = Undone(card: card, line: line)
            announce(line)
        case .moved:
            draft.step = nil
            draft.keepsNote = !draft.note.isEmpty
        case .done, .settled:
            draft = Draft(seen: card.block)
        }
        draft.unread = true
        if let notice = Self.notice(result, after: button, card) {
            notices[card.place] = notice
            announce(notice.spoken)
        }
        return draft
    }

    static func trimmed(_ note: String) -> String { note.trimmingCharacters(in: .whitespacesAndNewlines) }

    private static func action(_ button: WatchmanBlock.Button, _ card: Card, note: String) -> WatchmanBlockAction? {
        let item = card.block.itemID
        func task(_ verb: String, note: String = "") -> WatchmanBlockAction? {
            card.target > 0 ? .task(verb: verb, target: card.target, note: note, seen: card.block.key) : nil
        }
        return switch button {
        case .allow: item > 0 ? .allow(item: item, seen: card.block.key) : nil
        case .deny: item > 0 ? .deny(item: item, note: note, seen: card.block.key) : nil
        case .retry: item > 0 ? .retry(item: item) : nil
        case .done: task("done")
        case .goOn: task("go-on")
        case .keep: task("keep")
        case .ask: task("ask")
        case .cant: task("cant", note: note)
        case .unblock: task("unblock", note: note)
        case .send: task("send", note: note)
        case .startAgain: task(card.block.startVerb)
        case .answer, .decide: nil
        }
    }

    /// The question by name. The general one is on many rows; its command is not.
    nonisolated private static func question(_ card: Card) -> String {
        HiddenCharacters.visible(card.block.showCommand ? card.block.command : card.block.lines.joined(separator: " "))
    }

    /// Go's words on when the agent reads the line, without the headline they begin with.
    private static func readLater(_ later: String) -> String {
        let headline = WatchmanSessionCopy.saved + " "
        let line = later.hasPrefix(headline) ? String(later.dropFirst(headline.count)) : later
        return line.isEmpty ? WatchmanSessionCopy.readLater : line
    }

    /// Keep waiting and Try again say nothing to the agent, and a changed question speaks for itself. A journal row
    /// that was answered leaves the list, as after Mark done.
    private static func notice(_ result: WatchmanSettleResult, after button: WatchmanBlock.Button, _ card: Card) -> Notice? {
        if button == .startAgain { return nil } // the agent's session comes on screen
        let about = card.inJournal ? question(card) : nil // its row may be gone
        switch result {
        case .settled: return Notice(headline: WatchmanSessionCopy.alreadySettled, about: about)
        case let .done(told, later):
            if button == .keep || button == .retry || (told && card.inJournal) { return nil }
            return Notice(headline: WatchmanSessionCopy.saved, detail: told ? nil : Self.readLater(later), about: about)
        case .moved, .failed: return nil
        }
    }
}
