import Foundation
import WatchtowerCore
import WatchtowerInterface

/// The Inbox setup behind its screens, one for the first setup and for Tune
/// (spec 2026-12-30-inbox-setup-mac). Nothing is saved but by `looksRight()`
/// and `skip()`, and until then the owner's words and marks are kept in their
/// own row. The model owns its tasks, so leaving the screen ends nothing.
@MainActor
@Observable
final class InboxSetupViewModel {
    enum Place {
        case first, tune
    }

    enum Screen: Equatable {
        case loading, unreadable(String), damaged, words, drafting, check
    }

    /// The rules on the check screen.
    private struct ShownList {
        var rules: [InboxRule]
        var wishes: [String] = []
        /// The setup's revision it was made on. A save sends this one, not the
        /// newest read: a change made elsewhere is refused, not written over.
        let revision: Int64
        /// The words it was made from (C108).
        let words: String
        /// Differs from what is saved, so only the owner drops it.
        var isUnsaved: Bool
        /// The owner has had it on the check screen.
        var wasShown = true
    }

    /// The rules a new list is made over.
    private struct Base {
        let rules: [InboxRule]
        let revision: Int64
        let wasShown: Bool
    }

    static let maxWords = 4_000
    private static let writeDelay: Duration = .milliseconds(500)
    private static let retryDelay: Duration = .seconds(5)
    private static let quitLimit: Duration = .seconds(2)

    private(set) var screen = Screen.loading
    var words = "" {
        didSet {
            guard words != oldValue, !isAdopting else { return }
            wordsAreSaved = false
            clearLines()
            keep()
        }
    }
    private(set) var guesses: [InboxGuess] = []
    /// The rules as last read or saved; `rules` is the list on the screen.
    private(set) var savedRules: [InboxRule] = []
    private(set) var waiting = 0
    /// "new", "rules" or "skipped"; "" before the first read.
    private(set) var state = ""
    /// Why there is no draft (screen 9).
    private(set) var draftError: String?
    private(set) var saveError: String?
    private(set) var changedLine: String?
    /// A save of the first setup was refused, since the setup is another one by
    /// now, and none has worked after it. Outlives `changedLine`, which goes
    /// with the next press.
    private(set) var wasRefused = false
    /// A save's failure or refusal that no screen has shown yet.
    private(set) var hasNews = false
    private(set) var unsavedLine: String?
    private(set) var isSaving = false
    /// `stop()` was called: the words go nowhere from here on.
    private(set) var isStopped = false
    private var list: ShownList?
    /// true Important, false Not really. A mark on a guess that is not offered
    /// now stays, unseen, and goes with the next draft: Go answers for it.
    private var marks: [InboxSetupMark: Bool] = [:]

    @ObservationIgnored private let tower: any InboxSetupTower
    @ObservationIgnored private let draft: any InboxSetupDrafting
    @ObservationIgnored private let store: any InboxSetupWordsStore
    @ObservationIgnored private let clock: any Clock<Duration>

    // The setup as last read.
    @ObservationIgnored private var savedWords = ""
    @ObservationIgnored private var revision: Int64 = 0
    @ObservationIgnored private var reads = 0
    /// The newest read whose answer counts; an older one is dropped.
    @ObservationIgnored private var appliedRead = 0
    /// The kept row was read, or the owner started over. Before that the row
    /// is never written: it may hold words not seen yet.
    @ObservationIgnored private var hasReadKept = false
    /// The field holds the saved words and the owner has not touched it.
    @ObservationIgnored private var wordsAreSaved = false
    @ObservationIgnored private var isAdopting = false

    @ObservationIgnored private var call = 0
    @ObservationIgnored private var callTask: Task<Void, Never>?

    // The kept row: one write at a time, always of the newest text.
    @ObservationIgnored private var hasUnwritten = false
    /// Nothing is left to keep: the next write removes the row.
    @ObservationIgnored private var removesRow = false
    /// The row is left over from a save or Start Over, not from an owner's
    /// change: a removal that fails is tried again without a line.
    @ObservationIgnored private var isLeftover = false
    @ObservationIgnored private var writeTimer: Task<Void, Never>?
    @ObservationIgnored private var writer: Task<Void, Never>?

    init(
        tower: any InboxSetupTower,
        draft: any InboxSetupDrafting,
        store: any InboxSetupWordsStore,
        clock: any Clock<Duration>
    ) {
        self.tower = tower
        self.draft = draft
        self.store = store
        self.clock = clock
    }

