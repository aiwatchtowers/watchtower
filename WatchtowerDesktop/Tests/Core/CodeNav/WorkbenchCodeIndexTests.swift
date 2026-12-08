import XCTest
import Observation
@testable import WatchtowerCore

/// One workbench's in-memory index (spec §7): files and symbols applied
/// from the CLI's stream, a full run pruning what it no longer lists, and
/// Open Quickly's query over both.
@MainActor
final class WorkbenchCodeIndexTests: XCTestCase {
    private func symbol(_ name: String, _ kind: CodeSymbolKind, _ path: String, line: Int = 1, outline: Bool = false) -> CodeSymbol {
        CodeSymbol(name: name, kind: kind, path: path, line: line, col: 1, endLine: line, outline: outline)
    }

    private func file(_ path: String, lang: String = "swift", _ symbols: [CodeSymbol] = []) -> CodeIndexLine {
        .file(CodeIndexFileResult(file: path, lang: lang, symbols: symbols))
    }

    func testAppliedFilesAndSymbols() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([
            file("a.swift", [symbol("Buffer", .class, "a.swift", line: 1), symbol("save", .method, "a.swift", line: 9)]),
            file("b.swift", [symbol("save", .function, "b.swift", line: 3)]),
            file("notes.txt", lang: "")
        ], from: .fullRun)
        XCTAssertEqual(index.files, ["a.swift", "b.swift", "notes.txt"])
        XCTAssertEqual(index.symbols(named: "save").map(\.path).sorted(), ["a.swift", "b.swift"])
        XCTAssertEqual(index.symbols(named: "Save"), [], "definition lookup is case-sensitive")
        XCTAssertEqual(index.symbols(in: "a.swift").map(\.name), ["Buffer", "save"])
    }

    /// #2386 fix round 1: each full run re-indexes every file and kills its old symbol slots; the corpus is
    /// compacted once the dead outgrow the live, so repeated runs (a root shown again) keep it bounded.
    func testRepeatedFullRunsKeepTheCorpusBounded() {
        let index = WorkbenchCodeIndex()
        let lines = (0..<100).map { n in
            file("f\(n).swift", (0..<50).map { k in symbol("s\(n)_\(k)", .function, "f\(n).swift", line: k + 1) })
        }
        let live = 100 * 52
        for _ in 0..<6 {
            index.beginFullRun()
            index.applyIndexLines(lines, from: .fullRun)
            index.finishFullRun()
        }
        XCTAssertLessThanOrEqual(index.corpusSlotCount, 2 * live + 4096, "slots: \(index.corpusSlotCount)")
        XCTAssertEqual(index.symbols(named: "s7_3").map(\.path), ["f7.swift"], "still found after compaction")
        guard case let .symbol(found)? = index.query("s7_3", scope: .symbols, boosts: .none).first?.item else {
            return XCTFail("Open Quickly finds the symbol after compaction")
        }
        XCTAssertEqual(found.path, "f7.swift")
    }

    /// A batch in which a file joins or leaves bumps the revision once; a re-index of a known file does not.
    func testTheFilesRevisionFollowsMembership() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([file("a.swift"), file("b.swift")], from: .update)
        XCTAssertEqual(index.filesRevision, 1, "one bump per batch")
        index.applyIndexLines([file("a.swift", [symbol("A", .class, "a.swift")])], from: .update)
        XCTAssertEqual(index.filesRevision, 1, "same files")
        index.applyIndexLines([.deleted("b.swift"), file("c.swift")], from: .update)
        XCTAssertEqual(index.filesRevision, 2, "a rename keeping the count still changes it")
        index.beginFullRun()
        index.applyIndexLines([file("a.swift")], from: .fullRun)
        XCTAssertEqual(index.filesRevision, 2)
        index.finishFullRun()
        XCTAssertEqual(index.filesRevision, 3, "the run dropped c.swift")
    }

    /// A full run's batches applied off the main actor (`CodeIndexFullRunBuilder`) and published leave the same
    /// index as the same batches applied in place: files and their order, the revision, the rules error, symbols,
    /// languages, Open Quickly's answers and the corpus — prune at the done line included.
    func testAFullRunBuiltOffTheMainActorMatchesOneAppliedInPlace() async {
        let before: [CodeIndexLine] = [
            file("a.swift", [symbol("Old", .class, "a.swift")]),
            file("gone.swift", [symbol("Gone", .function, "gone.swift")]),
            file("lib/x.go", lang: "go")
        ]
        let batches: [[CodeIndexLine]] = [
            [file("a.swift", [symbol("Buffer", .class, "a.swift"), symbol("save", .method, "a.swift", line: 4)])],
            [],
            [
                file("b.swift", [symbol("save", .function, "b.swift")]),
                .file(CodeIndexFileResult(file: "lib/x.go", lang: "go", symbols: [], skipped: true))
            ],
            [file("README.md", lang: "markdown", [symbol("Intro", .module, "README.md", outline: true)]),
             .done(CodeIndexDone(files: 3, symbols: 3, ms: 1, rulesError: "bad YAML"))]
        ]
        let inPlace = WorkbenchCodeIndex()
        let built = WorkbenchCodeIndex()
        for index in [inPlace, built] { index.applyIndexLines(before, from: .update) }

        inPlace.beginFullRun()
        for (n, lines) in batches.enumerated() {
            inPlace.applyIndexLines(lines, from: .fullRun)
            if n == batches.count - 1 { inPlace.finishFullRun() }
        }

        let builder = built.makeFullRunBuilder(publishInterval: .zero)
        var finished: [Bool] = []
        for lines in batches {
            guard let batch = await builder.apply(lines) else { return XCTFail("a zero interval publishes every chunk") }
            XCTAssertEqual(batch.lineCount, lines.count)
            finished.append(batch.finished)
            built.publish(batch)
        }
        XCTAssertEqual(finished, [false, false, false, true], "only the batch with the done line finishes the run")

        XCTAssertEqual(built.files, inPlace.files)
        XCTAssertEqual(built.files, ["a.swift", "b.swift", "README.md"], "the run pruned gone.swift and the skipped lib/x.go")
        XCTAssertEqual(built.filesRevision, inPlace.filesRevision)
        XCTAssertEqual(built.rulesError, "bad YAML")
        XCTAssertEqual(built.corpusSlotCount, inPlace.corpusSlotCount)
        for name in ["save", "Buffer", "Old", "Gone", "Intro"] {
            XCTAssertEqual(built.symbols(named: name), inPlace.symbols(named: name), name)
        }
        for path in ["a.swift", "b.swift", "README.md", "gone.swift", "lib/x.go"] {
            XCTAssertEqual(built.symbols(in: path), inPlace.symbols(in: path), path)
            XCTAssertEqual(built.definitionLanguage(of: path), inPlace.definitionLanguage(of: path), path)
        }
        for query in ["", "sav", "buf", "a.sw", "intro"] {
            XCTAssertEqual(built.query(query, scope: .all, boosts: .none), inPlace.query(query, scope: .all, boosts: .none), query)
        }
    }

    /// The builder works on its own copy: the index answers from what was published, so a batch not yet published
    /// (or one of a run dropped as stale) changes nothing; an empty batch publishes the index unchanged.
    func testAFullRunChangesTheIndexOnlyWhenABatchIsPublished() async {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([file("a.swift", [symbol("A", .class, "a.swift")]), file("b.swift")], from: .update)
        let builder = index.makeFullRunBuilder(publishInterval: .zero)

        guard let empty = await builder.apply([]) else { return XCTFail("a zero interval publishes every chunk") }
        XCTAssertEqual(empty.lineCount, 0)
        XCTAssertFalse(empty.finished)
        index.publish(empty)
        XCTAssertEqual(index.files, ["a.swift", "b.swift"])
        XCTAssertEqual(index.filesRevision, 1, "an empty batch changes no membership")

        guard let unpublished = await builder.apply([file("c.swift"), .done(CodeIndexDone(files: 1, symbols: 0, ms: 1))]) else {
            return XCTFail("a done line always publishes")
        }
        XCTAssertTrue(unpublished.finished)
        XCTAssertEqual(index.files, ["a.swift", "b.swift"], "nothing changes before the batch is published")
        XCTAssertEqual(index.symbols(named: "A").map(\.path), ["a.swift"])

        index.publish(unpublished)
        XCTAssertEqual(index.files, ["c.swift"], "the done line pruned what the run did not list")
        XCTAssertEqual(index.filesRevision, 3, "c.swift joined and the prune at the done line: one bump each, as in place")
        XCTAssertEqual(index.symbols(named: "A"), [])
    }

    /// A full run publishes a batch per interval and most change symbols only: such a batch is a change for a reader
    /// of symbols, but none for a reader of the file list, its revision or the rules error — those are mirrored only
    /// when they differ. A batch that adds a file is a change for the file list.
    func testABatchThatChangesOnlySymbolsIsNoChangeForTheFileList() async {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([file("a.swift"), file("b.swift")], from: .update)
        let builder = index.makeFullRunBuilder(publishInterval: .zero)

        guard let symbolsOnly = await builder.apply([file("a.swift", [symbol("A", .class, "a.swift")])]) else {
            return XCTFail("a zero interval publishes every chunk")
        }
        let listChanged = ChangeFlag()
        withObservationTracking {
            _ = index.files
            _ = index.filesRevision
            _ = index.rulesError
        } onChange: { listChanged.set() }
        let symbolsChanged = ChangeFlag()
        withObservationTracking { _ = index.symbols(named: "A") } onChange: { symbolsChanged.set() }
        index.publish(symbolsOnly)
        XCTAssertEqual(index.symbols(named: "A").map(\.path), ["a.swift"], "the batch was applied")
        XCTAssertTrue(symbolsChanged.isSet, "a reader of symbols follows every batch")
        XCTAssertFalse(listChanged.isSet, "the file list, its revision and the rules error were not written")

        guard let added = await builder.apply([file("c.swift")]) else { return XCTFail("a zero interval publishes every chunk") }
        let filesChanged = ChangeFlag()
        withObservationTracking { _ = index.files } onChange: { filesChanged.set() }
        index.publish(added)
        XCTAssertTrue(filesChanged.isSet, "a new file is a change of the list")
        XCTAssertEqual(index.files, ["a.swift", "b.swift", "c.swift"])
    }

    /// The CLI writes a line per file, so a chunk is about one file: the builder holds lines back and publishes at
    /// most once per interval — the first chunk at once, a done line always, the rest by `flush` — with every line
    /// applied, in order, to the same index as one in-place run.
    func testAFullRunCoalescesChunksIntoFewPublishes() async {
        final class ManualClock: @unchecked Sendable {
            private let lock = NSLock()
            private var instant = ContinuousClock.now
            var now: ContinuousClock.Instant { lock.withLock { instant } }
            func advance(_ step: Duration) { lock.withLock { instant += step } }
        }
        let clock = ManualClock()
        let chunks = (0 ..< 50).map { n in [file("f\(n).swift", [symbol("S\(n)", .function, "f\(n).swift")])] }
        let done = CodeIndexLine.done(CodeIndexDone(files: 50, symbols: 50, ms: 1))
        let inPlace = WorkbenchCodeIndex()
        inPlace.beginFullRun()
        inPlace.applyIndexLines(chunks.flatMap { $0 } + [done], from: .fullRun)
        inPlace.finishFullRun()

        let built = WorkbenchCodeIndex()
        let builder = built.makeFullRunBuilder(publishInterval: .milliseconds(100)) { clock.now }
        var publishes: [Int] = []
        for chunk in chunks {
            if let batch = await builder.apply(chunk) {
                publishes.append(batch.lineCount)
                built.publish(batch)
            }
            clock.advance(.milliseconds(10))
        }
        XCTAssertEqual(publishes.first, 1, "the first chunk goes out at once")
        XCTAssertLessThanOrEqual(publishes.count, 6, "50 chunks 10 ms apart, at most one batch per 100 ms: \(publishes)")
        XCTAssertLessThan(built.files.count, 50, "lines since the last batch are held back")

        guard let last = await builder.apply([done]) else { return XCTFail("a done line always publishes") }
        XCTAssertTrue(last.finished)
        built.publish(last)
        let leftover = await builder.flush()
        XCTAssertNil(leftover, "nothing is held back after the done line")
        XCTAssertEqual(publishes.reduce(0, +) + last.lineCount, 51, "every line applied once")
        XCTAssertEqual(built.files, inPlace.files)
        XCTAssertGreaterThan(last.lineCount, 1, "the done line took the held-back lines along")
        XCTAssertEqual(built.filesRevision, publishes.count + 1, "one bump per batch that added files, the done one included")
        XCTAssertEqual(built.symbols(named: "S49").map(\.path), ["f49.swift"])
        XCTAssertEqual(built.query("s4", scope: .all, boosts: .none), inPlace.query("s4", scope: .all, boosts: .none))

        // A stream ending with lines held back and no done line: `flush` hands them over, not finished.
        let cut = WorkbenchCodeIndex()
        let cutBuilder = cut.makeFullRunBuilder(publishInterval: .seconds(60)) { clock.now }
        guard let first = await cutBuilder.apply(chunks[0]) else { return XCTFail("the first chunk goes out at once") }
        cut.publish(first)
        let second = await cutBuilder.apply(chunks[1])
        let third = await cutBuilder.apply(chunks[2])
        XCTAssertNil(second, "held back within the interval")
        XCTAssertNil(third, "held back within the interval")
        guard let rest = await cutBuilder.flush() else { return XCTFail("flush hands over the held lines") }
        XCTAssertEqual(rest.lineCount, 2)
        XCTAssertFalse(rest.finished)
        cut.publish(rest)
        XCTAssertEqual(cut.files, ["f0.swift", "f1.swift", "f2.swift"])
    }

    /// A run abandoned after some batches keeps what it published; the next update applies on top of it with no
    /// prune left pending from the abandoned run.
    func testAnAbandonedFullRunKeepsWhatItPublished() async {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([file("a.swift"), file("b.swift")], from: .update)
        let builder = index.makeFullRunBuilder(publishInterval: .zero)
        guard let batch = await builder.apply([file("c.swift")]) else { return XCTFail("a zero interval publishes every chunk") }
        index.publish(batch)
        index.abandonFullRun()
        XCTAssertEqual(index.files, ["a.swift", "b.swift", "c.swift"])
        index.finishFullRun()
        XCTAssertEqual(index.files, ["a.swift", "b.swift", "c.swift"], "no prune is left pending")
        index.applyIndexLines([.deleted("a.swift")], from: .update)
        XCTAssertEqual(index.files, ["b.swift", "c.swift"])
    }

    /// Ruling R31: go to definition searches text only in a file whose
    /// language the index does not read.
    func testTheDefinitionLanguageOfAFileAsTheCLIReportedIt() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([file("a.swift"), file("run.pl", lang: "")], from: .fullRun)
        XCTAssertEqual(index.definitionLanguage(of: "a.swift"), "swift")
        XCTAssertEqual(index.definitionLanguage(of: "run.pl"), "", "a workbench file in a language the CLI does not index")
        XCTAssertNil(index.definitionLanguage(of: "other.go"), "not (yet) in the index")
        index.applyIndexLines([file("run.pl", lang: "perl")], from: .update)
        XCTAssertEqual(index.definitionLanguage(of: "run.pl"), "perl", "an update replaces it")
        index.applyIndexLines([.deleted("run.pl")], from: .update)
        XCTAssertNil(index.definitionLanguage(of: "run.pl"))
    }

    /// Ruling R32: a file whose language holds no code definitions
    /// (`"defs":false`) reads as unsupported for navigation.
    func testTheDefinitionLanguageOfMarkupAndConfigIsUnsupported() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([
            file("a.swift"), file("run.pl", lang: ""),
            .file(CodeIndexFileResult(file: "README.md", lang: "markdown", symbols: [], holdsDefinitions: false))
        ], from: .fullRun)
        XCTAssertEqual(index.definitionLanguage(of: "a.swift"), "swift")
        XCTAssertEqual(index.definitionLanguage(of: "run.pl"), "")
        XCTAssertEqual(index.definitionLanguage(of: "README.md"), "", "markup: text search, like an unsupported language")
        XCTAssertNil(index.definitionLanguage(of: "other.go"), "not (yet) in the index")
        index.applyIndexLines([.file(CodeIndexFileResult(file: "README.md", lang: "markdown", symbols: []))], from: .update)
        XCTAssertEqual(index.definitionLanguage(of: "README.md"), "markdown", "an update replaces the flag")
    }

    func testDeletedRemovesTheFileAndItsSubtree() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([
            file("lib/a.swift", [symbol("A", .struct, "lib/a.swift")]),
            file("lib/sub/b.swift", [symbol("B", .struct, "lib/sub/b.swift")]),
            file("library.swift", [symbol("L", .struct, "library.swift")])
        ], from: .fullRun)
        index.applyIndexLines([.deleted("lib")], from: .update)
        XCTAssertEqual(index.files, ["library.swift"])
        XCTAssertEqual(index.symbols(named: "A"), [])
        XCTAssertEqual(index.symbols(in: "lib/sub/b.swift"), [])
        index.applyIndexLines([.deleted("library.swift")], from: .update)
        XCTAssertEqual(index.files, [])
        XCTAssertEqual(index.symbols(named: "L"), [])
    }

    func testAnUpdateReplacesSymbolsAddsWorkbenchFilesAndDropsSkippedOnes() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([file("a.swift", [symbol("Old", .class, "a.swift")]), file("dist/old.js", lang: "javascript")], from: .fullRun)
        index.applyIndexLines([
            file("a.swift", [symbol("New", .class, "a.swift")]),
            file("notes.txt", lang: ""),
            .file(CodeIndexFileResult(file: "dist/x.js", lang: "", symbols: [], skipped: true)),
            .file(CodeIndexFileResult(file: "dist/old.js", lang: "", symbols: [], skipped: true))
        ], from: .update)
        XCTAssertEqual(index.symbols(named: "Old"), [])
        XCTAssertEqual(index.symbols(named: "New").count, 1)
        XCTAssertEqual(index.files, ["a.swift", "notes.txt"], "a new unsupported file is listed; skipped paths are not, and leave if listed")
    }

    /// Spec §6.5: the rules file's error is the last done line's, from a
    /// full run or an update alike; a line carrying none clears it.
    func testTheRulesErrorFollowsTheLastDoneLine() {
        let index = WorkbenchCodeIndex()
        XCTAssertNil(index.rulesError)
        index.applyIndexLines([file("a.swift"), .done(CodeIndexDone(files: 1, symbols: 0, ms: 1, rulesError: "bad YAML"))], from: .fullRun)
        XCTAssertEqual(index.rulesError, "bad YAML")
        index.applyIndexLines([file("a.swift")], from: .update)
        XCTAssertEqual(index.rulesError, "bad YAML", "a batch without a done line keeps it")
        index.applyIndexLines([.done(CodeIndexDone(files: 1, symbols: 0, ms: 1))], from: .update)
        XCTAssertNil(index.rulesError, "the fixed file loaded")
    }

    func testAFullRunPrunesWhatItNoLongerLists() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([file("a.swift"), file("b.swift", [symbol("B", .class, "b.swift")])], from: .fullRun)
        index.beginFullRun()
        index.applyIndexLines([file("a.swift")], from: .fullRun)
        XCTAssertEqual(index.files, ["a.swift", "b.swift"], "queries answer from the current index during the run")
        index.finishFullRun()
        XCTAssertEqual(index.files, ["a.swift"])
        XCTAssertEqual(index.symbols(named: "B"), [])
    }

    func testQueryRanksFilesAndSymbols() throws {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines([
            file("ViewModels/CodeFileBuffer.swift", [symbol("CodeFileBuffer", .class, "ViewModels/CodeFileBuffer.swift")]),
            file("Models/ConfigBuffer.swift", [symbol("ConfigBuffer", .class, "Models/ConfigBuffer.swift")]),
            file("README.md", lang: "markdown", [symbol("CodeFileBuffer notes", .module, "README.md", outline: true)])
        ], from: .fullRun)
        let files = index.query("cfbuf", scope: .files, boosts: .none)
        XCTAssertEqual(files.map(\.title), ["CodeFileBuffer.swift", "ConfigBuffer.swift"])
        XCTAssertEqual(files.first?.titleMatches, [0, 4, 8, 9, 10])
        let symbols = index.query("cfbuf", scope: .symbols, boosts: .none)
        XCTAssertEqual(symbols.map(\.title), ["CodeFileBuffer", "ConfigBuffer"], "outline entries stay out of Symbols")
        let path = try XCTUnwrap(index.query("vm/cfb", scope: .files, boosts: .none).first)
        XCTAssertEqual(path.item, .file(path: "ViewModels/CodeFileBuffer.swift"))
        XCTAssertEqual(path.pathMatches, [0, 4, 10, 11, 15, 19])
        XCTAssertEqual(path.titleMatches, [0, 4, 8])
        XCTAssertEqual(index.query("cfbuf", scope: .text, boosts: .none), [], "text answers come from code search")
        XCTAssertEqual(index.query("cfbuf", scope: .all, boosts: .none).count, 4)
    }

    func testEmptyQueryListsFilesInBoostOrder() {
        let index = WorkbenchCodeIndex()
        index.applyIndexLines(["a.go", "b.go", "c.go", "d.go"].map { file($0, lang: "go") }, from: .fullRun)
        let boosts = CodeRankingBoosts(openTabs: ["c.go"], recent: ["d.go"], gitModified: ["b.go"])
        XCTAssertEqual(index.query("", scope: .all, boosts: boosts).map(\.title), ["c.go", "d.go", "b.go", "a.go"])
        XCTAssertEqual(index.query("  ", scope: .symbols, boosts: boosts), [])
    }

    /// Spec §7 target: ≤ 50 ms per keystroke over a 3 000-file /
    /// 30 000-symbol index — guarded by counting the query's work, not by a
    /// clock (a time budget flaked on loaded CI runners: one 523 ms sample
    /// against 300 ms). The work is the corpus scan's (one per slot looked
    /// at, plus query × slot units per slot aligned) and one per hit ranked.
    /// It must grow linearly with the index — 4× the files cost at most
    /// 4.4× the work, where a quadratic match costs about 16× — and stay
    /// under a fixed budget per keystroke on the 3 000-file index: the
    /// costliest query ("store.swift") counted 1 782 474 on 2026-11-11, so
    /// 2 500 000 leaves 40 % headroom while a slower match — more cells per
    /// slot, or slots the filters used to skip — goes over it.
    func testQueryWorkScalesLinearlyAndStaysInBudget() {
        let small = WorkbenchCodeIndex()
        small.applyIndexLines(Self.syntheticRepository(files: 750, symbolsPerFile: 10), from: .fullRun)
        let large = WorkbenchCodeIndex()
        large.applyIndexLines(Self.syntheticRepository(files: 3000, symbolsPerFile: 10), from: .fullRun)
        XCTAssertEqual(large.files.count, 3000)
        let queries = [
            "c", "cf", "cfb", "cfbuf", "save", "saveNow", "vm/cfb", "src/mod", "Handler", "hndlr",
            "zz", "x", "parse", "ParseConfig", "pkg/svc/h", "renderView", "rv", "conf", "e", "store.swift"
        ]
        let boosts = CodeRankingBoosts(openTabs: ["Sources/Module7/Feature3/File7.swift"], recent: [], gitModified: [])
        var total = (small: 0, large: 0)
        var worst = (query: "", work: 0)
        for query in queries {
            var smallWork = 0
            _ = small.query(query, scope: .all, boosts: boosts, work: &smallWork)
            var largeWork = 0
            _ = large.query(query, scope: .all, boosts: boosts, work: &largeWork)
            total.small += smallWork
            total.large += largeWork
            if largeWork > worst.work { worst = (query, largeWork) }
        }
        XCTAssertGreaterThan(total.small, 0, "the scan is counted")
        let ratio = Double(total.large) / Double(total.small)
        XCTAssertLessThanOrEqual(ratio, 4.4, "3 000 files cost \(ratio)× the work of 750 files")
        XCTAssertLessThanOrEqual(worst.work, 2_500_000, "\"\(worst.query)\" counted \(worst.work) on 3 000 files")
    }

    private static func syntheticRepository(files: Int, symbolsPerFile: Int) -> [CodeIndexLine] {
        let words = ["Code", "File", "Buffer", "Config", "Parse", "Render", "View", "Store", "Handler", "Save", "Now", "Service"]
        let kinds: [CodeSymbolKind] = [.class, .method, .function, .field, .const, .struct]
        return (0 ..< files).map { n in
            let path = "Sources/Module\(n % 40)/Feature\(n % 7)/\(words[n % words.count])\(words[(n / 12) % words.count])\(n).swift"
            let symbols = (0 ..< symbolsPerFile).map { k in
                let name = words[(n + k) % words.count] + words[(n * 7 + k) % words.count] + "\(k)"
                return CodeSymbol(name: name, kind: kinds[k % kinds.count], path: path, line: k * 10 + 1, col: 5, endLine: k * 10 + 8)
            }
            return .file(CodeIndexFileResult(file: path, lang: "swift", symbols: symbols))
        }
    }
}

/// Set from an observation's `onChange`, which may run off the main actor.
private final class ChangeFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false
    var isSet: Bool { lock.withLock { value } }
    func set() { lock.withLock { value = true } }
}
