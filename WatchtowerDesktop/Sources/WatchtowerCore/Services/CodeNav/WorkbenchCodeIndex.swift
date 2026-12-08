import Foundation
import Observation

/// Which kind of run a batch of index lines came from. Either way a file
/// line is a workbench file (`lang` "" = a language the CLI does not index)
/// unless it is `skipped` (ruling R21: ignored, binary, oversized, …), which
/// takes the path out of the index like `deleted`.
package enum CodeIndexRunKind: Sendable {
    /// `code index --json` over the whole folder: what it does not list is
    /// dropped when it finishes.
    case fullRun
    /// A `--serve` request for changed paths.
    case update
}

/// One workbench's symbol index, in memory (spec §7): the files the CLI
/// listed and the symbols of each, fed by `CodeIndexCenter` and queried by
/// Open Quickly, go to definition and the jump bar. While a run is in
/// flight, queries answer from what is applied so far.
///
/// The data is a value (`CodeIndexStore`): an update applies its lines here,
/// on the main actor, while a full run applies its batches off it
/// (`CodeIndexFullRunBuilder`) and `publish`es each result.
@MainActor
@Observable
package final class WorkbenchCodeIndex {
    package var state: CodeIndexState = .idle
    /// Why the owner's rules file was ignored, as the last done line said
    /// (spec §6.5); nil once a run loads it (or there is none).
    package private(set) var rulesError: String?
    /// Every file, in the order the CLI first reported it.
    package private(set) var files: [String] = []
    /// Bumped once per applied batch (or finished full run) in which a file joined or left `files` — not on a
    /// symbol-only re-index: a reader that keyed an answer to the file list (the Workchat's base-name lookup) asks
    /// again on a change.
    package private(set) var filesRevision = 0
    /// Observed: a reader of symbols or query results follows every applied batch; `files`, `filesRevision` and
    /// `rulesError` are mirrored from it only when they change, so their readers are not invalidated by each batch.
    private var store = CodeIndexStore()

    package init() {}

    /// Symbols named exactly `name` (case-sensitive), in file order.
    package func symbols(named name: String) -> [CodeSymbol] {
        guard let paths = store.definitions[name] else { return [] }
        return files.filter(paths.contains).flatMap { path in
            symbols(in: path).filter { $0.name == name }
        }
    }

    /// The language go to definition and the jump bar see in `path`: as
    /// reported, but "" for one whose files hold no code definitions
    /// (markup, styles, config — ruling R32), so navigation treats it as
    /// unsupported; nil when the file is not in the index (yet).
    package func definitionLanguage(of path: String) -> String? {
        guard let entry = store.position[path].flatMap({ store.entries[$0] }) else { return nil }
        return entry.holdsDefinitions ? entry.lang : ""
    }

    /// The symbols of one file, by line.
    package func symbols(in path: String) -> [CodeSymbol] {
        store.position[path].flatMap { store.entries[$0]?.symbols } ?? []
    }

    // MARK: Applying runs

    package func applyIndexLines(_ lines: [CodeIndexLine], from kind: CodeIndexRunKind) {
        store.apply(lines, from: kind)
        mirrorStore()
    }

    /// The corpus slots held, live and dead (tests).
    package var corpusSlotCount: Int { store.corpus.slotCount }

    /// A full run starts: files it does not list are dropped when it finishes.
    /// The in-place reference path (tests): `CodeIndexCenter` runs a full
    /// run through `makeFullRunBuilder`, which does the same off the main actor.
    package func beginFullRun() {
        store.beginFullRun()
    }

    /// The full run reached its done line. The in-place reference path, as
    /// `beginFullRun` (tests).
    package func finishFullRun() {
        store.finishFullRun()
        mirrorStore()
    }

    /// A full run that did not finish keeps everything it had (what it published).
    package func abandonFullRun() {
        store.abandonFullRun()
    }

    /// A full run starts off the main actor: the builder applies its lines
    /// to a copy of the current index, at most once per `publishInterval`
    /// (`now` is its clock), and `publish` takes each result. Nothing else may
    /// apply lines here until the run ends — `publish` replaces the whole
    /// index (`CodeIndexCenter` runs one run per root at a time).
    ///
    /// Fragile: the builder keeps the last published store (it shares its
    /// storage with this index) until the run's stream task releases it after
    /// `onExit`. A mutation here before then — an update's lines — copies the
    /// mutated storage whole, on the main actor. Today `CodeIndexCenter` keeps
    /// the run `.full`, so no update applies, until `onExit`.
    package func makeFullRunBuilder(
        publishInterval: Duration = .milliseconds(100),
        now: @escaping @Sendable () -> ContinuousClock.Instant = { .now }
    ) -> CodeIndexFullRunBuilder {
        var start = store
        start.beginFullRun()
        return CodeIndexFullRunBuilder(start, publishInterval: publishInterval, now: now)
    }

    /// A full run's batch, applied off the main actor: it becomes the index.
    package func publish(_ batch: CodeIndexFullRunBuilder.Batch) {
        store = batch.store
        mirrorStore()
    }

    private func mirrorStore() {
        // Set only on a change, so views are not invalidated by each batch.
        if rulesError != store.rulesError { rulesError = store.rulesError }
        // Every change of the file list bumps the revision in the same batch.
        if filesRevision != store.filesRevision {
            files = store.files
            filesRevision = store.filesRevision
        }
    }

    // MARK: Query

    /// Open Quickly's Files/Symbols matches for `text`, best first, at most
    /// `limit` (ranked as `CodeRanking`). An empty query lists files in
    /// boost order and no symbols; the Text scope is `code search`'s, so it
    /// answers nothing here.
    package func query(_ text: String, scope: CodeSearchScope, boosts: CodeRankingBoosts, limit: Int = 100) -> [CodeQuickResult] {
        var work = 0
        return query(text, scope: scope, boosts: boosts, limit: limit, work: &work)
    }

    /// `query`, adding its work to `work`: the corpus scan's count
    /// (`FuzzyMatcher.scanCorpus`) and one per hit ranked.
    package func query(
        _ text: String, scope: CodeSearchScope, boosts: CodeRankingBoosts, limit: Int = 100, work: inout Int
    ) -> [CodeQuickResult] {
        let trimmed = text.trimmingCharacters(in: .whitespaces)
        guard scope != .text, limit > 0 else { return [] }
        guard !trimmed.isEmpty else {
            guard scope != .symbols else { return [] }
            return CodeRanking.emptyQueryOrder(files: files, boosts: boosts).prefix(limit).map {
                CodeQuickResult(item: .file(path: $0), score: 0, titleMatches: [], pathMatches: [])
            }
        }
        let matcher = FuzzyMatcher(query: trimmed)
        let acrossFolders = trimmed.contains("/")
        let fileTags = acrossFolders ? CodeIndexStore.Tag.path : CodeIndexStore.Tag.name | CodeIndexStore.Tag.path
        let tags = (scope == .symbols ? 0 : fileTags) | (scope == .files ? 0 : CodeIndexStore.Tag.symbol)
        let boostByEntry = entryBoosts(boosts)
        var top = CodeTopRanked(limit: limit)
        var nameHit: (entry: Int, score: Int)?
        let hits = matcher.scanCorpus(store.corpus, tags: tags, work: &work)
        work += hits.count
        var index = 0
        while index < hits.count {
            let hit = hits[index]
            index += 1
            let owner = store.owners[hit.slot]
            let boost = boostByEntry.isEmpty ? 0 : boostByEntry[owner.entry] ?? 0
            switch owner.symbol {
            case CodeIndexStore.SlotOwner.nameSlot:
                // A file's name slot comes right before its path slot, and a
                // name hit implies a path hit: a name match outranks the path's.
                nameHit = (owner.entry, hit.score)
                continue
            case CodeIndexStore.SlotOwner.pathSlot:
                break
            default:
                top.offer(total: hit.score + boost + owner.group * CodeRanking.kindBonus, entry: owner.entry, symbol: owner.symbol)
                continue
            }
            let score = nameHit?.entry == owner.entry ? (nameHit?.score ?? 0) + Self.nameMatchBonus : hit.score
            top.offer(total: score + boost, entry: owner.entry, symbol: -1)
        }
        return top.rankedHits().compactMap { result($0, matcher, acrossFolders: acrossFolders) }
    }

    private static let nameMatchBonus = 16

    /// The boost of each boosted file's entry, built once per query.
    private func entryBoosts(_ boosts: CodeRankingBoosts) -> [Int: Int] {
        let tiers = CodeBoostTiers(boosts)
        var out: [Int: Int] = [:]
        for path in boosts.openTabs + boosts.recent + Array(boosts.gitModified) {
            if let id = store.position[path] { out[id] = tiers.tier(of: path) * CodeRanking.tierBonus }
        }
        return out
    }

    private func result(_ hit: CodeTopRanked.Hit, _ matcher: FuzzyMatcher, acrossFolders: Bool) -> CodeQuickResult? {
        guard let entry = store.entries[hit.entry] else { return nil }
        if hit.symbol >= 0 {
            let symbol = entry.symbols[hit.symbol]
            guard let match = matcher.fuzzyMatch(store.corpus, slot: entry.symbolSlots[hit.symbol]) else { return nil }
            return CodeQuickResult(item: .symbol(symbol), score: hit.total, titleMatches: match.matched, pathMatches: [])
        }
        if !acrossFolders, let match = matcher.fuzzyMatch(store.corpus, slot: entry.nameSlot) {
            return CodeQuickResult(item: .file(path: entry.file), score: hit.total, titleMatches: match.matched, pathMatches: [])
        }
        guard let match = matcher.fuzzyMatch(store.corpus, slot: entry.pathSlot) else { return nil }
        let inName = match.matched.filter { $0 >= entry.nameStart }.map { $0 - entry.nameStart }
        return CodeQuickResult(item: .file(path: entry.file), score: hit.total, titleMatches: inName, pathMatches: match.matched)
    }
}