    deinit { callTask?.cancel() }

    // MARK: - What the screens show

    var rules: [InboxRule] { list?.rules ?? [] }
    var wishes: [String] { list?.wishes ?? [] }

    /// Go counts code points of the trimmed words, so this does too.
    var tooLongLine: String? {
        Self.trimmed(words).unicodeScalars.count > Self.maxWords ? "Your words are too long: 4,000 characters at most" : nil
    }

    var tooManyLine: String? { InboxSetupRules.tooManyLine(rules.count) }

    var wordsChangedLine: String? {
        guard let list, Self.trimmed(list.words) != Self.trimmed(words) else { return nil }
        return "Your words changed after this list was made. Edit My Words and Set Up Inbox to use them."
    }

    var canSetUp: Bool { (!Self.trimmed(words).isEmpty || hasImportant) && tooLongLine == nil }
    var canLookRight: Bool { tooManyLine == nil && tooLongLine == nil && !isSaving }
    var canSaveGuesses: Bool { draftError != nil && hasImportant }

    var skipTitle: String {
        let title = "Just show what waits for me"
        return waiting > 0 ? "\(title) · \(waiting)" : title
    }

    /// true Important, false Not really, nil not marked.
    func mark(of guess: InboxGuess) -> Bool? { // swiftlint:disable:this discouraged_optional_boolean
        marks[Self.mark(guess)]
    }

    func setMark(_ value: Bool?, for guess: InboxGuess) { // swiftlint:disable:this discouraged_optional_boolean
        let mark = Self.mark(guess)
        guard screen != .drafting, guesses.contains(where: { Self.mark($0) == mark }), marks[mark] != value else { return }
        marks[mark] = value
        clearLines()
        keep()
    }

    /// Of the guesses on the screen: an unseen mark enables nothing.
    private var hasImportant: Bool { guesses.contains { mark(of: $0) == true } }

    private static func mark(_ guess: InboxGuess) -> InboxSetupMark {
        InboxSetupMark(kind: guess.kind, id: guess.id)
    }

    private static func trimmed(_ text: String) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    // MARK: - Reading

    /// Also Try Again. Typed words, a list on the check screen and a running
    /// call stay as they are; so does the screen when a later read fails.
    func load() async {
        guard !isStopped else { return }
        if case .unreadable = screen { screen = .loading }
        // Its own task: a view that goes away does not turn the read into an error.
        await Task {
            guard let failure = await read(), isOpening else { return }
            screen = .unreadable(failure)
        }.value
    }

    /// Nothing is on the screen yet that a read could take away.
    private var isOpening: Bool {
        switch screen {
        case .loading, .unreadable, .damaged: true
        case .words, .drafting, .check: false
        }
    }

    /// Reads the setup, and the kept words until they were read once.
    /// Returns why it failed; nil also when a newer read has answered.
    private func read() async -> String? {
        reads += 1
        let number = reads
        do {
            let setup = try await tower.get()
            let kept = hasReadKept ? nil : try await store.read()
            guard !isStopped, number > appliedRead else { return nil }
            appliedRead = number
            apply(setup, kept: kept)
            return nil
        } catch {
            return isStopped || number <= appliedRead ? nil : error.localizedDescription
        }
    }

    private func apply(_ setup: InboxSetupGetResponse, kept: InboxSetupKeptRead?) {
        state = setup.state
        savedWords = setup.words
        savedRules = setup.rules
        revision = setup.revision
        waiting = setup.waiting
        guesses = setup.hasData ? setup.guesses : []
        if !hasReadKept, let kept {
            switch kept {
            case .damaged:
                screen = .damaged
                return
            case .none:
                openField(with: nil)
            case .kept(let kept):
                openField(with: kept)
            }
        }
        followSavedWords()
        if isOpening { land() }
    }

    /// The field's first words: the kept ones, else the saved ones. What a
    /// chat added before they were read comes after them.
    private func openField(with kept: InboxSetupKept?) {
        let early = words
        adopt(kept?.words ?? savedWords)
        for mark in kept?.important ?? [] { marks[mark] = true }
        for mark in kept?.notReally ?? [] { marks[mark] = false }
        wordsAreSaved = kept == nil
        hasReadKept = true
        receive(words: early)
    }

    /// Changes the field without an owner's edit: nothing is written.
    private func adopt(_ text: String) {
        isAdopting = true
        words = text
        isAdopting = false
    }

