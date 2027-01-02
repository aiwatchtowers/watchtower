import Foundation
import GRDB
import Observation
import WatchtowerCore

/// Types a Discuss thread's question into the author's session
/// (`SpecReviewThreadCenter`); `SessionLineDelivery` in the app, a fake in
/// tests. The same contract as `SpecReviewLineDelivering`: a held or queued
/// line is not kept, the center tries it again on its next poll; `.noSession`
/// only when the session is surely gone.
@MainActor
protocol SpecReviewQuestionDelivering: AnyObject {
    func deliverSpecReviewQuestion(
        _ line: String,
        questionID: Int64,
        sessionID: Int64,
        onHeldEvent: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery
    /// The question closed before its line went: a line filed after it in
    /// the session's order may go now.
    func forgetSpecReviewQuestion(questionID: Int64)
    /// What a line left typed says in place of "press Return" (`SessionLineDelivery.lookFirst`).
    func lookFirst(_ sessionID: Int64) -> String?
}

extension SpecReviewQuestionDelivering {
    func lookFirst(_ sessionID: Int64) -> String? { nil }
}

extension SessionLineDelivery: SpecReviewQuestionDelivering {
    /// In the session's spec review order (`SpecReviewLineOrder`), behind a
    /// round's findings line filed before it.
    func deliverSpecReviewQuestion(
        _ line: String, questionID: Int64, sessionID: Int64, onHeldEvent: @escaping (HeldEvent) -> Void
    ) async -> Delivery {
        await specReviewLines.send(line, key: .specReviewQuestion(questionID), sessionID: sessionID,
                                   onHeldEvent: onHeldEvent)
    }

    func forgetSpecReviewQuestion(questionID: Int64) {
        specReviewLines.forget(.specReviewQuestion(questionID))
    }
}

/// Files a thread's question and closes one it could not deliver
/// (`WorkbenchCLI` in the app: Go is the only writer of the questions).
@MainActor
protocol SpecReviewQuestionFiling {
    func specReviewQuestion(askID: Int64, itemKey: String, question: String) async throws -> Int64
    func specReviewCloseQuestion(id: Int64, reason: String) async throws
}

extension WorkbenchCLI: SpecReviewQuestionFiling {}

/// The Discuss threads' app-lifetime half (spec 2026-11-08 §3), owned by
/// `AppState` so it outlives the drawer:
/// - which threads are drawn open, so a thread left open is open again when
///   the ask is reopened;
/// - a thread agent's question to the author: filed through the CLI (Go
///   refuses a second open one in the thread; its words go to the thread),
///   then typed into the ask's session once, through the same per-session
///   spec review order as the loop's findings line (never mid-turn, never
///   over the owner's typing); a held or queued line is tried again on the
///   next poll; no session closes it (`--reason gone`);
/// - the 3 s poll of the questions, only while a thread has an open one;
/// - once a question is answered, expired or gone, the thread's agent gets
///   one follow-up turn with a notice row ("The author answered (question
///   #N): …", "The author did not answer", or — when this app run never saw
///   the question typed — "The question may not have reached the author");
///   a follow-up already present as that row is never sent again, so a
///   thread opened later picks up an answer that landed while the Desktop
///   was closed;
/// - the Fix comment fields drafted from a thread, by thread key, so closing
///   or switching the drawer keeps them for the app run;
/// - each thread's words that were not sent, in the same way.
///
/// Go writes the questions from another process, so GRDB observation never
/// fires: the poll re-reads them.
@MainActor
@Observable
final class SpecReviewThreadCenter {
    nonisolated static let pollInterval: Duration = .seconds(3)
    nonisolated static let notAnsweredNotice = "The author did not answer"
    /// An expired or gone question this app run never saw typed (filed
    /// before a restart, or its session ended first): it may never have
    /// reached the author.
    nonisolated static let notReachedNotice = "The question may not have reached the author"
    nonisolated static let typedNotice =
        "The question to the author is typed into their session — press Return there to send it."
    /// `typedNotice`, or why to look at the terminal before that Return.
    nonisolated static func typedNotice(lookFirst: String?) -> String {
        lookFirst.map { "The question to the author is typed into their session, not sent. \($0)" } ?? typedNotice
    }
    nonisolated static let copiedNotice =
        "The question to the author is copied — paste it into their session and press Return."

