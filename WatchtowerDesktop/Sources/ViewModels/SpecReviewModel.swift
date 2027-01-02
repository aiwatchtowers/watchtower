import Foundation
import Observation
import GRDB
import WatchtowerCore

/// A finding as one chapter lists it (named apart from Core's markable
/// `SpecReviewFinding`, which carries only the fields the answer needs).
enum SpecReviewChapterFinding: Equatable {
    case agreement(SpecReviewResult.Agreement)
    case decidedAlone(SpecReviewResult.DecidedAlone)
    case blindSpot(SpecReviewResult.BlindSpot)
    /// A finding the owner added from a Discuss thread (spec 2026-11-08 §3).
    case fromDiscussion(SpecReviewProposedFinding)

    var key: String {
        switch self {
        case let .agreement(f): f.key
        case let .decidedAlone(f): f.key
        case let .blindSpot(f): f.key
        case let .fromDiscussion(f): f.key
        }
    }

    var severity: SpecReviewSeverity? {
        switch self {
        case let .agreement(f): f.severity
        case let .decidedAlone(f): f.severity
        case let .blindSpot(f): f.severity
        case let .fromDiscussion(f): f.severity
        }
    }

    var chapter: String {
        switch self {
        case let .agreement(f): f.chapter
        case let .decidedAlone(f): f.chapter
        case let .blindSpot(f): f.chapter
        case let .fromDiscussion(f): f.chapter
        }
    }
}

/// One chapter of the Chapters phase: its slice of the document, the
/// findings and lens checks the reviewer filed under it, and whether the
/// owner marked it Viewed. Findings whose chapter key is unknown land in a
/// trailing chapter `other` titled Other, never dropped.
struct SpecReviewChapterVM: Equatable, Identifiable {
    static let otherKey = "other"

    let key: String
    let heading: String
    let excerpt: Substring
    let findings: [SpecReviewChapterFinding]
    let checks: [SpecReviewResult.Check]
    let viewed: Bool
    /// The reviewer's byte range of the snapshot (Go's `Chapter`); 0 for Other.
    var start = 0
    var end = 0
    /// Its Discuss thread's key (`hd:…`); empty for Other.
    var threadKey = ""

    var id: String { key }
}

/// Drives one review ask's spec-review screen: the reviewer's stored result,
/// the owner's marks, the 3 s poll while the reviewer runs, Run/Re-run
/// reviewer through the CLI, and Send/Approve through the ask's one answer
/// path (`OwnerAsksViewModel.answer`).
@MainActor
@Observable
final class SpecReviewModel {
    private(set) var row: SpecReviewRow?
    private(set) var marks: [String: SpecReviewMark] = [:]
    /// Findings the owner added to this ask from a Discuss thread (Go writes
    /// `spec_review_thread_findings`); they sit in their chapter, or Other.
    private(set) var threadFindings: [SpecReviewProposedFinding] = []
    /// The first ask of this ask's review chain: the middle part of its
    /// threads' keys (`SpecReviewThreadKey`). The ask itself until loaded.
    private(set) var rootAskID: Int64
    var phase: ReviewPhase = .meaning {
        // Answered questions fold away on the next step, never under the
        // owner's hand while they pick or type.
        didSet { if phase != oldValue, !questionsUnanswered { questionsOpen = false } }
    }
    /// The questions panel above the verdicts is unfolded.
    var questionsOpen = true
    var chapterKey: String?
    var lastError: String?
    /// The write of a mark `lastError` is about.
    @ObservationIgnored private var markError: (key: String, reason: String)?
    /// The footer's Approve asked to confirm (unmarked findings, or an
    /// unanswered dispute after an early end).
    var confirmingApprove = false
    /// The Discuss threads opened on this screen, by item key (spec
    /// 2026-11-08 §3); their chats live in `chats`.
    private(set) var threadStates: [String: SpecReviewThreadState] = [:]
    /// The questions the threads' agent put to the author (Go writes them).
    private(set) var threadQuestions: [SpecReviewQuestionRow] = []
    /// Item key → the finished messages its thread holds on disk.
    private(set) var threadMessageCounts: [String: Int] = [:]
    /// Fix drafts when the screen has no thread center (tests, previews).
    private var localFixDrafts: [String: SpecReviewFixDraft] = [:]
    /// Threads along the review chain whose item a re-run dropped, marked or
    /// not: readable under "From the previous run".
    private(set) var orphanThreads: [SpecReviewOrphanThread] = []
    /// The items whose thread has saved unsent messages that no chat has taken into its draft yet.
    private(set) var savedThreadQueues: Set<String> = []
    /// The current result's chapters as thread items (`hd:…`, heading), in
    /// order; hashed once when the result's chapters change.
    private(set) var chapterThreads: [(key: String, heading: String)] = []
    /// Unsent thread words when the screen has no thread center (tests, previews).
    @ObservationIgnored private var localThreadDrafts: [String: String] = [:]
    /// The reviews that are over were looked for (`dropEndedDrafts`, once per screen).
    @ObservationIgnored private var didDropEndedDrafts = false
    /// Numbers each thread reading (`SpecReviewThreadState.preparingID`).
    @ObservationIgnored var preparingCounter = 0
    /// The items whose Fix conclusion is still being drafted — past its
    /// timeout too, until the cancelled work has stopped.
    private(set) var draftingConclusions: Set<String> = []

    /// Counts, by item key, the times something other than this screen's
    /// composer rewrote a thread's draft (Stop put a withdrawn message back,
    /// the owner typed or sent in another window), so an open composer —
    /// which holds what it shows — takes it (`SpecReviewThreadContent.draftRestore`).
    private(set) var threadDraftRestores: [String: Int] = [:]

    /// The words in a thread's composer that were not sent, by item key.
    /// Held by the app's thread center (by thread key) when there is one, so
    /// they survive the page that drew the thread and the drawer. Screens on
    /// one thread share its entry: the last change wins, and returned words
    /// go ahead of it (`takeReturnedWords`).
    var threadDrafts: [String: String] {
        guard let threadCenter else { return localThreadDrafts }
        let prefix = threadContextID("")
        var out: [String: String] = [:]
        for (thread, text) in threadCenter.threadDrafts where thread.hasPrefix(prefix) {
            out[String(thread.dropFirst(prefix.count))] = text
        }
        return out
    }

    private func threadDraft(_ key: String) -> String {
        (threadCenter.map { $0.threadDrafts[threadContextID(key)] } ?? localThreadDrafts[key]) ?? ""
    }

    func setThreadDraft(_ key: String, _ text: String) {
        let kept = text.isEmpty ? nil : text
        if let threadCenter {
            threadCenter.setDraft(threadContextID(key), kept, from: self)
        } else {
            localThreadDrafts[key] = kept
        }
        asks.trackDiscussionDrafts(of: self)
    }

    /// Another screen changed the draft of `thread` (a thread key): this screen's open composer follows.
    func draftChangedElsewhere(thread: String) {
        let prefix = threadContextID("")
        guard thread.hasPrefix(prefix) else { return }
        threadDraftRestores[String(thread.dropFirst(prefix.count)), default: 0] += 1
    }

    /// What **Add to review** made of a thread's proposed finding, by
    /// `proposalKey`: added, or Go's refusal.
    private(set) var proposalStatuses: [String: SpecReviewProposedFinding.Status] = [:]

    @ObservationIgnored let ask: OwnerAsk
    @ObservationIgnored let dbPool: DatabasePool
    @ObservationIgnored private let chatWrites: ChatWrites
    @ObservationIgnored let cli: WorkbenchCLI
    /// The ask's draft and rendered snapshot; the chapter text writes its
    /// margin comments there, as **Read the spec** does.
    @ObservationIgnored let asks: OwnerAsksViewModel
    /// The app's embedded chats; nil: this screen has no Discuss threads.
    @ObservationIgnored let chats: EmbeddedChatCenter?
    /// The threads' app-lifetime half: open threads, questions to the
    /// author and their follow-ups.
    @ObservationIgnored let threadCenter: SpecReviewThreadCenter?
    /// The provider a thread opens on: the configured one, at its strong tier.
    @ObservationIgnored var configuredProvider: () -> AIProvider = {
        AIProvider.fromConfig(ConfigService().aiProvider)
    }
    @ObservationIgnored private let pollInterval: Duration
    @ObservationIgnored private let sleep: (Duration) async throws -> Void
    @ObservationIgnored private let now: () -> Date
    /// `SpecReviewMarkWrites.activity` just before the last load read the marks.
    @ObservationIgnored private var marksAsOf = 0
    /// How long **Fix** waits for the thread's conclusion.
    @ObservationIgnored let conclusionTimeout: Duration
    @ObservationIgnored nonisolated(unsafe) private var pollTask: Task<Void, Never>?
    /// Bumped on every start and stop, so a finishing Task clears `pollTask`
    /// only when it is still the current one.
    @ObservationIgnored private var pollGeneration = 0