    /// A field the owner has not touched shows the words saved last, also when
    /// they were saved elsewhere; not beside a list, which has its own words.
    private func followSavedWords() {
        guard wordsAreSaved, list == nil, screen != .drafting else { return }
        adopt(savedWords)
    }

    /// The screen to rest on: the saved rules, else the words.
    private func land() {
        list = nil
        followSavedWords()
        guard !savedRules.isEmpty else {
            screen = .words
            return
        }
        list = ShownList(rules: savedRules, revision: revision, words: savedWords, isUnsaved: false)
        screen = .check
    }

    /// Removes the damaged row and opens the field. A removal that fails is
    /// tried again, as every write of the row.
    func startOver() async {
        guard screen == .damaged, !isStopped else { return }
        removesRow = true
        isLeftover = true
        hasUnwritten = true
        openField(with: nil)
        land()
        list?.wasShown = false
        screen = .words
        write()
        await writer?.value
    }

    // MARK: - The draft

    /// Starts the call. The model owns it: only Cancel and `stop()` end it.
    func setUp() {
        guard !isStopped, !isSaving, screen == .words, canSetUp else { return }
        clearLines()
        draftError = nil
        write()
        call += 1
        screen = .drafting
        let number = call
        let sent = words
        let important = marked(true)
        let base = base
        callTask = Task { [weak self, draft] in
            let result: Result<InboxSetupDraft, any Error>
            do {
                result = .success(try await draft.draft(words: sent, important: important))
            } catch {
                result = .failure(error)
            }
            self?.finishCall(number, result, base: base, words: sent)
        }
    }

    private func finishCall(
        _ number: Int,
        _ result: Result<InboxSetupDraft, any Error>,
        base: Base,
        words sent: String
    ) {
        guard number == call, !isStopped else { return }
        callTask = nil
        switch result {
        case .success(let draft):
            show(draft.rules, wishes: draft.wishes, over: base, words: sent)
        case .failure(let error):
            draftError = error.localizedDescription
            screen = .words
        }
    }

    /// Without a list the saved rules came with a later read (they were saved
    /// elsewhere) and the owner has not seen them.
    private var base: Base {
        guard let list else { return Base(rules: savedRules, revision: revision, wasShown: false) }
        return Base(rules: list.rules, revision: list.revision, wasShown: list.wasShown)
    }

    /// The check screen with a new list. Saved rules the owner has not seen
    /// all stay on it, so nothing is replaced unseen.
    private func show(_ rules: [InboxRule], wishes: [String], over base: Base, words: String) {
        list = ShownList(
            rules: InboxSetupRules.merged(draft: rules, shown: base.rules, keepingAll: !base.wasShown), wishes: wishes,
            revision: base.revision, words: words, isUnsaved: true)
        draftError = nil
        screen = .check
    }

    func cancelDraft() {
        guard screen == .drafting else { return }
        endCall()
    }

    /// The answer of the ended call has an old number, so it goes nowhere.
    private func endCall() {
        call += 1
        callTask?.cancel()
        callTask = nil
        if screen == .drafting { screen = .words }
    }

    /// After a failure: the Important guesses' own rules, without AI.
    func saveGuesses() {
        guard !isStopped, !isSaving, screen == .words, canSaveGuesses else { return }
        clearLines()
        let important = guesses.filter { mark(of: $0) == true }
        show(important.map(\.rule), wishes: [], over: base, words: words)
    }

    // MARK: - Moving between the screens

    func editWords() {
        guard screen == .check, !isSaving else { return }
        clearLines()
        screen = .words
    }

    /// ‹ from the words: true when it went to the rules, false to leave to
    /// the chat. While the AI works it only leaves.
    func backFromWords() -> Bool {
        guard screen == .words, !isSaving else { return false }
        clearLines()
        draftError = nil
        guard list != nil else { return false }
        list?.wasShown = true
        screen = .check
        return true
    }

    /// ‹ from the rules: a list not saved is dropped, the words stay.
    func leaveCheck() {
        guard screen == .check, !isSaving else { return }
        clearLines()
        land()
    }

    func remove(_ rule: InboxRule) {
        guard screen == .check, !isSaving, let index = list?.rules.firstIndex(of: rule) else { return }
        clearLines()
        list?.rules.remove(at: index)
        list?.isUnsaved = true
    }