    nonisolated static func readFailedNotice(_ error: String) -> String {
        "Couldn't read the questions to the author: \(error). Watchtower keeps trying."
    }

    nonisolated static func answeredNotice(questionID: Int64, answer: String) -> String {
        "The author answered (question #\(questionID)): \(answer)"
    }

    nonisolated static func answeredPrompt(questionID: Int64, answer: String) -> String {
        """
        The author answered your question #\(questionID): \(answer)
        Finish your explanation with this answer.
        """
    }

    nonisolated static func notAnsweredPrompt(questionID: Int64) -> String {
        "The author did not answer your question #\(questionID). Continue without the answer."
    }

    /// Threads (conversation keys) drawn open.
    private(set) var openThreads: Set<String> = []
    /// Each polled thread's questions as last read, oldest first.
    private(set) var questions: [String: [SpecReviewQuestionRow]] = [:]
    /// The Fix comment fields drafted from a thread, by thread key
    /// (`SpecReviewModel.fixDrafts` reads its ask's).
    var fixDrafts: [String: SpecReviewFixDraft] = [:]
    /// The words in each thread's field that were not sent, by thread key
    /// (`SpecReviewModel.threadDrafts` reads its ask's). Not observed: the
    /// field holds what it shows, and `setDraft` tells the other screens. An
    /// entry goes when its words are sent or erased, and with its review
    /// (`dropEndedDrafts`).
    @ObservationIgnored var threadDrafts: [String: String] = [:]
    /// The open review screens: two windows may show one thread.
    @ObservationIgnored private let screens = NSHashTable<SpecReviewModel>.weakObjects()

    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let cli: any SpecReviewQuestionFiling
    @ObservationIgnored private let delivery: any SpecReviewQuestionDelivering
    @ObservationIgnored private let pollInterval: Duration
    @ObservationIgnored private let sleep: (Duration) async throws -> Void
    @ObservationIgnored private var pollTask: Task<Void, Never>?
    @ObservationIgnored private var pollGeneration = 0
    /// Each thread's chat in the app's center, made again when the idle
    /// sweep let it go.
    @ObservationIgnored private var engines: [String: @MainActor () -> EmbeddedChatEngine?] = [:]
    /// Questions filed this run and not typed yet, by id.
    @ObservationIgnored private var undelivered: [Int64: PendingQuestion] = [:]
    /// Threads whose questions the poll reads.
    @ObservationIgnored private var watched: Set<String> = []
    /// Questions whose follow-up this run handled.
    @ObservationIgnored private var followedUp: Set<Int64> = []
    /// Questions this run saw typed (or copied) into the author's session.
    @ObservationIgnored private var delivered: Set<Int64> = []
    /// Lines for a thread whose chat is not loaded: shown when it registers.
    @ObservationIgnored private var pendingNotices: [String: [String]] = [:]
    /// Threads with a question being filed.
    @ObservationIgnored private var filing: Set<String> = []
    /// Threads told their read failed, until their own next successful
    /// read: each thread hears of a streak once, whichever read (a poll or
    /// `followUpNow`) failed first for it. Writers: both reads, on the main
    /// actor; a success removes only the threads it read.
    @ObservationIgnored private var failing: Set<String> = []
    /// Tests only: runs before `followUpNow` reads, so a test can hold a
    /// registration's pass with the chat already installed. nil in the app.
    @ObservationIgnored var beforeThreadRead: (@MainActor (String) async -> Void)?
    /// Numbers each read of the questions, taken as it starts.
    @ObservationIgnored private var readCounter = 0
    /// The number of the read each thread's `questions` came from. Two
    /// writers publish a thread's questions — the poll (every watched
    /// thread) and `followUpNow` (one thread) — and each awaits its read,
    /// and the poll also its deliveries, before it publishes: the read that
    /// started last wins, so an older pass never puts back an "open" row a
    /// newer one saw answered.
    @ObservationIgnored private var publishedRead: [String: Int] = [:]
    /// Whose context each thread's chat runs on: the `turns` of the
    /// `SpecReviewThreadContext` a screen last installed in it. A closed
    /// drawer's late reading can install an older one over a newer screen's.
    @ObservationIgnored private var installed: [String: Installed] = [:]
    /// The chat each thread's context was last installed in, held weakly:
    /// Watchtower's lines (`tell`) go there whoever's context it runs on —
    /// a line is no turn, so it needs no ownership. Used only while it is
    /// still its center's loaded engine for its key: one the idle sweep let
    /// go (maybe still draining) is never shown again, so its lines go to
    /// `engines` or `pendingNotices` instead.
    @ObservationIgnored private var installedChats: [String: WeakChat] = [:]