/// One workbench index's data, a value: `WorkbenchCodeIndex` holds it, and a
/// full run's `CodeIndexFullRunBuilder` builds the next one off the main actor.
package struct CodeIndexStore: Sendable {
    fileprivate struct Entry: Sendable {
        let file: String
        /// As the CLI reported it; "" = a language it does not index.
        var lang: String
        /// false = `"defs":false` (ruling R32).
        var holdsDefinitions: Bool
        /// UTF-16 offset of the file name in the path.
        let nameStart: Int
        let nameSlot: Int
        let pathSlot: Int
        /// By line.
        var symbols: [CodeSymbol]
        /// Per symbol: its corpus slot, -1 for an outline entry (not listed
        /// by Open Quickly).
        var symbolSlots: [Int]
    }

    /// What a corpus slot stands for.
    fileprivate struct SlotOwner: Sendable {
        static let nameSlot = -1
        static let pathSlot = -2

        let entry: Int
        /// Into `Entry.symbols`, or `nameSlot`/`pathSlot`.
        let symbol: Int
        /// The symbol's `CodeSymbolKind.rankGroup`.
        var group = 0
    }

    fileprivate enum Tag {
        static let name: UInt8 = 1
        static let path: UInt8 = 2
        static let symbol: UInt8 = 4
    }

    fileprivate private(set) var rulesError: String?
    fileprivate private(set) var files: [String] = []
    fileprivate private(set) var filesRevision = 0
    /// A file joined or left since the last bump.
    private var membershipChanged = false
    /// By entry id (stable while the file stays).
    fileprivate private(set) var entries: [Int: Entry] = [:]
    fileprivate private(set) var position: [String: Int] = [:]
    private var nextEntryID = 0
    fileprivate private(set) var corpus = FuzzyCorpus()
    fileprivate private(set) var owners: [SlotOwner] = []
    /// name → the files defining it.
    fileprivate private(set) var definitions: [String: Set<String>] = [:]
    private var seenInFullRun: Set<String>?

    package init() {}

    fileprivate mutating func apply(_ lines: [CodeIndexLine], from kind: CodeIndexRunKind) {
        var gone = Set<String>()
        for line in lines {
            switch line {
            case let .file(result):
                guard !result.skipped else {
                    gone.insert(result.file)
                    continue
                }
                if kind == .fullRun { seenInFullRun?.insert(result.file) }
                gone.remove(result.file)
                upsert(result)
            case let .deleted(path):
                gone.formUnion(subtree(path))
            case let .done(done):
                rulesError = done.rulesError
            }
        }
        removeFiles(gone)
        compactIfWasteful()
        bumpRevisionIfChanged()
    }

    private mutating func bumpRevisionIfChanged() {
        guard membershipChanged else { return }
        membershipChanged = false
        filesRevision += 1
    }

    fileprivate mutating func beginFullRun() {
        seenInFullRun = []
    }

    fileprivate mutating func finishFullRun() {
        guard let seen = seenInFullRun else { return }
        seenInFullRun = nil
        removeFiles(Set(files.filter { !seen.contains($0) }))
        compactIfWasteful()
        bumpRevisionIfChanged()
    }

    fileprivate mutating func abandonFullRun() {
        seenInFullRun = nil
    }

    private mutating func upsert(_ result: CodeIndexFileResult) {
        let symbols = result.symbols.enumerated()
            .sorted { a, b in (a.element.line, a.element.col, a.offset) < (b.element.line, b.element.col, b.offset) }
            .map(\.element)
        if let id = position[result.file], var entry = entries[id] {
            unlinkDefinitions(entry.symbols, path: result.file)
            entry.symbolSlots.filter { $0 >= 0 }.forEach { corpus.killSlot($0) }
            entry.symbols = symbols
            entry.lang = result.lang
            entry.holdsDefinitions = result.holdsDefinitions
            entry.symbolSlots = symbolSlots(symbols, entry: id)
            entries[id] = entry
        } else {
            let id = nextEntryID
            nextEntryID += 1
            let name = CodeRanking.fileName(result.file)
            let nameSlot = addSlot(name, tag: Tag.name, SlotOwner(entry: id, symbol: SlotOwner.nameSlot))
            let pathSlot = addSlot(result.file, tag: Tag.path, SlotOwner(entry: id, symbol: SlotOwner.pathSlot))
            position[result.file] = id
            entries[id] = Entry(
                file: result.file, lang: result.lang, holdsDefinitions: result.holdsDefinitions,
                nameStart: result.file.utf16.count - name.utf16.count, nameSlot: nameSlot, pathSlot: pathSlot,
                symbols: symbols, symbolSlots: symbolSlots(symbols, entry: id)
            )
            files.append(result.file)
            membershipChanged = true
        }
        for symbol in symbols { definitions[symbol.name, default: []].insert(result.file) }
    }

    private mutating func symbolSlots(_ symbols: [CodeSymbol], entry: Int) -> [Int] {
        symbols.enumerated().map { k, symbol in
            symbol.outline ? -1 : addSlot(symbol.name, tag: Tag.symbol, SlotOwner(entry: entry, symbol: k, group: symbol.kind.rankGroup))
        }
    }

    private mutating func addSlot(_ text: String, tag: UInt8, _ owner: SlotOwner) -> Int {
        owners.append(owner)
        return corpus.appendCandidate(text, tag: tag)
    }

    /// `path` and, for a deleted folder, every file under it.
    private func subtree(_ path: String) -> [String] {
        let prefix = path.hasSuffix("/") ? path : path + "/"
        return files.filter { $0 == path || $0.hasPrefix(prefix) }
    }

    private mutating func removeFiles(_ paths: Set<String>) {
        let doomed = paths.filter { position[$0] != nil }
        guard !doomed.isEmpty else { return }
        for path in doomed {
            guard let id = position.removeValue(forKey: path), let entry = entries.removeValue(forKey: id) else { continue }
            unlinkDefinitions(entry.symbols, path: path)
            ([entry.nameSlot, entry.pathSlot] + entry.symbolSlots.filter { $0 >= 0 }).forEach { corpus.killSlot($0) }
        }
        files.removeAll { doomed.contains($0) }
        membershipChanged = true
    }

    /// Re-indexing a file kills its old symbol slots, and removing one all of
    /// its slots: once the dead outnumber half the corpus (and 4096) it is
    /// rebuilt — after every batch, so repeated full runs (a root shown again)
    /// keep it bounded, not only removals (#2386 fix round 1).
    private mutating func compactIfWasteful() {
        if corpus.deadCount > max(4096, corpus.slotCount / 2) { rebuildCorpus() }
    }

    /// Reclaims the slots of removed and re-indexed files.
    private mutating func rebuildCorpus() {
        corpus = FuzzyCorpus()
        owners = []
        for path in files {
            guard let id = position[path], let old = entries[id] else { continue }
            let nameSlot = addSlot(CodeRanking.fileName(path), tag: Tag.name, SlotOwner(entry: id, symbol: SlotOwner.nameSlot))
            let pathSlot = addSlot(path, tag: Tag.path, SlotOwner(entry: id, symbol: SlotOwner.pathSlot))
            entries[id] = Entry(
                file: path, lang: old.lang, holdsDefinitions: old.holdsDefinitions, nameStart: old.nameStart, nameSlot: nameSlot, pathSlot: pathSlot,
                symbols: old.symbols, symbolSlots: symbolSlots(old.symbols, entry: id)
            )
        }
    }

    private mutating func unlinkDefinitions(_ symbols: [CodeSymbol], path: String) {
        for name in Set(symbols.map(\.name)) {
            definitions[name]?.remove(path)
            if definitions[name]?.isEmpty == true { definitions[name] = nil }
        }
    }
}