    /// Tune's Edit: what is still going on (a call, its failure, a list not
    /// saved), else the setup as it is now. A failure gives way to rules changed
    /// elsewhere since, and a list made before that, which could not be saved
    /// any more, goes with it.
    func openEdit() async {
        guard !isStopped, !isSaving, screen != .drafting else { return }
        if draftError != nil, screen == .words {
            if let list, list.revision != revision {
                self.list = nil
            } else if list != nil || savedRules.isEmpty {
                return
            }
        }
        keepingNews { clearLines() }
        draftError = nil
        if list?.isUnsaved == true {
            screen = .check
            return
        }
        appliedRead = reads
        list = nil
        screen = .loading
        await load()
    }

    /// Tune on the words, for those a chat has just added. The rules behind ‹
    /// were not shown, so a draft made now replaces none of them.
    func openWords() async {
        await openEdit()
        guard screen == .check, !isSaving else { return }
        if list?.isUnsaved == false { list?.wasShown = false }
        // The lines stay: Edit has left only those not told yet.
        screen = .words
    }

    /// Words from a chat, on a line of their own; those that already end the
    /// field are not added again.
    func receive(words new: String) {
        let new = Self.trimmed(new)
        guard !isStopped, !new.isEmpty else { return }
        var field = words
        while field.last?.isWhitespace == true { field.removeLast() }
        guard field != new, !field.hasSuffix("\n" + new) else { return }
        keepingNews { words = field.isEmpty ? new : field + "\n" + new }
    }

    private func clearLines() {
        saveError = nil
        changedLine = nil
        hasNews = false
    }

    /// For a change made away from the setup's screens: a line that was on
    /// none of them yet outlives it.
    private func keepingNews(_ change: () -> Void) {
        let news = hasNews ? (saveError, changedLine) : nil
        change()
        guard let news else { return }
        (saveError, changedLine) = news
        hasNews = true
    }

    // MARK: - Saving

    /// `onSaved` runs as soon as the save has worked, before the setup is read
    /// again: the usual Inbox is on the screen from then on.
    @discardableResult
    func looksRight(in place: Place, onSaved: () -> Void = {}) async -> Bool {
        guard screen == .check, canLookRight, let list else { return false }
        return await save(
            state: "rules", words: words, revision: list.revision, rules: list.rules, in: place, onSaved: onSaved) { $0 }
    }

    /// Too long words are not sent: the saved ones stay, and the row keeps
    /// the long ones.
    @discardableResult
    func skip(onSaved: () -> Void = {}) async -> Bool {
        guard screen == .words, !isSaving else { return false }
        let sent = tooLongLine == nil ? words : savedWords
        return await save(state: "skipped", words: sent, revision: revision, rules: [], in: .first, onSaved: onSaved) {
            // Go's own refusals already say so.
            $0.hasPrefix("Couldn't save") ? $0 : "Couldn't save: \($0)"
        }
    }

    private func save(
        state newState: String,
        words sent: String,
        revision: Int64,
        rules: [InboxRule],
        in place: Place,
        onSaved: () -> Void,
        failureLine: (String) -> String
    ) async -> Bool {
        guard !isStopped else { return false }
        isSaving = true
        defer { isSaving = false }
        clearLines()
        let pressedMarks = marks
        let sendsWords = words == sent
        do {
            try await tower.save(state: newState, words: sent, revision: revision, rules: rules)
        } catch {
            guard !isStopped else { return false }
            if (error as? TowerWriteError)?.code == .changed {
                await showChanged(in: place)
            } else {
                saveError = failureLine(error.localizedDescription)
                hasNews = true
            }
            return false
        }
        onSaved()
        guard !isStopped else { return true }
        appliedRead = reads // an answer asked for before the save is old
        state = newState
        wasRefused = false
        savedWords = sent
        if newState == "rules" { savedRules = rules }
        draftError = nil
        // Too long words were not sent, and no mark was used: the row stays whole.
        if sendsWords { forgetKept(words: sent, marks: pressedMarks) }
        // It is saved also when this read fails; then what was sent is shown.
        _ = await read()
        guard !isStopped else { return true }
        land()
        return true
    }

    /// The rules changed since the list was made: the current ones, or the
    /// words when there are none. An old list never stands for the current.
    private func showChanged(in place: Place) async {
        // Before the read, which may say that the setup is done; and after it,
        // since the owner may have left meanwhile, not told of it yet.
        if place == .first { wasRefused = true }
        let failure = await read()
        guard !isStopped else { return }
        draftError = nil
        land()
        if let failure { screen = .unreadable(failure) }
        changedLine = InboxSetupRules.changedLine
        hasNews = true
        if place == .first { wasRefused = true }
    }