    /// Workbenches that are gone (their ids are never given again): no chat is made under one.
    private var removedWorkbenches: Set<Int64> = []

    private struct Installed {
        let turns: ObjectIdentifier
        /// The result the context was read for (`SpecReviewRow.resultFingerprint`).
        let result: Int?
    }

    private struct WeakChat {
        weak var chat: EmbeddedChatEngine?
        weak var chats: EmbeddedChatCenter?

        /// The chat while its center still holds it for its key.
        @MainActor var live: EmbeddedChatEngine? {
            guard let chat, let loaded = chats?.loaded(chat.spec.key), loaded === chat else { return nil }
            return chat
        }
    }

    private struct PendingQuestion {
        let id: Int64
        let thread: String
        let sessionID: Int64
        let line: String
    }

    init(
        dbPool: DatabasePool,
        cli: any SpecReviewQuestionFiling,
        delivery: any SpecReviewQuestionDelivering,
        pollInterval: Duration = SpecReviewThreadCenter.pollInterval,
        sleep: @escaping (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    ) {
        self.dbPool = dbPool
        self.cli = cli
        self.delivery = delivery
        self.pollInterval = pollInterval
        self.sleep = sleep
    }

    // MARK: - Open threads

    func isOpen(_ thread: String) -> Bool { openThreads.contains(thread) }

    func setOpen(_ thread: String, _ open: Bool) {
        if open { openThreads.insert(thread) } else { openThreads.remove(thread) }
    }

    // MARK: - Threads and questions

    /// A thread's chat exists (a screen opened it): its questions are read,
    /// and a follow-up for one closed while the Desktop was away or the
    /// chat was let go is sent now. That pass reads this thread only
    /// (`followUpNow`): the screen's Send waits for it, so it never waits
    /// on another thread's line being typed into a session — the poll
    /// started here does that.
    ///
    /// `turns` names the context the registering screen installed: when
    /// another screen installed its own since (`noteInstalled`), this late
    /// registration changes nothing — the resolver it brings could never
    /// hand out the chat, and it would replace the installed screen's. The
    /// screen installed last wins; nil (tests) always registers.
    func register(
        thread: String, turns: SpecReviewThreadTurns? = nil, engine: @escaping @MainActor () -> EmbeddedChatEngine?
    ) async {
        if let turns, !isInstalled(thread: thread, turns: turns) { return }
        engines[thread] = engine
        watched.insert(thread)
        if let notices = pendingNotices.removeValue(forKey: thread) {
            for notice in notices { tell(thread, notice) }
        }
        await followUpNow(thread: thread)
        startPolling()
    }

    /// A thread's reply ended with a question for the author: it is filed
    /// (Go's refusal, such as "a question is already open in this thread",
    /// goes to the thread instead) and typed into `sessionID`.
    func askAuthor(askID: Int64, sessionID: Int64?, itemKey: String, thread: String, question: String) async {
        guard !filing.contains(thread) else { return }
        filing.insert(thread)
        defer { filing.remove(thread) }
        let id: Int64
        do {
            id = try await cli.specReviewQuestion(askID: askID, itemKey: itemKey, question: question)
        } catch {
            NSLog("SpecReviewThread: ask %lld: filing a question failed: %@", askID, "\(error)")
            tell(thread, error.localizedDescription)
            return
        }
        watched.insert(thread)
        if let sessionID {
            let line = OwnerAskPrompt.specReviewQuestionLine(askID: askID, questionID: id, question: question)
            undelivered[id] = PendingQuestion(id: id, thread: thread, sessionID: sessionID, line: line)
        } else {
            // Go files only for an ask with a session; one the app does not
            // see cannot be typed anywhere.
            await close(id)
        }
        await poll()
        startPolling()
    }

    /// One try of a question's line; true when it closed the question (its
    /// session is gone).
    private func deliverQuestion(_ pending: PendingQuestion) async -> Bool {
        var ended = false
        let sent = await delivery.deliverSpecReviewQuestion(pending.line, questionID: pending.id,
                                                            sessionID: pending.sessionID) { [weak self] event in
            guard case let .tried(end) = event else { return }
            ended = true
            self?.returnEnded(pending, end)
        }
        switch sent {
        case .submitted:
            undelivered[pending.id] = nil
            delivered.insert(pending.id)
        case .typed:
            // In the session, not sent: the owner presses Return.
            undelivered[pending.id] = nil
            delivered.insert(pending.id)
            tell(pending.thread, Self.typedNotice(lookFirst: delivery.lookFirst(pending.sessionID)))
        case .returnHeld:
            // The session host sends it; `returnEnded` hears if it does not, maybe before this answer.
            guard !ended else { break }
            undelivered[pending.id] = nil
            delivered.insert(pending.id)
        case .copied:
            undelivered[pending.id] = nil
            delivered.insert(pending.id)
            tell(pending.thread, Self.copiedNotice)
        case .unknown:
            // It may have reached the author: never sent again (P25).
            undelivered[pending.id] = nil
            delivered.insert(pending.id)
            tell(pending.thread, SessionLineDelivery.reviewUnknownNote)
        case .held, .queued:
            break
        case .noSession:
            undelivered[pending.id] = nil
            await close(pending.id)
            return true
        }
        return false
    }

    /// How the Return the host held for a question's line ended. `.noSession`:
    /// its run ended with nothing sent, so the next pass tries it again (a
    /// gone session closes the question there).
    private func returnEnded(_ pending: PendingQuestion, _ end: SessionLineDelivery.Delivery) {
        switch end {
        case .held, .queued, .returnHeld:
            return
        case .noSession:
            delivered.remove(pending.id)
            undelivered[pending.id] = pending
            startPolling()
            return
        case .submitted:
            break
        case .typed:
            tellIfOpen(pending, Self.typedNotice(lookFirst: delivery.lookFirst(pending.sessionID)))
        case .copied:
            tellIfOpen(pending, Self.copiedNotice)
        case .unknown:
            // It may have reached the author: never sent again (P25).
            tellIfOpen(pending, SessionLineDelivery.reviewUnknownNote)
        }
        undelivered[pending.id] = nil
        delivered.insert(pending.id)
    }

    /// `tell`, for the end of a held Return: it may come late, and is said only
    /// while its question is still the thread's open one, or it would read as
    /// the next one's. A question not read yet counts as open.
    private func tellIfOpen(_ pending: PendingQuestion, _ notice: String) {
        let rows = questions[pending.thread] ?? []
        let closed = rows.contains { $0.id == pending.id && $0.state != .open }
        let newer = rows.contains { $0.id > pending.id }
            || undelivered.values.contains { $0.thread == pending.thread && $0.id > pending.id }
        guard !closed, !newer else { return }
        tell(pending.thread, notice)
    }

    /// One pass: types the questions not typed yet, then sends the
    /// follow-up of each question that closed. Not private: tests drive it.
    func poll() async {
        var readNumber = nextRead()
        var readThreads = pollThreads()
        var rows = await read(readThreads)
        guard let before = rows else { return }
        var closed = false
        for pending in undelivered.values.sorted(by: { $0.id < $1.id }) {
            guard !Task.isCancelled else { return }
            guard before.first(where: { $0.id == pending.id })?.state == .open else {
                undelivered[pending.id] = nil
                delivery.forgetSpecReviewQuestion(questionID: pending.id)
                continue
            }
            if await deliverQuestion(pending) { closed = true }
        }
        if closed {
            readNumber = nextRead()
            readThreads = pollThreads()
            rows = await read(readThreads)
        }
        guard let all = rows else { return }
        // A thread read again since (`followUpNow`) keeps that newer read:
        // neither its questions nor its follow-ups come from this one.
        let byThread = Dictionary(grouping: all, by: \.thread).filter { publish($0.value, thread: $0.key, read: readNumber) }
        for (_, threadRows) in byThread {
            for row in threadRows where row.state != .open { followUp(row, in: threadRows) }
        }
        // Which threads the next poll reads, per thread under the same
        // check: a thread this poll did not read (registered meanwhile) or
        // one read again since keeps what that newer pass set. Writers of
        // `watched`: `register` and `askAuthor` add, this pass reconciles.
        let open = Set(all.filter { $0.state == .open }.map(\.thread)).union(undelivered.values.map(\.thread))
        for thread in readThreads where publishedRead[thread, default: 0] <= readNumber {
            if open.contains(thread) { watched.insert(thread) } else { watched.remove(thread) }
        }
    }

    func start() {
        startPolling()
    }

    /// A screen installed its context (`turns`) in `thread`'s chat, `chat`:
    /// Watchtower's lines for the thread go there from now on, the ones
    /// kept while no chat was known first. `result`: what the context was read for.
    func noteInstalled(
        thread: String,
        turns: SpecReviewThreadTurns,
        result: Int? = nil,
        chat: EmbeddedChatEngine,
        in chats: EmbeddedChatCenter
    ) {
        installed[thread] = Installed(turns: ObjectIdentifier(turns), result: result)
        installedChats[thread] = WeakChat(chat: chat, chats: chats)
        for notice in pendingNotices.removeValue(forKey: thread) ?? [] { chat.appendLocal(role: "system", text: notice) }
    }

    /// Whether `thread`'s chat runs on the context whose `turns` these are.
    func isInstalled(thread: String, turns: SpecReviewThreadTurns) -> Bool {
        installed[thread]?.turns == ObjectIdentifier(turns)
    }

    /// Whether `thread`'s chat runs on a context read for `result`; true
    /// while no context is known.
    func isInstalled(thread: String, result: Int?) -> Bool {
        installed[thread].map { $0.result == result } ?? true
    }

    /// The workbench was deleted, or merged into another (`workbench merge` re-keyed its threads, their messages and
    /// their saved words): its chats stop without a word. The words typed in the threads stay for `addScreen`, those
    /// returned to a chat ahead of them; the ones still waiting come back from the saved row. The poll lets
    /// go of its questions, which it no longer finds under the old key.
    func workbenchRemoved(_ id: Int64) {
        removedWorkbenches.insert(id)
        for (thread, held) in installedChats where thread.hasPrefix("\(id):") {
            installed[thread] = nil
            engines[thread] = nil
            installedChats[thread] = nil
            if let chat = held.live, !chat.draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                threadDrafts[thread] = threadDrafts[thread].map { "\(chat.draft)\n\($0)" } ?? chat.draft
                chat.draft = ""
            }
            held.chats?.dropContext(type: SpecReviewThreadKey.contextType, id: thread)
        }
    }