/// A full run's index, built off the main actor (the upserts, the prune at
/// the done line and the corpus compaction): lines are applied to the
/// builder's own copy and the result handed to `WorkbenchCodeIndex.publish`,
/// which only swaps it in. `CodeIndexCenter` feeds it from the run's stream
/// task, one chunk at a time.
///
/// The CLI writes a line per file, so a chunk is about one file; applying and
/// publishing each would copy the whole index per file (the main actor holds
/// the last published one). So lines wait and go out together at most once
/// per `publishInterval` — at once with a done line, and the rest by `flush`
/// when the stream ends. No timer runs: held lines go out with the next
/// chunk, the done line or the end of the stream, so a CLI that is quiet for
/// a while (one big file) holds the progress, and what Open Quickly finds,
/// where they were until then.
package actor CodeIndexFullRunBuilder {
    /// Applied lines: the whole index after them.
    package struct Batch: Sendable {
        fileprivate let store: CodeIndexStore
        /// The lines applied (a done line included).
        package let lineCount: Int
        /// A done line was among them: the run is complete and pruned.
        package let finished: Bool
    }

    private var store: CodeIndexStore
    /// The index last handed out — the main actor holds it until the next
    /// batch replaces it.
    private var published: CodeIndexStore
    /// The one handed out before it: kept until the main actor has swapped
    /// it out, so its storage is freed here, not on the main actor.
    private var retired: CodeIndexStore?
    private let publishInterval: Duration
    private let now: @Sendable () -> ContinuousClock.Instant
    private var lastPublished: ContinuousClock.Instant?
    /// Lines held back since the last batch, in order.
    private var pending: [CodeIndexLine] = []

    fileprivate init(_ start: CodeIndexStore, publishInterval: Duration, now: @escaping @Sendable () -> ContinuousClock.Instant) {
        store = start
        published = start
        self.publishInterval = publishInterval
        self.now = now
    }

    /// Takes a chunk's lines: a batch when they go out now (the first chunk,
    /// a done line, or `publishInterval` since the last batch), else nil —
    /// held for the next one.
    package func apply(_ lines: [CodeIndexLine]) -> Batch? {
        pending += lines
        let due = lastPublished.map { now() - $0 >= publishInterval } ?? true
        guard due || lines.contains(where: \.isDone) else { return nil }
        return applyPending()
    }

    /// The stream ended: the lines still held back, if any.
    package func flush() -> Batch? {
        pending.isEmpty ? nil : applyPending()
    }

    private func applyPending() -> Batch {
        // The main actor took the previous batch before this one was asked
        // for: what it dropped then is only ours.
        retired = nil
        let lines = pending
        pending = []
        store.apply(lines, from: .fullRun)
        let finished = lines.contains(where: \.isDone)
        if finished { store.finishFullRun() }
        retired = published
        published = store
        lastPublished = now()
        return Batch(store: store, lineCount: lines.count, finished: finished)
    }
}