    init(
        ask: OwnerAsk,
        dbPool: DatabasePool,
        cli: WorkbenchCLI,
        asks: OwnerAsksViewModel,
        chats: EmbeddedChatCenter? = nil,
        chatWrites: ChatWrites = .notReady,
        threadCenter: SpecReviewThreadCenter? = nil,
        pollInterval: Duration = .seconds(3),
        sleep: @escaping (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        now: @escaping () -> Date = Date.init,
        conclusionTimeout: Duration = .seconds(30)
    ) {
        self.ask = ask
        self.rootAskID = ask.id
        self.dbPool = dbPool
        self.chatWrites = chatWrites
        self.cli = cli
        self.asks = asks
        self.chats = chats
        self.threadCenter = threadCenter
        self.pollInterval = pollInterval
        self.sleep = sleep
        self.now = now
        self.conclusionTimeout = conclusionTimeout
    }

    deinit { pollTask?.cancel() }

    // MARK: - Loading and polling

    func load() async {
        let askID = ask.id
        marksAsOf = asks.markWrites.activity(askID: askID)
        do {
            let (row, marks, found, root) = try await dbPool.read { db in
                (try SpecReviewQueries.row(db, askID: askID), try SpecReviewQueries.marks(db, askID: askID),
                 try SpecReviewThreadQueries.threadFindings(db, askID: askID),
                 try SpecReviewThreadQueries.chainRoot(db, askID: askID))
            }
            // A finished author loop opens on its disputes (spec 2026-10-26 §6).
            if self.row == nil, row?.loop == .owner { phase = .wrapup }
            let resultChapters = row?.result?.chapters ?? []
            if resultChapters != (self.row?.result?.chapters ?? []) {
                chapterThreads = resultChapters.map { (SpecReviewThreadKey.chapterKey(heading: $0.heading), $0.heading) }
            }
            self.row = row
            self.marks = marks
            if found != threadFindings { threadFindings = found }
            rootAskID = root
            if chats != nil { threadCenter?.addScreen(self) }
            if chapterKey == nil || !chapters.contains(where: { $0.key == chapterKey }) {
                chapterKey = chapters.first?.key
            }
            // In the step that brought the new result: a drawn thread reads
            // it again before anything (an owner's message) can use the old one.
            refreshStaleThreads()
        } catch {
            lastError = "Could not read the spec review: \(error.localizedDescription)"
            return
        }
        // Words an earlier screen left, in a field or in a chat, count as
        // unsent again, now that this one can show them. A model without the
        // chats (the Stream Deck's) draws no threads.
        if chats != nil { asks.trackDiscussionDrafts(of: self) }
        await loadThreads()
        if chats != nil, !didDropEndedDrafts {
            didDropEndedDrafts = true
            await threadCenter?.dropEndedDrafts()
        }
    }

    var isReviewerActive: Bool { row?.status == .queued || row?.status == .running }
    var isPolling: Bool { pollTask != nil }

    /// Reloads every `pollInterval` while the reviewer is queued or running;
    /// ends by itself on done/failed/skipped. One Task, cancelled by
    /// `stopPolling` and deinit.
    func startPolling() {
        guard pollTask == nil, isReviewerActive else { return }
        pollGeneration += 1
        let generation = pollGeneration
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                guard let interval = self?.pollInterval, let sleep = self?.sleep else { return }
                try? await sleep(interval)
                guard !Task.isCancelled, let self else { return }
                await self.load()
                if !self.isReviewerActive { break }
            }
            if let self, self.pollGeneration == generation { self.pollTask = nil }
        }
    }

    /// After the first `load`: the reviewer is queued just after the ask is
    /// filed, so a missing row is looked for again (`missingRowChecks`
    /// times, one `pollInterval` apart), then the poll starts while the
    /// reviewer is queued or running. Returns once the poll is started (or
    /// not needed); cancelled with the caller's Task.
    func followReviewer() async {
        for _ in 0..<Self.missingRowChecks where row == nil {
            try? await sleep(pollInterval)
            guard !Task.isCancelled else { return }
            await load()
        }
        guard !Task.isCancelled else { return }
        startPolling()
    }

    /// How many times a missing reviewer row is looked for.
    static let missingRowChecks = 10

    func stopPolling() {
        pollGeneration += 1
        pollTask?.cancel()
        pollTask = nil
    }

    /// Test seam: returns when the poll Task has ended.
    func waitForPolling() async {
        await pollTask?.value
    }

    // MARK: - Run reviewer

    /// Run reviewer / Re-run reviewer. The buttons pass `force: true`: the
    /// CLI refuses a done, failed or skipped row without it. Exit 3 also
    /// means a run is in progress.
    func runReviewer(force: Bool = true) async {
        do {
            try await cli.specReviewStart(askID: ask.id, force: force)
            lastError = nil
        } catch {
            lastError = error.localizedDescription
        }
        await load()
        startPolling()
    }

    // MARK: - Marks

    /// A comment keeps its finding's text (`about`), so it still says what
    /// it was about once a re-run drops the finding.
    @discardableResult
    func mark(_ key: String, _ state: SpecReviewMarkState, body: String = "") async -> Bool {
        let about = state == .comment ? findingText(key) : ""
        return await asks.markWrites.start(askID: ask.id, key: key) {
            await self.writeMark(key, state, body: body, about: about)
        }.value
    }

    /// What a comment on the item is about; once a re-run dropped the finding, what the comment kept of it.
    func findingText(_ key: String) -> String {
        let finding = row?.result?.findings.first { $0.key == key }?.text
            ?? row?.ledger.first { $0.item.key == key }?.item.text
            ?? threadFindings.first { $0.key == key }.map(\.headline)
        return finding ?? keptComment(key)?.about ?? marks[key]?.about ?? ""
    }

    private struct AskClosed: LocalizedError {
        var errorDescription: String? { "This ask is closed." }
    }

    /// Why the mark was not stored; nil once it is. A comment on a closed ask is refused: no answer would carry it.
    private func writeMark(_ key: String, _ state: SpecReviewMarkState, body: String, about: String) async -> String? {
        let askID = ask.id
        let mark = SpecReviewMark(key: key, state: state, body: body, about: about)
        let stamp = now()
        do {
            try await dbPool.write { db in
                if state == .comment {
                    let status = try String.fetchOne(db, sql: "SELECT status FROM owner_asks WHERE id = ?", arguments: [askID])
                    guard status == OwnerAskStatus.open.rawValue else { throw AskClosed() }
                }
                try SpecReviewQueries.setMark(db, askID: askID, mark: mark, now: stamp)
            }
            marks[key] = mark
            clearMarkError(key)
            return nil
        } catch {
            let reason = "Could not save the mark: \(error.localizedDescription)"
            markError = (key, reason)
            lastError = reason
            return reason
        }
    }

    /// The error of `key`'s failed write leaves the header: a later write of it was stored, or its comment dropped.
    private func clearMarkError(_ key: String) {
        guard let markError, markError.key == key else { return }
        if lastError == markError.reason { lastError = nil }
        self.markError = nil
    }

    /// **Save** of a comment editor: the comment mark, written on its own. The words are kept until they are stored
    /// (`SpecReviewMarkWrites`), so the editor may close at once; a failed write lists them (`failedCommentKeys`).
    @discardableResult
    func saveComment(_ key: String, body: String) -> Task<Bool, Never> {
        let about = findingText(key)
        return asks.markWrites.start(askID: ask.id, key: key, comment: body, about: about) {
            await self.writeMark(key, .comment, body: body, about: about)
        }
    }

    /// The item's comment while it is in no stored mark: its write runs, or failed.
    func keptComment(_ key: String) -> SpecReviewMarkWrites.Kept? { asks.markWrites.comment(askID: ask.id, key: key) }

    /// What an editor of the item's comment opens with: the words of a write under way (or failed), else the stored ones.
    func commentToEdit(_ key: String) -> String {
        keptComment(key)?.text ?? (marks[key]?.state == .comment ? marks[key]?.body ?? "" : "")
    }

    func failedComment(_ key: String) -> SpecReviewMarkWrites.Kept? {
        keptComment(key).flatMap { $0.error == nil ? nil : $0 }
    }

    /// The dispute card's field once a write of its item failed: empty when the drawer's list has these words now;
    /// others, typed since, stay.
    func cardText(_ key: String, typed: String) -> String {
        failedComment(key)?.text == typed.trimmingCharacters(in: .whitespacesAndNewlines) ? "" : typed
    }

    /// The items whose comment could not be stored (`SpecReviewFailedComments`).
    var failedCommentKeys: [String] { asks.markWrites.failedKeys(askID: ask.id) }

    func editFailedComment(_ key: String, text: String) { asks.markWrites.edit(askID: ask.id, key: key, text: text) }

    /// **Cancel** on a failed comment.
    func discardFailedComment(_ key: String) {
        asks.markWrites.discard(askID: ask.id, key: key)
        clearMarkError(key)
    }

    /// A screen opened while a mark of its ask was being written may have read the marks without it: reads them again
    /// after the write, also when that one ended before this call.
    func followMarkWrites() async {
        while !Task.isCancelled {
            await asks.markWrites.finishWriting(askID: ask.id)
            guard !Task.isCancelled, asks.markWrites.activity(askID: ask.id) != marksAsOf else { return }
            await load()
        }
    }

    /// Undo and **Remove**: a comment still being written goes too; one that failed stays listed.
    func unmark(_ key: String) async {
        if failedComment(key) == nil { asks.markWrites.discard(askID: ask.id, key: key) }
        await asks.markWrites.start(askID: ask.id, key: key) { await self.writeUnmark(key) }.value
    }

    private func writeUnmark(_ key: String) async -> String? {
        let askID = ask.id
        do {
            try await dbPool.write { db in
                try SpecReviewQueries.clearMark(db, askID: askID, key: key)
            }
            marks[key] = nil
            setFixDraft(key, nil)
            clearMarkError(key)
            return nil
        } catch {
            let reason = "Could not clear the mark: \(error.localizedDescription)"
            markError = (key, reason)
            lastError = reason
            return reason
        }
    }

    // MARK: - Author loop (spec 2026-10-26 §6)

    /// The reviewer↔author loop ended and the owner has the last word: the
    /// screen shows the disputes and the author's fixes instead of marks.
    var isLoop: Bool { row?.loop == .owner }

    /// Findings the two sides argued over, in ledger order.
    var disputes: [SpecReviewLedgerEntry] { bySeverity(row.map(SpecReviewLoop.disputed) ?? []) }

    /// Findings the author never answered (or fixed unchecked), in ledger order.
    var unanswered: [SpecReviewLedgerEntry] { bySeverity(row.map(SpecReviewLoop.unanswered) ?? []) }

    /// Findings the reviewer judged fixed by the author.
    var fixes: [SpecReviewLedgerEntry] { bySeverity(row.map(SpecReviewLoop.fixed) ?? []) }

    private func bySeverity(_ entries: [SpecReviewLedgerEntry]) -> [SpecReviewLedgerEntry] {
        SpecReviewPresentation.sortedBySeverity(entries, \.item.severity)
    }

    var endedEarly: Bool { row.map(SpecReviewLoop.endedEarly) ?? false }

    /// Disputed and unanswered findings the owner has not picked on; Approve
    /// counts them as **Author is right** / **Skip**.
    var unpickedDisputeCount: Int {
        (disputes + unanswered).filter { marks[$0.item.key] == nil }.count
    }

    /// **Reviewer is right** (a `comment` mark, the owner's words optional)
    /// or **Author is right** (`ok`).
    @discardableResult
    func pick(_ key: String, reviewerRight: Bool, body: String = "") -> Task<Bool, Never> {
        guard reviewerRight else {
            return asks.markWrites.start(askID: ask.id, key: key) { await self.writeMark(key, .ok, body: "", about: "") }
        }
        return saveComment(key, body: body.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// **Reopen** a fix: a `comment` mark that needs the owner's words.
    /// False when nothing was stored: a blank body, or a failed write.
    @discardableResult
    func reopen(_ key: String, body: String) -> Task<Bool, Never> {
        let body = body.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty else {
            lastError = "Say what is wrong with the fix to reopen it."
            return Task { false }
        }
        return saveComment(key, body: body)
    }

    // MARK: - Derived screen state

    var chapters: [SpecReviewChapterVM] {
        guard let result = row?.result else { return [] }
        let known = Set(result.chapters.map(\.key))
        func inChapter(_ key: String) -> Bool { known.contains(key) }
        let all: [SpecReviewChapterFinding] = result.agreements.map { .agreement($0) }
            + result.decidedAlone.map { .decidedAlone($0) }
            + result.blindSpots.map { .blindSpot($0) }
            + threadFindings.map { .fromDiscussion($0) }
        func findings(_ pick: (String) -> Bool) -> [SpecReviewChapterFinding] {
            SpecReviewPresentation.sortedBySeverity(all.filter { pick($0.chapter) }, \.severity)
        }
        var out = result.chapters.enumerated().map { index, chapter in
            SpecReviewChapterVM(
                key: chapter.key,
                heading: chapter.heading,
                excerpt: Self.excerpt(of: ask.docSnapshot, chapter),
                findings: findings { $0 == chapter.key },
                checks: result.checks.filter { $0.chapter == chapter.key },
                viewed: marks[chapter.key]?.state == .viewed,
                start: chapter.start,
                end: chapter.end,
                // The model hashed the result's headings once, in this order.
                threadKey: index < chapterThreads.count ? chapterThreads[index].key
                    : SpecReviewThreadKey.chapterKey(heading: chapter.heading)
            )
        }
        let rest = findings { !inChapter($0) }
        let restChecks = result.checks.filter { !inChapter($0.chapter) }
        if !rest.isEmpty || !restChecks.isEmpty {
            out.append(SpecReviewChapterVM(
                key: SpecReviewChapterVM.otherKey,
                heading: "Other",
                excerpt: "",
                findings: rest,
                checks: restChecks,
                viewed: marks[SpecReviewChapterVM.otherKey]?.state == .viewed
            ))
        }
        return out
    }

    /// The chapter's slice of the snapshot; `start`/`end` are UTF-8 bytes. A
    /// bad range or one cutting a character reads as empty.
    private static func excerpt(of snapshot: String, _ chapter: SpecReviewResult.Chapter) -> Substring {
        let bytes = snapshot.utf8
        guard chapter.start >= 0, chapter.start <= chapter.end, chapter.end <= bytes.count else { return "" }
        let from = bytes.index(bytes.startIndex, offsetBy: chapter.start)
        let to = bytes.index(bytes.startIndex, offsetBy: chapter.end)
        return String(bytes[from..<to]).map { Substring($0) } ?? ""
    }

    /// Findings the owner can mark that carry no mark yet: agreements,
    /// decided-alone items, blind spots, lens checks that raised a concern,
    /// and findings added from a thread.
    var unmarkedCount: Int {
        guard let result = row?.result else { return 0 }
        let keys = result.agreements.map(\.key) + result.decidedAlone.map(\.key)
            + result.blindSpots.map(\.key) + result.checks.filter { $0.answer == "concern" }.map(\.key)
            + threadFindings.map(\.key)
        return keys.filter { marks[$0] == nil }.count
    }

    /// Comment marks whose finding the re-run dropped; a finding added from
    /// a thread is no reviewer finding, but it is not gone either.
    var orphans: [SpecReviewMark] {
        guard let result = row?.result else { return [] }
        return SpecReviewAnswer.orphanMarks(result: result, marks: marks, threadFindings: threadFindings)
    }

    /// What the card under `key` is, for its buttons and its `ok` mark's
    /// label (spec 2026-11-08 §2): a finished loop's dispute, fix or
    /// unanswered finding; a finding added from a thread; an agreement the
    /// document matches; a check with a concern (fixable) or without one
    /// (to verify); a thesis. Anything else is a finding to act on. Nil for a
    /// check the reviewer found not applicable: it has no buttons at all
    /// (`SpecReviewPresentation.checkCardKind`).
    func cardKind(for key: String) -> SpecReviewCardKind? {
        if isLoop, let row {
            if SpecReviewLoop.disputed(row).contains(where: { $0.item.key == key }) { return .dispute }
            if SpecReviewLoop.unanswered(row).contains(where: { $0.item.key == key }) { return .unanswered }
            if SpecReviewLoop.fixed(row).contains(where: { $0.item.key == key }) { return .fixedByAuthor }
        }
        if threadFindings.contains(where: { $0.key == key }) { return .fromDiscussion }
        guard let result = row?.result else { return .actionable }
        if let agreement = result.agreements.first(where: { $0.key == key }) {
            return SpecReviewPresentation.cardKind(for: .agreement(agreement))
        }
        if let check = result.checks.first(where: { $0.key == key }) {
            return SpecReviewPresentation.checkCardKind(answer: check.answer)
        }
        if result.theses.contains(where: { $0.key == key }) { return .thesis }
        return .actionable
    }

    /// The document's Decisions list (spec §6), from the snapshot; nil when
    /// it has no Decisions section.
    var decisions: [String]? { SpecReviewDecisions.items(in: ask.docSnapshot) }

    /// A plan keeps no Decisions section (its agreements come from its
    /// spec), so Meaning shows the list for a spec only.
    var showsDecisions: Bool { ask.docType != "plan" }

    /// The ask's questions, answered above the verdicts on every step.
    var hasQuestions: Bool { !ask.payload.questions.isEmpty }

    /// A question of the ask still has no answer in the draft.
    var questionsUnanswered: Bool {
        let picks = draft.picks
        return ask.payload.questions.contains { (picks[$0.id] ?? .init()).isEmpty }
    }

    /// The reviewed document's file name, for the screen's title.
    var docName: String { (ask.docPath as NSString).lastPathComponent }

    /// The answer's note: the ask's draft note, shared with the classic
    /// view, so switching views keeps it.
    var note: String {
        get { asks.drafts.askDraft(for: ask.id).note }
        set { asks.editDraft(ask.id) { $0.note = newValue } }
    }

    /// An answer to the ask is being written: Send and Approve are off.
    var isAnswering: Bool { asks.isAnswering(ask.id) }

    // MARK: - Send and approve

    /// A **Fix** (a comment with no body) counts: it sends the finding.
    private var commentCount: Int {
        marks.values.filter { $0.state == .comment }.count
    }

    /// The ask's draft: the margin comments made under **Read the spec**,
    /// the question answers and the note, which go with the marks.
    private var draft: OwnerAskDraft { asks.drafts.askDraft(for: ask.id) }

    /// The draft's margin comments as the answer sends them — made in a
    /// chapter or under **Read the spec** — for the Answer step's list.
    var marginComments: [OwnerAskAnswer.Comment] { draft.answer(for: ask).comments }

    private var draftCommentCount: Int { marginComments.count }

    /// N of **Request changes (N)**: every `comment` mark (Fix, Reviewer is
    /// right, Reopen, Comment) and every margin comment under Read the spec.
    var requestCount: Int { commentCount + draftCommentCount }

    /// Request changes — a new review round — needs something to change: a
    /// comment on a finding or in the margin, or the note (ask #690).
    var canSend: Bool {
        row != nil && (requestCount > 0 || !note.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
    }

    /// Approve is never off (ask #690): with comments the author applies
    /// them and goes on, with no new review round.
    var canApprove: Bool { true }

    /// Approve asks once when findings are still unmarked. A finished
    /// author loop's Approve is one press, except after an early end with
    /// a dispute nobody answered.
    var needsApproveConfirm: Bool {
        if reviewerUnfinished { return true }
        return isLoop ? endedEarly && unpickedDisputeCount > 0 : unmarkedCount > 0
    }

    /// The footer's Approve on the reviewer's status page: allowed, but
    /// asked once, since nothing has been reviewed yet.
    private var reviewerUnfinished: Bool { isReviewerActive && row?.result == nil && !isLoop }

    var approveConfirmMessage: String {
        if reviewerUnfinished { return "The reviewer has not finished — approve anyway?" }
        if isLoop {
            let n = unpickedDisputeCount
            return "\(n) disputed finding\(n == 1 ? " was" : "s were") never answered — approve anyway?"
        }
        return "\(unmarkedCount) finding\(unmarkedCount == 1 ? " is" : "s are") not marked. Approve anyway?"
    }

    /// What `verdict` hands to the ask's one answer path: the draft (margin
    /// comments, question answers, note) with the verdict. The marks'
    /// comments are added there, from the database (`SpecReviewAnswer`),
    /// as for the classic footer and the phone.
    func answer(verdict: OwnerAskAnswer.Verdict) -> OwnerAskAnswer {
        var answer = draft.answer(for: ask)
        answer.verdict = verdict
        return answer
    }

    /// Why Send and Approve are off, in the owner's words: the ask's
    /// questions are not all answered (they sit above the verdicts), or the note is
    /// too long. Nil when the answer can go. Read on every Answer body
    /// evaluation, so it checks the draft alone: the marks' comments always
    /// carry their finding's text, never a blank body, so they add no
    /// problem, and they are placed only when the answer is written.
    var answerBlocker: String? {
        var answer = draft.answer(for: ask)
        answer.verdict = .approved
        guard let problem = answer.problem(kind: ask.kind, docType: ask.docType, payload: ask.payload) else { return nil }
        switch problem {
        case .questionUnanswered, .emptyQuestionAnswer: return "Answer the agent's questions above first"
        case .noteTooLong: return "Shorten the note to \(OwnerAskAnswerProblem.maxNoteRunes) characters"
        default: return "This answer cannot be sent: \(problem.message)"
        }
    }

    /// Why Send and Approve stop when a Fix comment could not be saved.
    static let fixNotSavedMessage = "A Fix comment could not be saved, so nothing was sent. Try again."

    func send() async -> OwnerAsksViewModel.AnswerResult {
        guard await flushFixDrafts() else { return .invalid(Self.fixNotSavedMessage) }
        guard canSend else {
            return .invalid("Comment on a finding, or write a note, before requesting changes.")
        }
        return await asks.answer(ask, with: answer(verdict: .changes))
    }

    func approve() async -> OwnerAsksViewModel.AnswerResult {
        guard await flushFixDrafts() else { return .invalid(Self.fixNotSavedMessage) }
        return await asks.answer(ask, with: answer(verdict: .approved))
    }

    /// The footer's Approve: asks first when `needsApproveConfirm`.
    func pressApprove() {
        guard canApprove, answerBlocker == nil, !isAnswering else { return }
        if needsApproveConfirm { confirmingApprove = true } else { Task { _ = await approve() } }
    }

    func pressRequestChanges() {
        guard canSend, answerBlocker == nil, !isAnswering else { return }
        Task { _ = await send() }
    }

    /// ⌘↩ / ⌘⇧↩ in the drawer while no text field has focus (a comment
    /// editor keeps ⌘↩ for itself: `OwnerAskKeyCatcher` stands aside).
    func pressKey(shift: Bool) {
        switch SpecReviewPresentation.keyVerdict(shift: shift, canSend: canSend, canApprove: canApprove) {
        case .changes: pressRequestChanges()
        case .approved: pressApprove()
        default: break
        }
    }
}

/// **Fix**'s comment field on a card with a thread (spec 2026-11-08 §3).
/// A thread on an item a re-run dropped: its key and the item's line (the
/// conversation's title without its "Spec review: " prefix).
struct SpecReviewOrphanThread: Equatable {
    let key: String
    let title: String

    static func itemTitle(_ conversationTitle: String) -> String {
        let prefix = "Spec review: "
        return conversationTitle.hasPrefix(prefix) ? String(conversationTitle.dropFirst(prefix.count)) : conversationTitle
    }
}

struct SpecReviewFixDraft: Equatable {
    var text = ""
    /// The owner typed: the conclusion no longer fills the field.
    var ownerTyped = false
    /// The thread's conclusion is being drafted.
    var isDrafting = true
    /// It failed or took too long: "Couldn't draft a conclusion".
    var couldNotDraft = false
}

/// Resumes a turn's waiter once: with the turn's outcome, or with
/// `.notStarted` when it is freed first (its engine was let go).
final class SpecReviewOutcomeWaiter: @unchecked Sendable {
    static let goneMessage = "The discussion was closed"
    private let lock = NSLock()
    private var continuation: CheckedContinuation<EmbeddedChatEngine.TurnOutcome, Never>?

    init(_ continuation: CheckedContinuation<EmbeddedChatEngine.TurnOutcome, Never>) {
        self.continuation = continuation
    }

    deinit { resume(.notStarted(message: Self.goneMessage)) }

    func resume(_ outcome: EmbeddedChatEngine.TurnOutcome) {
        let pending = lock.withLock {
            defer { continuation = nil }
            return continuation
        }
        pending?.resume(returning: outcome)
    }
}

/// Resumes a continuation once: the first of two racing tasks wins.
@MainActor
private final class OnceResume<Value> {
    var continuation: CheckedContinuation<Value, Never>?

    func resume(_ value: Value) {
        continuation?.resume(returning: value)
        continuation = nil
    }
}

/// One Discuss thread as this screen holds it: whether it is drawn open,
/// and what its chat runs on once it was opened.
struct SpecReviewThreadState {
    var isOpen = false
    /// Its conversation and the reviewer's data are being fetched.
    var isOpening = false
    /// Opening failed (the conversation or `thread-context`); **Retry**
    /// opens it again.
    var loadError: String?
    var context: SpecReviewThreadContext?
    var conversationID: Int64?
    /// Opened while its item was not current (no reviewer's data, no new
    /// turns): fetched again once the item is current.
    var preparedOrphaned = false
    /// Which stored result its `thread-context` was read with
    /// (`SpecReviewRow.resultFingerprint`, nil: no row): another one (the
    /// result arrived, a re-run stored a new one) reads it again.
    var fetchedFor: Int?
    /// The reading in flight (`startPreparing`, or a chat made again after
    /// the idle sweep, `remakeThreadEngine`): it ends once the thread is
    /// published and its registration's pass sent any pending follow-up.
    /// Fix and the owner's send wait for it instead of finding no chat.
    var preparing: Task<Void, Never>?
    var preparingID = 0
    /// Waits for its running turn to end, then refreshes it if stale.
    var refreshAfterTurn = false
    /// That refresh runs even when the thread is not drawn: an author's
    /// follow-up waits for it (a display-only one skips a folded thread).
    var refreshForDelivery = false
    /// The reading waits for a turn its chat runs for another screen (an
    /// earlier drawer, the ask before a re-run) before it installs its own
    /// context: that turn ends on the context it started with.
    var waitsForOtherTurn = false
    /// The chat that turn runs in, while the reading waits for it: shown,
    /// reported busy and stopped through `threadEngine` (the owner left the
    /// drawer and came back mid-reply); Send stays blocked by `preparing`.
    var otherTurnChat: EmbeddedChatKey?
    /// How many of this screen's views draw the thread now: each one keeps
    /// its chat marked shown in the app's center, so the idle sweep never
    /// lets go of a thread on screen.
    var shownViews = 0

    /// The thread's key in the app's center; nil until it was opened, or
    /// for an orphaned item that never had a conversation.
    var chatKey: EmbeddedChatKey? {
        guard let context, let conversationID else { return nil }
        return EmbeddedChatKey(contextType: SpecReviewThreadKey.contextType, contextID: context.contextID,
                               conversationID: conversationID)
    }
}

// MARK: - Discuss threads (spec 2026-11-08 §3)

extension SpecReviewModel {
    /// The threads for the screen's environment; nil without the app's
    /// embedded chats (no **Discuss** then).
    var threads: SpecReviewThreads? {
        guard chats != nil else { return nil }
        return SpecReviewThreads(
            thread: { [self] in threadContent($0) },
            send: { [self] key, text in sendToThread(key, text) },
            addToReview: { [self] key, finding in Task { await addToReview(finding, thread: key) } },
            open: { [self] in openThread($0) },
            hide: { [self] in hideThread($0) },
            retry: { [self] in retryThread($0) },
            stop: { [self] in stopThread($0) },
            editWaiting: { [self] key, id in
                claimThread(key)
                threadEngine(key)?.editWaiting(id: id)
            },
            removeWaiting: { [self] key, id in threadEngine(key)?.removeWaiting(id: id) },
            shown: { [self] in threadShown($0) },
            hidden: { [self] in threadHidden($0) },
            draft: { [self] in threadDraft($0) },
            setDraft: { [self] in setThreadDraft($0, $1) }
        )
    }

    /// A view started drawing `key`'s open thread (`EmbeddedChatView`'s
    /// `embeddedChatVisibility` rule): its chat is marked shown in the
    /// center, now or once the thread has opened.
    func threadShown(_ key: String) {
        // Read with another result while it was not drawn: read again.
        refreshIfStale(key)
        threadStates[key, default: SpecReviewThreadState()].shownViews += 1
        defer { claimDrawnThread(key) }
        guard let chatKey = threadStates[key]?.chatKey else { return }
        // Drawn again after the sweep let it go (a card scrolled back).
        if chats?.loaded(chatKey) == nil { remakeThreadEngine(key) }
        chats?.markShown(chatKey)
    }

    /// **Stop**: the running turn stops, or a queued one is withdrawn. What
    /// did not go comes back to this screen's composer (`claimThread`).
    func stopThread(_ key: String) {
        claimThread(key)
        threadEngine(key)?.stop()
        takeReturnedWords(key, from: threadEngine(key))
    }

    /// This screen's composer is the one that takes what the thread's chat
    /// gives back (a message that did not go), in the same step, and this
    /// screen says whether a waiting message may still go. The screen that
    /// drew the thread last, or whose button was pressed last, holds both.
    private func claimThread(_ key: String) {
        guard let engine = threadEngine(key) else { return }
        engine.onDraftReturned = { [weak self, weak engine] in
            // Not drawn, the thread has no composer: the words wait in the
            // chat, which the idle sweep keeps for them.
            guard let self, threadStates[key]?.shownViews ?? 0 > 0 else { return }
            takeReturnedWords(key, from: engine)
        }
        engine.sendsWaiting = { [weak self] in self?.maySendWaiting(key) ?? true }
    }

    /// The thread is drawn: its composer also takes the words that came back
    /// while none was there (a closed drawer, a relaunch).
    private func claimDrawnThread(_ key: String) {
        guard let state = threadStates[key], state.shownViews > 0 else { return }
        claimThread(key)
        takeReturnedWords(key, from: threadEngine(key))
    }

    /// Moves the chat's draft ahead of what is typed in the thread's own, so
    /// the text is held once.
    private func takeReturnedWords(_ key: String, from engine: EmbeddedChatEngine?) {
        guard let engine, !engine.draft.isEmpty else { return }
        let returned = engine.draft
        engine.draft = ""
        let typed = threadDraft(key)
        setThreadDraft(key, typed.isEmpty ? returned : "\(returned)\n\(typed)")
        threadDraftRestores[key, default: 0] += 1
    }

    /// A waiting message obeys `sendToThread`'s rules when its turn comes:
    /// it is not answered against an old result. Behind a turn of another
    /// screen it goes on the context it was written for, unless that one was
    /// read for another result than this screen shows.
    private func maySendWaiting(_ key: String) -> Bool {
        guard let state = threadStates[key] else { return true }
        if state.waitsForOtherTurn {
            return threadCenter?.isInstalled(thread: threadContextID(key), result: row?.resultFingerprint) ?? true
        }
        return isReady(state, key: key) && ownsChat(key)
    }

    /// Opened, with nothing being read, and read with the result on screen: a turn may start from this screen.
    private func isReady(_ state: SpecReviewThreadState, key: String) -> Bool {
        state.context != nil && !state.isOpening && state.preparing == nil && !isStale(state, key: key)
    }

    /// That view went away (Hide, a closed drawer): the idle sweep may let
    /// the chat go once nothing runs in it.
    func threadHidden(_ key: String) {
        guard let state = threadStates[key], state.shownViews > 0 else { return }
        threadStates[key]?.shownViews -= 1
        if let chatKey = state.chatKey { chats?.markHidden(chatKey) }
    }

    /// The thread's conversation key (`SpecReviewThreadKey`).
    func threadContextID(_ itemKey: String) -> String {
        SpecReviewThreadKey.contextID(workbenchID: ask.projectID, rootAskID: rootAskID, itemKey: itemKey)
    }

    /// Every item a thread can be about: the whole document, the result's
    /// chapters (by heading), findings and checks, its theses, the loop's
    /// ledger and the findings added from a thread.
    var threadItemKeys: [String] {
        var keys = [SpecReviewThreadKey.documentKey] + threadFindings.map(\.key) + (row?.ledger.map(\.item.key) ?? [])
        if let result = row?.result {
            keys += chapterThreads.map(\.key)
            keys += result.findings.map(\.key) + result.theses.map(\.key)
        }
        return keys
    }

    /// The item is gone after a re-run: its thread is readable only.
    func isOrphanedItem(_ key: String) -> Bool {
        !threadItemKeys.contains(key)
    }

    /// Every key a thread on this screen may be about: the current items,
    /// then the marked orphans and the threads on dropped items.
    private var allThreadKeys: [String] {
        var seen = Set<String>()
        return (threadItemKeys + orphans.map(\.key) + orphanThreads.map(\.key)).filter { seen.insert($0).inserted }
    }

    /// **Discuss** (or the folded line): the thread is drawn open, and on
    /// its first opening its conversation is found or created and the
    /// reviewer's data fetched (once; a failure shows **Retry**).
    func openThread(_ key: String) {
        guard chats != nil else { return }
        threadCenter?.setOpen(threadContextID(key), true)
        var state = threadStates[key] ?? SpecReviewThreadState()
        state.isOpen = true
        threadStates[key] = state
        if state.context == nil && !state.isOpening {
            startPreparing(key)
        } else if state.context != nil {
            // Read with another result while it was not on screen.
            refreshIfStale(key)
            guard let context = threadStates[key]?.context else { return }
            if threadEngine(key) == nil || !ownsChat(key) {
                // The idle sweep let a hidden thread's chat go, or another
                // screen (a closed drawer's late reading) installed its
                // context in it: made again with this screen's, Send waits.
                remakeThreadEngine(key)
            } else if !context.isOrphaned(), let threadCenter, threadCenter.awaitsAnswer(context.contextID) {
                // An answer may have landed while it was folded: its
                // follow-up goes before the owner's next message. Never for
                // an orphaned (read-only) thread: it takes no turns.
                trackPreparing(key) { await threadCenter.followUpNow(thread: context.contextID) }
            }
            // Otherwise the loaded chat stays as it is: Send at once.
        }
    }

    /// Whether the thread's chat runs on this screen's context (true when
    /// there is no thread center to tell, or nothing is opened yet).
    private func ownsChat(_ key: String) -> Bool {
        guard let threadCenter, let context = threadStates[key]?.context else { return true }
        return threadCenter.isInstalled(thread: context.contextID, turns: context.turns)
    }

    /// **Hide**: the thread folds, also for the next time the ask opens; a
    /// reply in flight keeps going.
    func hideThread(_ key: String) {
        threadStates[key]?.isOpen = false
        threadCenter?.setOpen(threadContextID(key), false)
    }

    /// Whether `key`'s thread is drawn open: as the app's thread center
    /// holds it (it outlives this screen), else as this screen does.
    func isThreadOpen(_ key: String) -> Bool {
        threadCenter?.isOpen(threadContextID(key)) ?? threadStates[key]?.isOpen ?? false
    }

    /// Whether a prepared thread's context is behind the screen: opened
    /// while its item was not current (a chapter's while the next review
    /// was queued: no data, no turns) and the item is current now, or read
    /// with another stored result than the one on screen (read before the
    /// result, or before a re-run stored a new one).
    private func isStale(_ state: SpecReviewThreadState, key: String) -> Bool {
        state.preparedOrphaned ? !isOrphanedItem(key) : state.fetchedFor != row?.resultFingerprint
    }

    /// Refreshes the stale threads on screen now; one not drawn, or whose
    /// chat the idle sweep let go, stays as it is (never woken) and is
    /// refreshed when it is opened or drawn again.
    private func refreshStaleThreads() {
        for key in threadStates.keys { refreshIfStale(key, onlyShown: true) }
    }

    /// Opens `key`'s thread again when stale (`isStale`): `thread-context`
    /// is fetched anew; the conversation is found again, never replaced. A
    /// thread replying now is refreshed once its turn ends, whatever the
    /// outcome (a plain reply, Stop or a failure reads nothing else, and the
    /// poll may have stopped).
    /// `forDelivery`: an author's follow-up waits for it, so a busy thread
    /// is refreshed after its turn even when it is not drawn.
    @discardableResult
    private func refreshIfStale(_ key: String, onlyShown: Bool = false, forDelivery: Bool = false) -> Task<Void, Never>? {
        guard let state = threadStates[key], state.context != nil, !state.isOpening, isStale(state, key: key) else { return nil }
        let engine = threadEngine(key)
        // A drawn thread's chat is never swept, so drawn means live (or
        // an orphan with no conversation yet).
        if onlyShown, state.shownViews == 0 { return nil }
        if engine?.isBusy == true {
            refreshAfterTurn(key, forDelivery: forDelivery)
            return nil
        }
        // The views drawing it mark the reopened chat shown again.
        if let chatKey = state.chatKey {
            for _ in 0..<state.shownViews { chats?.markHidden(chatKey) }
        }
        threadStates[key]?.context = nil
        threadStates[key]?.preparedOrphaned = false
        threadStates[key]?.fetchedFor = nil
        return startPreparing(key)
    }

    /// One wait per thread for its running turn to end, then the refresh.
    /// Busy is checked and the waiter installed in one main-actor step, so
    /// a turn that ended before this ran is not waited for; the engine is
    /// looked up, never held, so one the center let go ends the wait. A
    /// delivery request (`forDelivery`) made while one waits still counts.
    private func refreshAfterTurn(_ key: String, forDelivery: Bool) {
        if forDelivery { threadStates[key]?.refreshForDelivery = true }
        guard threadStates[key]?.refreshAfterTurn == false else { return }
        threadStates[key]?.refreshAfterTurn = true
        Task { [weak self] in
            if let engine = self?.threadEngine(key), engine.isBusy {
                _ = await Self.nextOutcome(of: engine)
            }
            await self?.threadEngine(key)?.finished()
            let delivery = self?.threadStates[key]?.refreshForDelivery ?? false
            self?.threadStates[key]?.refreshAfterTurn = false
            self?.threadStates[key]?.refreshForDelivery = false
            self?.refreshIfStale(key, onlyShown: !delivery, forDelivery: delivery)
        }
    }

    /// Reads `key`'s thread (again): `isOpening` until it is published.
    /// The returned task — also `preparing` until it ends — ends once the
    /// thread is published and its registration's pass sent any pending
    /// follow-up, so whoever waits for it then sees that turn as busy.
    @discardableResult
    private func startPreparing(_ key: String) -> Task<Void, Never> {
        threadStates[key, default: SpecReviewThreadState()].isOpening = true
        threadStates[key]?.loadError = nil
        return trackPreparing(key) { [weak self] in
            let registering = await self?.prepareThread(key)
            await registering?.value
        }
    }

    /// The chat made again after the idle sweep, or given back this screen's
    /// context after another screen installed its own (`makeThreadEngine`),
    /// its registration's pass tracked as a reading: Send waits for it as
    /// for `startPreparing`'s, so an author's follow-up it brings runs
    /// first. A turn running on the other context ends on it first.
    @discardableResult
    private func remakeThreadEngine(_ key: String) -> Task<Void, Never>? {
        if threadEngine(key)?.isBusy == true {
            return trackPreparing(key) { [weak self] in
                await self?.waitForOtherTurn(key, conversationID: self?.threadStates[key]?.conversationID)
                await self?.makeThreadEngine(key)?.value
            }
        }
        guard let registering = makeThreadEngine(key) else { return nil }
        return trackPreparing(key) { await registering.value }
    }

    /// Runs `work` as `key`'s `preparing`, after any reading still in
    /// flight: the thread is ready once both have ended.
    private func trackPreparing(_ key: String, _ work: @escaping @MainActor () async -> Void) -> Task<Void, Never> {
        preparingCounter += 1
        let id = preparingCounter
        let previous = threadStates[key]?.preparing
        let task = Task { [weak self] in
            await previous?.value
            await work()
            if self?.threadStates[key]?.preparingID == id { self?.threadStates[key]?.preparing = nil }
        }
        threadStates[key, default: SpecReviewThreadState()].preparing = task
        threadStates[key]?.preparingID = id
        return task
    }

    /// The thread's chat once nothing reads or runs in it and it holds the
    /// screen's result: waits for a reading in flight, for a running turn
    /// (an author's follow-up included), and reads a stale thread again,
    /// until all hold at once. The caller acts on it in the same main-actor
    /// step, so no follow-up slips in between. A thread this screen never
    /// opened (discussed before the drawer opened) is read; one whose chat
    /// the idle sweep let go gets it back. Nil when it cannot be opened, or
    /// once the caller's task is cancelled (the conclusion timed out).
    func freshIdleEngine(_ key: String) async -> EmbeddedChatEngine? {
        var opened = false
        var madeAgain = false
        var reclaimed = false
        while true {
            if Task.isCancelled { return nil }
            // No state: never opened on this screen; `startPreparing` adds it.
            let state = threadStates[key] ?? SpecReviewThreadState()
            if let preparing = state.preparing {
                await preparing.value
                opened = true
                continue
            }
            guard state.context != nil else {
                // Never opened (or its opening failed before): read it once.
                if opened || state.isOpening { return nil }
                startPreparing(key)
                continue
            }
            // Held weakly across the waits: a chat the center lets go ends
            // the wait (`nextOutcome`) instead of being kept alive by it.
            weak var engine = threadEngine(key)
            guard let busy = engine?.isBusy else {
                // The idle sweep let it go: a stale thread reads again (which
                // makes its chat), a current one gets its chat back with its
                // registration's pass (an author's follow-up runs first).
                if isStale(state, key: key) {
                    if refreshIfStale(key) == nil { return nil }
                } else {
                    if madeAgain { return nil }
                    madeAgain = true
                    remakeThreadEngine(key) // its pass is `preparing`, awaited next
                }
                continue
            }
            if busy {
                _ = await Self.nextOutcome(of: engine)
                await engine?.finished()
                continue
            }
            if isStale(state, key: key) {
                if refreshIfStale(key) == nil { return nil }
                continue
            }
            if !ownsChat(key) {
                // Another screen's context is in it: this screen's goes back.
                if reclaimed { return nil }
                reclaimed = true
                remakeThreadEngine(key)
                continue
            }
            return engine
        }
    }

    /// The owner's message: refused while the thread reads again — until
    /// its registration's pass is done too, which may bring the author's
    /// answer as a follow-up the message must come after — or when it holds
    /// another result than the screen (that reading is started): it must
    /// not be answered against the old text, nor on another screen's context
    /// (this screen's goes back in first). The composer keeps it. While a
    /// turn runs it waits behind it.
    func sendToThread(_ key: String, _ text: String) -> Bool {
        guard let state = threadStates[key], state.context != nil, !state.isOpening, state.preparing == nil else { return false }
        if isStale(state, key: key) {
            refreshIfStale(key)
            return false
        }
        if !ownsChat(key) {
            remakeThreadEngine(key)
            return false
        }
        claimThread(key)
        return threadEngine(key)?.send(text, queues: true) ?? false
    }

    /// **Retry** on a failed reply follows `sendToThread`'s rules: no turn on an earlier screen's context. Another
    /// screen's context in the chat gives way to this one's first.
    private func retryThread(_ key: String) {
        guard let state = threadStates[key], isReady(state, key: key) else { return }
        guard ownsChat(key) else {
            guard let again = remakeThreadEngine(key) else { return }
            Task { [weak self] in
                await again.value
                if self?.ownsChat(key) == true { self?.retryThread(key) }
            }
            return
        }
        claimThread(key)
        threadEngine(key)?.retry()
    }

    @discardableResult
    private func prepareThread(_ key: String) async -> Task<Void, Never>? {
        let askID = ask.id
        let workbenchID = ask.projectID
        let readFor = row?.resultFingerprint
        do {
            // An orphaned item's thread only shows what it holds: its
            // conversation is looked up, never created, and nothing fetched.
            let orphaned = isOrphanedItem(key)
            let conversationID: Int64?
            if orphaned {
                let contextID = threadContextID(key)
                conversationID = try await dbPool.read { db in
                    try ChatConversationQueries.fetchByContext(db, type: SpecReviewThreadKey.contextType, id: contextID)?.id
                }
            } else {
                conversationID = try await SpecReviewThreadSurface.conversationID(
                    workbenchID: workbenchID, rootAskID: rootAskID, itemKey: key, title: threadTitle(key), dbPool: dbPool,
                    writes: chatWrites)
            }
            // Before the fetch: a turn that ends during it, or after it
            // failed, asks this screen about the messages behind it.
            _ = noteOtherTurn(key, conversationID: conversationID)
            let data = orphaned ? "" : try await cli.specReviewThreadContext(askID: askID, itemKey: key)
            await waitForOtherTurn(key, conversationID: conversationID)
            // A load meanwhile brought another result (the last poll, a
            // re-run): what was read is stale and no poll may follow, so
            // read it again now.
            if (orphaned && !isOrphanedItem(key)) || (!orphaned && row?.resultFingerprint != readFor) {
                return await prepareThread(key)
            }
            let sessionID = ask.sessionID
            let threadCenter = threadCenter
            let contextID = threadContextID(key)
            let context = SpecReviewThreadContext(
                workbenchID: workbenchID, rootAskID: rootAskID, askID: askID, itemKey: key, data: data,
                provider: configuredProvider(),
                // The chat outlives this screen in the app's center: once the
                // screen is gone, the item stands as it was when opened.
                isOrphaned: { [weak self] in orphaned || (self?.isOrphanedItem(key) ?? false) },
                // The question is the app-lifetime center's: it is filed and
                // typed even when the reply ends after the drawer closed.
                onReply: { [weak self] question, finding in
                    if let question {
                        Task {
                            await threadCenter?.askAuthor(askID: askID, sessionID: sessionID, itemKey: key,
                                                          thread: contextID, question: question)
                        }
                    }
                    self?.threadReplied(key: key, question: question, finding: finding)
                }
            )
            threadStates[key, default: SpecReviewThreadState()].context = context
            threadStates[key]?.preparedOrphaned = orphaned
            threadStates[key]?.fetchedFor = orphaned ? nil : readFor
            threadStates[key]?.conversationID = conversationID
            threadStates[key]?.isOpening = false
            let registering = makeThreadEngine(key)
            // Views that drew the thread while it was opening.
            if let chatKey = threadStates[key]?.chatKey {
                for _ in 0..<(threadStates[key]?.shownViews ?? 0) { chats?.markShown(chatKey) }
            }
            return registering
        } catch {
            threadStates[key, default: SpecReviewThreadState()].isOpening = false
            threadStates[key]?.loadError = "Couldn't open the discussion: \(error.localizedDescription)"
            return nil
        }
    }

    /// Waits while the thread's chat in the app's center runs a turn — one
    /// started for another screen (an earlier drawer, the ask before a
    /// re-run): installing this screen's context swaps the chat's spec, and
    /// that turn's end (its question to the author, filed against its ask)
    /// must run on the context it started with.
    private func waitForOtherTurn(_ key: String, conversationID: Int64?) async {
        while let running = noteOtherTurn(key, conversationID: conversationID) {
            // Held weakly: a chat the center lets go ends the wait.
            weak var engine = chats?.loaded(running)
            _ = await Self.nextOutcome(of: engine)
            await engine?.finished()
        }
        threadStates[key]?.waitsForOtherTurn = false
        threadStates[key]?.otherTurnChat = nil
    }

    /// The thread's chat when it runs a turn now: this screen shows it and,
    /// when drawn, decides about the messages behind it (`maySendWaiting`).
    private func noteOtherTurn(_ key: String, conversationID: Int64?) -> EmbeddedChatKey? {
        guard let conversationID else { return nil }
        let chatKey = EmbeddedChatKey(contextType: SpecReviewThreadKey.contextType, contextID: threadContextID(key),
                                      conversationID: conversationID)
        guard chats?.loaded(chatKey)?.isBusy == true else { return nil }
        threadStates[key]?.waitsForOtherTurn = true
        threadStates[key]?.otherTurnChat = chatKey
        claimDrawnThread(key)
        return chatKey
    }

    /// The thread's chat in the app's center, once it was opened; nil
    /// after the idle sweep let a hidden one go (opening it again brings it
    /// back). While the reading waits for another screen's turn, that turn's
    /// chat (`otherTurnChat`). Read only — the view body never creates an
    /// engine.
    func threadEngine(_ key: String) -> EmbeddedChatEngine? {
        guard let chats, let chatKey = threadStates[key]?.chatKey ?? threadStates[key]?.otherTurnChat else { return nil }
        return chats.loaded(chatKey)
    }

    /// The chats the app holds for this review's threads, by item key: one this screen has not opened too (hidden when
    /// an earlier drawer closed). Read only.
    var loadedThreadChats: [String: EmbeddedChatEngine] {
        let prefix = threadContextID("")
        let held = chats?.loaded(type: SpecReviewThreadKey.contextType, idPrefix: prefix) ?? []
        return Dictionary(held.map { (String($0.spec.key.contextID.dropFirst(prefix.count)), $0) }) { first, _ in first }
    }

    /// Creates (or refreshes) the thread's chat in the app's center, and
    /// hands it to the thread center: a question closed meanwhile gets its
    /// follow-up there. Returns that registration (its first pass sends
    /// the follow-up).
    @discardableResult
    private func makeThreadEngine(_ key: String) -> Task<Void, Never>? {
        guard let chats, let state = threadStates[key], let context = state.context,
              let conversationID = state.conversationID,
              threadCenter?.isRemoved(workbenchID: context.workbenchID) != true else { return nil }
        let spec = SpecReviewThreadSurface.spec(context: context, conversationID: conversationID, dbPool: dbPool)
        let chat = chats.engine(for: spec)
        savedThreadQueues.remove(key)
        threadCenter?.noteInstalled(thread: context.contextID, turns: context.turns, result: state.fetchedFor,
                                    chat: chat, in: chats)
        claimDrawnThread(key)
        guard let threadCenter, !context.isOrphaned() else { return nil }
        // A follow-up turn (an author's answer) never runs on a stale
        // context: the center gets no chat, the thread reads again, and its
        // registration then (`makeThreadEngine`) sends the follow-up.
        return Task {
            // A screen installed later keeps its resolver: the center skips
            // a registration whose `turns` are no longer installed.
            await threadCenter.register(thread: context.contextID, turns: context.turns) { [weak self, weak threadCenter] in
                // Another screen's context is in the chat now (one that
                // never registers: an orphaned, read-only thread; or one
                // that registers its own resolver): this resolver hands out
                // no chat for a turn, so no follow-up runs on its older
                // context and an orphaned thread never starts a turn. The
                // screen whose context is installed wins; this one's
                // follow-up waits until it reclaims the chat
                // (`remakeThreadEngine`). Watchtower's lines do not come
                // here first: they go to the installed chat (`noteInstalled`).
                guard threadCenter?.isInstalled(thread: context.contextID, turns: context.turns) == true else { return nil }
                if let self, let state = threadStates[key], state.context == nil || isStale(state, key: key) {
                    // Folded or busy, it is still read again for this turn.
                    refreshIfStale(key, forDelivery: true)
                    return nil
                }
                return chats.engine(for: spec)
            }
        }
    }

    /// A completed thread reply's blocks: a question for the author, a
    /// proposed finding. The proposal is shown from the stored reply; the
    /// question's row and the message count are read again once the reply
    /// is saved (this runs before the engine's final write).
    func threadReplied(key: String, question: String?, finding: SpecReviewProposedFinding?) {
        let engine = threadEngine(key)
        Task {
            await engine?.finished()
            await loadThreads()
        }
    }

    /// Reads the threads on dropped items (with messages or unsent words), then the threads' questions and
    /// message counts for every item on the screen.
    func loadThreads() async {
        let workbenchID = ask.projectID
        let root = rootAskID
        let held = loadedThreadChats.filter { Self.holdsUnsentWords($0.value) }.keys
        let drafted = Set(threadDrafts.keys).union(held).map(threadContextID)
        do {
            let chain = try await dbPool.read { db in
                try SpecReviewThreadQueries.chainThreads(db, workbenchID: workbenchID, rootAskID: root, drafted: drafted)
            }
            let current = Set(threadItemKeys).union(orphans.map(\.key))
            let found = chain.filter { !current.contains($0.itemKey) }.map {
                SpecReviewOrphanThread(key: $0.itemKey, title: SpecReviewOrphanThread.itemTitle($0.title))
            }
            if found != orphanThreads { orphanThreads = found }
            let saved = Set(chain.filter(\.hasSavedQueue).map(\.itemKey))
            if saved != savedThreadQueues { savedThreadQueues = saved }
        } catch {
            lastError = "Could not read the discussions: \(error.localizedDescription)"
        }
        let byContext = Dictionary(allThreadKeys.map { (threadContextID($0), $0) }) { first, _ in first }
        let contextIDs = Array(byContext.keys)
        do {
            let (questions, counts) = try await dbPool.read { db in
                (try SpecReviewThreadQueries.questions(db, threads: contextIDs),
                 try SpecReviewThreadQueries.messageCounts(db, contextIDs: contextIDs))
            }
            var byKey: [String: Int] = [:]
            for (contextID, count) in counts { if let key = byContext[contextID] { byKey[key] = count } }
            if questions != threadQuestions { threadQuestions = questions }
            if byKey != threadMessageCounts { threadMessageCounts = byKey }
        } catch {
            lastError = "Could not read the discussions: \(error.localizedDescription)"
        }
        // A thread left open when the drawer closed opens again with it.
        for key in allThreadKeys where threadStates[key] == nil && isThreadOpen(key) {
            openThread(key)
        }
        // A thread read before its item or the result was current reads again.
        refreshStaleThreads()
    }

    /// Words of `key`'s thread that are not in its draft here: a chat the app holds answers for itself (it took the
    /// saved queue), else the saved queue does.
    private func hasUnsentWords(_ key: String) -> Bool {
        loadedThreadChats[key].map(Self.holdsUnsentWords) ?? savedThreadQueues.contains(key)
    }

    private static func holdsUnsentWords(_ chat: EmbeddedChatEngine) -> Bool {
        !chat.draft.isEmpty || !chat.waiting.isEmpty
    }

    /// What `key`'s thread shows.
    func threadContent(_ key: String) -> SpecReviewThreadContent {
        var content = SpecReviewThreadContent()
        content.isOrphaned = isOrphanedItem(key)
        content.hasUnsentWords = content.isOrphaned && hasUnsentWords(key)
        content.persistedMessageCount = threadMessageCounts[key] ?? 0
        content.isOpen = isThreadOpen(key)
        content.isWorkbenchGone = threadCenter?.isRemoved(workbenchID: ask.projectID) ?? false
        guard let state = threadStates[key] else { return content }
        content.isOpening = state.isOpening
        content.isReading = state.isOpening || state.preparing != nil
        content.loadError = state.loadError
        content.draftRestore = threadDraftRestores[key] ?? 0
        guard let engine = threadEngine(key) else { return content }
        content.isQueued = engine.isQueued
        content.isReplying = engine.isBusy
        content.isFinishing = engine.isFinishing
        content.waiting = engine.waiting.map { .init(id: $0.id, preview: $0.preview) }
        content.actionFeed = engine.actionFeed
        let contextID = threadContextID(key)
        let retryID = engine.canRetry && !engine.isBusy
            ? engine.messages.last { $0.message.role == "assistant" }?.id : nil
        let entries = Self.threadEntries(
            messages: engine.messages.map(\.message),
            liveText: { engine.liveTurn?.messageID == $0 ? engine.liveTurn?.text : nil },
            questions: threadCenter?.questions[contextID] ?? threadQuestions.filter { $0.thread == contextID },
            retryID: retryID
        )
        content.entries = entries.map { entry in
            switch entry {
            case let .finding(id, finding):
                var shown = finding
                shown.status = proposalStatus(finding, thread: key)
                return .finding(id: id, shown)
            case let .failed(id, message, detail, canRetry):
                return .failed(id: id, message: message, detail: detail, canRetry: canRetry && isReady(state, key: key))
            default:
                return entry
            }
        }
        return content
    }

    // MARK: - Add to review, Fix with a conclusion (spec 2026-11-08 §3)

    /// A proposal's identity in its thread, for its **Add to review** status.
    private func proposalKey(_ finding: SpecReviewProposedFinding, thread key: String) -> String {
        [key, finding.kind, finding.title, finding.text, finding.quote.source, finding.quote.text]
            .joined(separator: "\u{1F}")
    }

    /// Why **Add to review** is off: the review has no result (failed,
    /// skipped, or stored one that cannot be read), so there are no chapters
    /// to show an added finding in and no mark to send it to the author with.
    static let noResultToAddTo = "Can't add it: the review has no result. Write it in the comment field instead."

    /// Whether an added finding would reach the owner's marks: the review is
    /// still running (the finding waits for its chapters), or done with a
    /// result read.
    var canAddToReview: Bool { isReviewerActive || (row?.status == .done && row?.result != nil) }

    /// Added (this screen's press, or the same finding stored on the ask),
    /// refused with Go's words, else proposed — or refused outright while
    /// the review has failed or was skipped (`canAddToReview`).
    private func proposalStatus(_ finding: SpecReviewProposedFinding, thread key: String) -> SpecReviewProposedFinding.Status {
        if let status = proposalStatuses[proposalKey(finding, thread: key)] { return status }
        if !canAddToReview, !threadFindings.contains(where: { $0.isSameProposal(as: finding) }) {
            return .refused(Self.noResultToAddTo)
        }
        if let stored = threadFindings.first(where: { $0.isSameProposal(as: finding) }) { return .added(key: stored.key) }
        return .proposed
    }

    /// **Add to review** on a thread's proposed finding: Go checks its quotes
    /// and stores it (it then shows in its chapter with **From
    /// discussion**), or refuses ("not added: quote not found"), which the
    /// card shows.
    func addToReview(_ finding: SpecReviewProposedFinding, thread key: String) async {
        let id = proposalKey(finding, thread: key)
        guard canAddToReview else {
            proposalStatuses[id] = .refused(Self.noResultToAddTo)
            return
        }
        do {
            let added = try await cli.specReviewAddFinding(askID: ask.id, thread: threadContextID(key),
                                                           block: try finding.blockJSON())
            proposalStatuses[id] = .added(key: added)
            await load()
        } catch {
            proposalStatuses[id] = .refused(error.localizedDescription)
        }
    }

    /// The prompt of the hidden turn **Fix** asks a thread for.
    static let conclusionPrompt = """
        The owner pressed Fix on this item: it goes to the document's author to fix. Write a one-paragraph \
        conclusion of this discussion for the author: what to change in the document and why, in the language \
        of the discussion. Plain text only: no preamble, no headings, no blocks. Do not call any tool.
        """

    /// Whether `key`'s card has a thread with messages in it.
    private func hasThread(_ key: String) -> Bool {
        (threadMessageCounts[key] ?? 0) > 0 || !(threadEngine(key)?.messages.isEmpty ?? true)
    }

    /// **Fix** on a card with a thread: the comment field by item key,
    /// filled with the thread's drafted conclusion unless the owner typed
    /// first. Held by the app's thread center (by thread key) when there is
    /// one, so closing or switching the drawer keeps the typed text and a
    /// conclusion still drafting lands there.
    var fixDrafts: [String: SpecReviewFixDraft] {
        guard let threadCenter else { return localFixDrafts }
        let prefix = threadContextID("")
        var out: [String: SpecReviewFixDraft] = [:]
        for (thread, draft) in threadCenter.fixDrafts where thread.hasPrefix(prefix) {
            out[String(thread.dropFirst(prefix.count))] = draft
        }
        return out
    }

    private func setFixDraft(_ key: String, _ draft: SpecReviewFixDraft?) {
        if let threadCenter {
            threadCenter.fixDrafts[threadContextID(key)] = draft
        } else {
            localFixDrafts[key] = draft
        }
    }

    /// **Fix**: the `comment` mark at once. On a card with a thread, the
    /// comment field opens empty and the thread is asked for a conclusion
    /// (a hidden turn); it fills the field unless the owner typed first.
    /// When it fails or takes longer than `conclusionTimeout`, the field
    /// stays as it is with "Couldn't draft a conclusion". Nothing waits for it.
    func fix(key: String) async {
        await mark(key, .comment)
        guard marks[key]?.state == .comment, chats != nil, !isOrphanedItem(key), hasThread(key) else { return }
        setFixDraft(key, SpecReviewFixDraft())
        let conclusion = await withConclusionTimeout(key)
        guard var draft = fixDrafts[key] else { return }
        draft.isDrafting = false
        if let conclusion {
            if !draft.ownerTyped { draft.text = conclusion }
        } else {
            NSLog("SpecReviewModel: ask %lld: no conclusion for %@ (failed, or none within %@)",
                  ask.id, key, "\(conclusionTimeout)")
            draft.couldNotDraft = true
        }
        setFixDraft(key, draft)
    }

    /// The owner typed in the Fix comment field: a conclusion arriving
    /// later no longer replaces it.
    func editFixDraft(_ key: String, text: String) {
        guard var draft = fixDrafts[key], draft.text != text else { return }
        draft.text = text
        draft.ownerTyped = true
        setFixDraft(key, draft)
    }

    /// Saves the field as the comment mark's body; an empty field leaves
    /// the plain Fix. The field closes only once the body is stored: a
    /// failed write keeps the owner's words (and `lastError` says why).
    /// Returns whether nothing is left to save.
    @discardableResult
    func saveFixDraft(_ key: String) async -> Bool {
        let body = fixDrafts[key]?.text.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !body.isEmpty else {
            setFixDraft(key, nil)
            return true
        }
        await mark(key, .comment, body: body)
        guard marks[key]?.state == .comment, marks[key]?.body == body else { return false }
        // The owner typed on during the write: the newer words stay.
        guard fixDrafts[key]?.text.trimmingCharacters(in: .whitespacesAndNewlines) == body else { return false }
        setFixDraft(key, nil)
        return true
    }

    /// Send and Approve: every open Fix field with words in it (the drafted
    /// conclusion or the owner's own) becomes its comment mark's body before
    /// the answer is built; an empty one stays a plain Fix. False when one
    /// could not be saved: the answer must not go without it.
    func flushFixDrafts() async -> Bool {
        var saved = true
        for key in fixDrafts.keys.sorted() {
            let stored = await saveFixDraft(key)
            saved = saved && stored
        }
        return saved
    }

    /// Closes the field: the plain Fix stays.
    func closeFixDraft(_ key: String) {
        setFixDraft(key, nil)
    }

    /// The conclusion, or nil when the turn failed, never started, or
    /// `conclusionTimeout` passed first. The timeout cancels the work: a
    /// conclusion still waiting for the thread never starts its turn.
    /// `draftingConclusions` holds `key` until the work has stopped.
    private func withConclusionTimeout(_ key: String) async -> String? {
        let once = OnceResume<String?>()
        draftingConclusions.insert(key)
        return await withCheckedContinuation { continuation in
            once.continuation = continuation
            let drafting = Task { @MainActor [weak self] in
                let text = await self?.draftConclusion(key)
                self?.draftingConclusions.remove(key)
                once.resume(text)
            }
            Task { @MainActor [sleep, conclusionTimeout] in
                try? await sleep(conclusionTimeout)
                drafting.cancel()
                once.resume(nil)
            }
        }
    }

    /// Waits for a reply in flight, then runs the hidden turn and returns
    /// its text with any block taken out.
    private func draftConclusion(_ key: String) async -> String? {
        let askID = ask.id
        func failed(_ why: String) -> String? {
            NSLog("SpecReviewModel: ask %lld: conclusion for %@: %@", askID, key, why)
            return nil
        }
        // Opened, idle (a reply or an author's follow-up in flight ended)
        // and read with the screen's result; the turn starts in this same
        // main-actor step, so nothing slips in before it.
        weak var engine = await freshIdleEngine(key)
        guard let idle = engine, let turns = threadStates[key]?.context?.turns else {
            // Cancelled: the conclusion timed out while it waited.
            return failed(Task.isCancelled ? "timed out" : "the thread could not be opened")
        }
        turns.concluding = true
        idle.sendHidden(Self.conclusionPrompt)
        let accepted = idle.isBusy
        guard accepted else {
            turns.concluding = false
            return failed("the thread did not take the turn")
        }
        // Over as the turn ends, not when this task runs again: a waiting
        // message's turn has started by then, and it is no conclusion.
        let outcome = await Self.nextOutcome(of: engine) { turns.concluding = false }
        turns.concluding = false // also when the engine was freed
        // The case name only (FILES-01): its payload may carry the provider's text.
        guard case let .completed(_, result) = outcome else {
            return failed("the turn ended as \(String(describing: outcome).prefix { $0 != "(" })")
        }
        let text = SpecReviewThreadBlocks.parse(result.displayText, final: true).text
        return text.isEmpty ? failed("the reply was empty") : text
    }

    /// The outcome of the engine's next turn to end; `.notStarted` when no
    /// turn will end — a queued turn withdrawn, the engine let go by the
    /// center (`onTurnDropped`), or freed — so the wait never hangs.
    /// `ended` runs as that turn ends, in the engine's own step.
    static func nextOutcome(
        of engine: EmbeddedChatEngine?, ended: @escaping () -> Void = {}
    ) async -> EmbeddedChatEngine.TurnOutcome {
        await withCheckedContinuation { continuation in
            let waiter = SpecReviewOutcomeWaiter(continuation)
            guard let engine else {
                ended()
                return waiter.resume(.notStarted(message: SpecReviewOutcomeWaiter.goneMessage))
            }
            let previous = engine.onTurnFinished
            let previousDropped = engine.onTurnDropped
            let restore = { [weak engine] in
                engine?.onTurnFinished = previous
                engine?.onTurnDropped = previousDropped
            }
            // The waiter lives in these closures only: when the engine is
            // freed, so are they, and the waiter's deinit resumes.
            engine.onTurnFinished = { outcome in
                restore()
                previous?(outcome)
                ended()
                waiter.resume(outcome)
            }
            engine.onTurnDropped = {
                restore()
                previousDropped?()
                ended()
                waiter.resume(.notStarted(message: SpecReviewOutcomeWaiter.goneMessage))
            }
        }
    }

    /// A thread's rows in order: the owner's words, the assistant's replies
    /// with their blocks taken out (the running one with an open block
    /// hidden), each reply's proposed finding and its question to the
    /// author (the question's row, matched by its text; rows no reply names
    /// come last), Watchtower's lines and failed replies.
    static func threadEntries(
        messages: [ChatMessageRecord],
        liveText: (Int64) -> String?,
        questions: [SpecReviewQuestionRow],
        retryID: Int64?
    ) -> [SpecReviewThreadEntry] {
        var remaining = questions
        var out: [SpecReviewThreadEntry] = []
        for message in messages {
            let id = "m\(message.id)"
            switch message.role {
            case "user":
                out.append(.owner(id: id, text: message.text))
            case "system":
                out.append(.notice(id: id, text: message.text))
            case "assistant":
                if let live = liveText(message.id) {
                    let text = SpecReviewThreadBlocks.parse(live, final: false).text
                    if !text.isEmpty { out.append(.assistant(id: id, text: text)) }
                } else if message.status == "error" || (message.status == "partial" && message.id == retryID) {
                    // A partial row offered Retry is a reply whose error
                    // could not be written over it.
                    let failed = message.status == "error"
                    out.append(.failed(
                        id: id,
                        message: failed ? ChatErrorPresentation.message(for: message.errorCode, provider: message.provider)
                            : "The reply was not saved.",
                        detail: ChatErrorPresentation.detail(message.errorMessage),
                        canRetry: message.id == retryID && (!failed || ChatErrorPresentation.isRetryable(message.errorCode))
                    ))
                } else {
                    // A stopped reply is never read for blocks.
                    let blocks = SpecReviewThreadBlocks.parse(message.text, final: message.status == "complete")
                    if !blocks.text.isEmpty { out.append(.assistant(id: id, text: blocks.text)) }
                    if let finding = blocks.finding { out.append(.finding(id: "f\(message.id)", finding)) }
                    if let question = blocks.question, let index = remaining.firstIndex(where: { $0.question == question }) {
                        out.append(.question(remaining.remove(at: index)))
                    }
                }
            default:
                break
            }
        }
        return out + remaining.map { .question($0) }
    }

    /// The thread's conversation title: the item's own line.
    func threadTitle(_ key: String) -> String {
        if key == SpecReviewThreadKey.documentKey { return "The whole document" }
        if let heading = chapterThreads.first(where: { $0.key == key })?.heading {
            return heading
        }
        if let finding = row?.result?.findings.first(where: { $0.key == key }) { return finding.text }
        if let thesis = row?.result?.theses.first(where: { $0.key == key }) { return thesis.text }
        if let entry = row?.ledger.first(where: { $0.item.key == key }) { return entry.item.text }
        if let orphan = orphanThreads.first(where: { $0.key == key }) { return orphan.title }
        return threadFindings.first { $0.key == key }?.headline ?? key
    }
}