    /// Whether `id` is gone: a screen still open on it makes no chat.
    func isRemoved(workbenchID id: Int64) -> Bool { removedWorkbenches.contains(id) }

    // MARK: - Unsent words

    /// A screen wrote `thread`'s draft (nil: sent or erased): the others
    /// show it. The screen itself is not told, as its field holds the words.
    func setDraft(_ thread: String, _ text: String?, from screen: SpecReviewModel) {
        guard threadDrafts[thread] != text else { return }
        threadDrafts[thread] = text
        for other in screens.allObjects where other !== screen { other.draftChangedElsewhere(thread: thread) }
    }

    /// A review screen read its ask: it follows the drafts of its threads.
    /// The review's drafts under another workbench's id (a merge re-keyed
    /// its threads) move to this one's, ahead of what is there.
    func addScreen(_ screen: SpecReviewModel) {
        screens.add(screen)
        let (bench, review) = ("\(screen.ask.projectID)", "\(screen.rootAskID)")
        for (thread, text) in threadDrafts {
            let parts = thread.split(separator: ":", maxSplits: 2).map(String.init)
            guard parts.count == 3, parts[1] == review, parts[0] != bench else { continue }
            threadDrafts[thread] = nil
            let moved = "\(bench):\(review):\(parts[2])"
            threadDrafts[moved] = threadDrafts[moved].map { "\(text)\n\($0)" } ?? text
        }
    }