/// The best `limit` hits of a query, kept in a min-heap as they are offered
/// (no sort of every match on a one-letter query). Ordered as
/// `CodeRanking.rank`: higher total first, then offer order.
struct CodeTopRanked {
    struct Hit {
        let total: Int
        let order: Int
        let entry: Int
        /// -1 = the file itself.
        let symbol: Int

        /// Ranks below `other`.
        func isWorse(than other: Self) -> Bool {
            total != other.total ? total < other.total : order > other.order
        }
    }

    private let limit: Int
    private var heap: [Hit] = []
    private var offered = 0

    init(limit: Int) {
        self.limit = limit
        heap.reserveCapacity(limit)
    }

    mutating func offer(total: Int, entry: Int, symbol: Int) {
        let hit = Hit(total: total, order: offered, entry: entry, symbol: symbol)
        offered += 1
        if heap.count < limit {
            heap.append(hit)
            siftUp(heap.count - 1)
        } else if heap[0].isWorse(than: hit) {
            heap[0] = hit
            siftDown(0)
        }
    }

    func rankedHits() -> [Hit] {
        heap.sorted { $1.isWorse(than: $0) }
    }

    private mutating func siftUp(_ start: Int) {
        var child = start
        while child > 0 {
            let parent = (child - 1) / 2
            guard heap[child].isWorse(than: heap[parent]) else { return }
            heap.swapAt(child, parent)
            child = parent
        }
    }

    private mutating func siftDown(_ start: Int) {
        var parent = start
        while true {
            var worst = parent
            for child in [2 * parent + 1, 2 * parent + 2] where child < heap.count && heap[child].isWorse(than: heap[worst]) {
                worst = child
            }
            guard worst != parent else { return }
            heap.swapAt(parent, worst)
            parent = worst
        }
    }
}