    /// The lines of a save are on the screen of `place`. Told in Tune, a
    /// refusal does not bring the first setup back.
    func sawNews(in place: Place) {
        hasNews = false
        if place == .tune { forgetRefusal() }
    }

    /// The owner has left the screen that told them.
    func forgetRefusal() {
        if wasRefused { wasRefused = false }
    }

    // MARK: - The kept row

    /// The words and marks as the row holds them, the unseen marks included.
    private var kept: InboxSetupKept {
        InboxSetupKept(words: words, important: marked(true), notReally: marked(false))
    }

    private func marked(_ value: Bool) -> [InboxSetupMark] {
        marks.filter { $0.value == value }.keys.sorted { ($0.kind, $0.id) < ($1.kind, $1.id) }
    }

    /// The owner changed the words or a mark. With the words empty and no mark
    /// left on the screen the row goes, the unseen marks with it.
    private func keep() {
        guard hasReadKept else { return }
        hasUnwritten = true
        isLeftover = false
        removesRow = Self.trimmed(words).isEmpty && guesses.allSatisfy { mark(of: $0) == nil }
        scheduleWrite(after: Self.writeDelay)
    }

    /// A save landed. What it was pressed with is done, so the row goes; what
    /// the owner changed since stays in it. Only the owner changes `marks`, and
    /// `wordsAreSaved` ends only with the owner's edit, so a read during the
    /// save does not count as a change.
    private func forgetKept(words sent: String, marks pressed: [InboxSetupMark: Bool]) {
        let changed = marks.filter { pressed[$0.key] != $0.value }
        let hasDropped = changed.count < marks.count
        marks = changed
        if words == sent { wordsAreSaved = true }
        if wordsAreSaved, marks.isEmpty {
            removesRow = true
            isLeftover = true
            unsavedLine = nil
        } else {
            guard hasDropped else { return }
            removesRow = Self.trimmed(words).isEmpty && marks.isEmpty
        }
        hasUnwritten = true
        write()
    }

    private func scheduleWrite(after delay: Duration) {
        writeTimer?.cancel()
        guard !isStopped else { return }
        writeTimer = Task { [weak self, clock] in
            do { try await clock.sleep(for: delay) } catch { return }
            guard !Task.isCancelled else { return }
            self?.write()
        }
    }

    /// Writes now. While another write is on its way, that one's end starts it.
    private func write() {
        writeTimer?.cancel()
        writeTimer = nil
        guard hasUnwritten, writer == nil, !isStopped else { return }
        hasUnwritten = false
        if removesRow { marks = [:] }
        let text = removesRow ? nil : kept
        writer = Task { [weak self, store] in
            var failure: String?
            do { try await store.write(text) } catch { failure = error.localizedDescription }
            self?.finishWrite(failure)
        }
    }

    private func finishWrite(_ failure: String?) {
        writer = nil
        if let failure {
            hasUnwritten = true
            unsavedLine = isLeftover ? nil : "Not saved yet: \(failure)"
            if writeTimer == nil { scheduleWrite(after: Self.retryDelay) }
        } else {
            unsavedLine = nil
            if writeTimer == nil { write() }
        }
    }

    // MARK: - The end

    /// Ends the call and every timer; nothing is written, read or shown after
    /// it. A write or save already on its way is left to land.
    func stop() {
        isStopped = true
        endCall()
        writeTimer?.cancel()
        writeTimer = nil
    }

    /// `stop()`, then the words not written yet. A store that does not answer
    /// holds the quit for 2 seconds at most.
    func finishForQuit() async {
        stop()
        guard hasUnwritten || writer != nil else { return }
        let (ends, end) = AsyncStream.makeStream(of: Void.self)
        Task {
            await writeLast()
            end.finish()
        }
        let limit = Task { [clock] in
            do { try await clock.sleep(for: Self.quitLimit) } catch { return }
            end.finish()
        }
        for await _ in ends {}
        limit.cancel()
    }

    private func writeLast() async {
        await writer?.value
        guard hasUnwritten else { return }
        hasUnwritten = false
        do {
            try await store.write(removesRow ? nil : kept)
        } catch {
            hasUnwritten = true
        }
    }
}