    /// Drops the unsent words of the reviews that are over
    /// (`SpecReviewThreadQueries.endedReviews`): no screen shows them again.
    /// Run as a screen opens. A failed read drops nothing.
    func dropEndedDrafts() async {
        // A thread key: `<workbench>:<first ask>:<item>`.
        func review(_ thread: String) -> Int64? {
            let parts = thread.split(separator: ":", maxSplits: 2)
            return parts.count == 3 ? Int64(parts[1]) : nil
        }
        let reviews = Set(threadDrafts.keys.compactMap(review))
        guard !reviews.isEmpty else { return }
        do {
            let ended = try await dbPool.read { try SpecReviewThreadQueries.endedReviews($0, rootAskIDs: Array(reviews)) }
            threadDrafts = threadDrafts.filter { review($0.key).map { !ended.contains($0) } ?? true }
        } catch {
            NSLog("SpecReviewThread: reading which reviews are over failed: %@", "\(error)")
        }
    }

    /// Whether `thread` has a question the author may answer: only such a
    /// thread can get a follow-up.
    func awaitsAnswer(_ thread: String) -> Bool {
        watched.contains(thread)
    }

    /// Reads `thread`'s questions now and sends the follow-up of each one
    /// that closed: that thread only, nothing typed into a session, so it
    /// never waits for another thread's delivery. A failed read is logged;
    /// the next poll reads it again.
    func followUpNow(thread: String) async {
        let readNumber = nextRead()
        await beforeThreadRead?(thread)
        let rows: [SpecReviewQuestionRow]
        do {
            rows = try await dbPool.read { db in try SpecReviewThreadQueries.questions(db, threads: [thread]) }
        } catch {
            NSLog("SpecReviewThread: reading a thread's questions failed: %@", "\(error)")
            // Said in the thread at once (once per streak, as the poll does):
            // a registration's failed read shows now, not a poll later.
            if failing.insert(thread).inserted { tell(thread, Self.readFailedNotice(error.localizedDescription)) }
            return
        }
        failing.remove(thread)
        guard publish(rows, thread: thread, read: readNumber) else { return }
        for row in rows where row.state != .open { followUp(row, in: rows) }
    }

    func stop() {
        pollGeneration += 1
        pollTask?.cancel()
        pollTask = nil
    }

    // MARK: - Private

    private func nextRead() -> Int {
        readCounter += 1
        return readCounter
    }

    /// Publishes `thread`'s questions from read number `read`, unless a
    /// read that started later published them already (`publishedRead`).
    private func publish(_ rows: [SpecReviewQuestionRow], thread: String, read: Int) -> Bool {
        guard publishedRead[thread, default: 0] <= read else { return false }
        publishedRead[thread] = read
        // A thread with no questions gets no entry (none was read before).
        if (questions[thread] ?? []) != rows { questions[thread] = rows }
        return true
    }

    /// The threads a poll reads: the watched ones and those with a line
    /// still to type.
    private func pollThreads() -> Set<String> {
        watched.union(undelivered.values.map(\.thread))
    }

    /// `threads`' questions; nil when the read failed: logged and said in
    /// each of them once per streak of failures.
    private func read(_ threadSet: Set<String>) async -> [SpecReviewQuestionRow]? {
        let threads = Array(threadSet)
        guard !threads.isEmpty else { return [] }
        do {
            let rows = try await dbPool.read { db in try SpecReviewThreadQueries.questions(db, threads: threads) }
            failing.subtract(threads)
            return rows
        } catch {
            let fresh = threads.sorted().filter { failing.insert($0).inserted }
            if !fresh.isEmpty { NSLog("SpecReviewThread: read failed: %@", "\(error)") }
            for thread in fresh { tell(thread, Self.readFailedNotice(error.localizedDescription)) }
            return nil
        }
    }

    /// A line from Watchtower in the thread: in its chat when one is
    /// loaded — the installed one first, whoever's context it runs on (a
    /// read-only thread's too) — else when a context is next installed or
    /// the thread next registers.
    private func tell(_ thread: String, _ notice: String) {
        if let engine = installedChats[thread]?.live ?? engines[thread]?() {
            engine.appendLocal(role: "system", text: notice)
        } else {
            pendingNotices[thread, default: []].append(notice)
        }
    }

    /// Closes a question that cannot be typed. A failure (it was answered
    /// or expired meanwhile: "the question is closed") is logged; the next
    /// read shows what it is.
    private func close(_ id: Int64) async {
        do {
            try await cli.specReviewCloseQuestion(id: id, reason: "gone")
        } catch {
            NSLog("SpecReviewThread: question %lld: close failed: %@", id, "\(error)")
        }
    }

    /// The thread's agent turns to a closed question: its notice row, then a
    /// follow-up turn. Skipped when that row is already in the thread (an
    /// earlier run sent it) or no chat of the thread is known this run (the
    /// next `register` sends it).
    private func followUp(_ row: SpecReviewQuestionRow, in threadRows: [SpecReviewQuestionRow]) {
        guard !followedUp.contains(row.id), let engine = engines[row.thread]?() else { return }
        let notices = engine.messages.map(\.message).filter { $0.role == "system" }.map(\.text)
        let notice: String
        let prompt: String
        let alreadySent: Bool
        switch row.state {
        case .answered:
            notice = Self.answeredNotice(questionID: row.id, answer: row.answer)
            prompt = Self.answeredPrompt(questionID: row.id, answer: row.answer)
            alreadySent = notices.contains(notice)
        case .expired, .gone:
            notice = delivered.contains(row.id) ? Self.notAnsweredNotice : Self.notReachedNotice
            prompt = Self.notAnsweredPrompt(questionID: row.id)
            // The notice names no question: the n-th unanswered one is sent
            // when the thread holds fewer than n such rows (of either wording).
            let unanswered = threadRows.filter { $0.state == .expired || $0.state == .gone }
            let index = unanswered.firstIndex { $0.id == row.id } ?? 0
            let sent = notices.filter { $0 == Self.notAnsweredNotice || $0 == Self.notReachedNotice }.count
            alreadySent = index < sent
        case .open, .unknown:
            return
        }
        followedUp.insert(row.id)
        guard !alreadySent else { return }
        engine.sendFollowUp(prompt: prompt, notice: notice)
    }

    private func startPolling() {
        guard pollTask == nil, !watched.isEmpty || !undelivered.isEmpty else { return }
        pollGeneration += 1
        let generation = pollGeneration
        pollTask = Task { [weak self, pollInterval, sleep] in
            while !Task.isCancelled {
                try? await sleep(pollInterval)
                guard !Task.isCancelled, let self else { return }
                await self.poll()
                if self.watched.isEmpty, self.undelivered.isEmpty { break }
            }
            if let self, self.pollGeneration == generation { self.pollTask = nil }
        }
    }
}
