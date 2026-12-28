import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Answers `workbench folder automations` from a script keyed on the call's
/// argv, recording every call.
private final class AutomationsRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var calls: [[String]] = []
    private var script: @Sendable ([String]) throws -> String

    init(_ script: @escaping @Sendable ([String]) throws -> String) { self.script = script }

    var invocations: [[String]] { lock.withLock { calls } }
    func answer(_ next: @escaping @Sendable ([String]) throws -> String) { lock.withLock { script = next } }

    func run(args: [String]) async throws -> Data {
        let script = lock.withLock { () -> @Sendable ([String]) throws -> String in
            calls.append(args)
            return self.script
        }
        return Data(try script(args).utf8)
    }

    func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
    func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
}

/// Holds the first call matching `hold` until `release` answers it, so a
/// test can order a slow read against a write without waiting on time.
/// Every other call is answered from `script` at once.
private final class GatedRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var calls: [[String]] = []
    private var script: @Sendable ([String]) throws -> String
    private var hold: (@Sendable ([String]) -> Bool)?
    private var held: CheckedContinuation<Data, Error>?
    private let arrived: AsyncStream<Void>
    private let arrival: AsyncStream<Void>.Continuation

    init(_ script: @escaping @Sendable ([String]) throws -> String) {
        self.script = script
        (arrived, arrival) = AsyncStream.makeStream()
    }

    var invocations: [[String]] { lock.withLock { calls } }
    func answer(_ next: @escaping @Sendable ([String]) throws -> String) { lock.withLock { script = next } }
    func hold(_ matching: @escaping @Sendable ([String]) -> Bool) { lock.withLock { hold = matching } }

    /// Returns once the held call has arrived.
    func waitForHeld() async {
        var iterator = arrived.makeAsyncIterator()
        _ = await iterator.next()
    }

    func release(_ json: String) {
        let held = lock.withLock { () -> CheckedContinuation<Data, Error>? in
            defer { self.held = nil }
            return self.held
        }
        held?.resume(returning: Data(json.utf8))
    }

    func run(args: [String]) async throws -> Data {
        let (holds, script) = lock.withLock { () -> (Bool, @Sendable ([String]) throws -> String) in
            calls.append(args)
            let holds = hold?(args) ?? false
            if holds { hold = nil }
            return (holds, self.script)
        }
        guard holds else { return Data(try script(args).utf8) }
        return try await withCheckedThrowingContinuation { continuation in
            lock.withLock { held = continuation }
            arrival.yield()
        }
    }

    func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
    func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
}

/// The push statuses as the center last read them.
@MainActor
private final class FakePushes: FolderPushStatuses {
    var statuses: [String: RecipeGitStatus] = [:]
    var hasRead = true
    var statusReadFailed = false
    private(set) var refreshes = 0
    var whileRefreshing: () -> Void = {}

    func refresh() async {
        refreshes += 1
        whileRefreshing()
    }

    func rows(folderID: Int64, states: [String], mainBranch: String = "main") throws {
        for (index, state) in states.enumerated() {
            let path = "/tmp/acme-docs/.watchtower/automations/r\(index).md"
            let json = #"{"path":"\#(path)","workbench_id":7,"folder_id":\#(folderID),"state":"\#(state)","main_branch":"\#(mainBranch)"}"#
            statuses[path] = try JSONDecoder().decode(RecipeGitStatus.self, from: Data(json.utf8))
        }
    }
}

/// The Agent Settings screen's Automations section (#2596, spec §5): one
/// row per bench folder from the CLI's pinned JSON, its writes, and what
/// each state reads as.
@MainActor
final class FolderAutomationsViewModelTests: XCTestCase {
    private static let bench = BenchFolders(folders: [
        WorkbenchFolder(id: 2, workbenchID: 7, folderPath: "/tmp/acme-docs", position: 0, name: "acme-docs"),
        WorkbenchFolder(id: 1, workbenchID: 7, folderPath: "/tmp/acme-app", position: 1, name: "acme-app"),
        WorkbenchFolder(id: 3, workbenchID: 7, folderPath: "/tmp/notes", position: 2, name: "notes"),
        WorkbenchFolder(id: 4, workbenchID: 7, folderPath: "/tmp/old", position: 3, removedAt: "2026-11-01", name: "old")
    ], homeID: 1)

    /// `bench` with acme-docs moved (`workbench folder locate`: same id).
    private static let moved = BenchFolders(folders: bench.folders.map {
        $0.id == 2 ? WorkbenchFolder(id: 2, workbenchID: 7, folderPath: "/tmp/acme-docs-2", position: 0, name: "acme-docs") : $0
    }, homeID: 1)

    nonisolated private static func json(
        _ id: Int64,
        _ state: String,
        ignoredBy: String? = nil,
        tracked: [String] = [],
        staged: [String] = [],
        untracked: [String] = [],
        warning: String? = nil,
        candidates: [String] = [],
        queued: [String] = []
    ) -> String {
        func list(_ items: [String]) -> String { "[" + items.map { "\"\($0)\"" }.joined(separator: ",") + "]" }
        var fields = [#""folder_id":\#(id)"#, #""state":"\#(state)""#,
                      #""tracked":\#(list(tracked))"#, #""staged_removal":\#(list(staged))"#, #""untracked":\#(list(untracked))"#]
        if let ignoredBy { fields.append(#""ignored_by":"\#(ignoredBy)""#) }
        if let warning { fields.append(#""warning":"\#(warning)""#) }
        let asked = candidates.map { #"{"path":"\#(candidatePath($0))","name":"\#($0)"}"# }.joined(separator: ",")
        fields += [#""push_candidates":[\#(asked)]"#, #""queued":\#(list(queued))"#]
        return "{" + fields.joined(separator: ",") + "}"
    }

    nonisolated private static func candidatePath(_ name: String) -> String {
        "/tmp/acme-app/.watchtower/automations/\(name).md"
    }

    /// acme-app Only on This Mac with recipes to push; its `--set git`
    /// answers In Git with what was pushed queued.
    nonisolated private static func withCandidates(_ names: [String]) -> @Sendable ([String]) -> String {
        { args in
            guard folderID(args) == 1 else { return standard(args) }
            guard args.contains("--set") else { return json(1, "local", candidates: names) }
            return json(1, "git", queued: names.map(candidatePath))
        }
    }

    private func writes(_ calls: [[String]]) -> [[String]] { calls.filter { $0.contains("--set") } }

    nonisolated private static func folderID(_ args: [String]) -> Int64 {
        args.firstIndex(of: "--folder").flatMap { Int64(args[$0 + 1]) } ?? 0
    }

    nonisolated private static let recipes = [".watchtower/automations/deploy.md", ".watchtower/automations/triage.md"]

    /// acme-app local with two tracked, acme-docs git, notes not git.
    nonisolated private static func standard(_ args: [String]) -> String {
        switch folderID(args) {
        case 1: return json(1, "local", tracked: recipes)
        case 2: return json(2, "git")
        default: return json(3, "not_git")
        }
    }

    private func loaded(_ runner: AutomationsRunner) async -> FolderAutomationsViewModel {
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        return model
    }

    func testLoadFillsOneRowPerLiveFolderMainFirst() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        XCTAssertEqual(model.folderRows.map(\.name), ["acme-app", "acme-docs", "notes"], "the main folder first, removed ones out")
        XCTAssertEqual(model.rows.count, 3)
        XCTAssertEqual(try model.rows[1]?.get().state, .local)
        XCTAssertEqual(Set(runner.invocations), Set([1, 2, 3].map {
            ["workbench", "folder", "automations", "--workbench", "7", "--folder", String($0), "--json"]
        }))
    }

    func testSetCallsTheVerbThenReReads() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        runner.answer { args in Self.folderID(args) == 2 ? Self.json(2, "local") : Self.standard(args) }
        let before = runner.invocations.count
        await model.set(.local, folderID: 2)
        let calls = Array(runner.invocations.dropFirst(before))
        XCTAssertEqual(calls.first,
                       ["workbench", "folder", "automations", "--workbench", "7", "--folder", "2", "--set", "local", "--json"])
        XCTAssertEqual(Set(calls.dropFirst()), Set([1, 2, 3].map {
            ["workbench", "folder", "automations", "--workbench", "7", "--folder", String($0), "--json"]
        }), "every live folder is read again: checkouts of one repository share the exclude file")
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local)
        XCTAssertEqual(model.row(folderID: 2)?.captions.first, "Recipes stay on this Mac: git ignores .watchtower/automations/.")
    }

    func testAFailedFolderLeavesTheOthers() async throws {
        let runner = AutomationsRunner { args in
            if Self.folderID(args) == 2 { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "permission denied") }
            return Self.standard(args)
        }
        let model = await loaded(runner)
        XCTAssertEqual(model.row(folderID: 1)?.selection, .local)
        XCTAssertEqual(model.row(folderID: 3)?.captions, ["Not a git repository"])
        let failed = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertTrue(failed.error?.contains("permission denied") ?? false)
        XCTAssertFalse(failed.showsPicker)
    }

    func testCaptionsPerState() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        let main = try XCTUnwrap(model.row(folderID: 1))
        XCTAssertEqual(main.captions, [
            "New automations are saved here.",
            "Recipes stay on this Mac: git ignores .watchtower/automations/.",
            "Applies to every checkout of this repository on this Mac, session worktrees included."
        ])
        XCTAssertEqual(main.stillInGit, Self.recipes)
        XCTAssertTrue(main.offersRemove)
        XCTAssertTrue(main.pickerEnabled)

        let docs = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertEqual(docs.captions, [
            "Recipes are committed and pushed to main automatically.",
            "Applies to every checkout of this repository on this Mac, session worktrees included."
        ])
        XCTAssertEqual(docs.warnings, [], "In Git with nothing untracked warns of nothing")
        XCTAssertEqual(docs.selection, .git)
        XCTAssertFalse(docs.offersRemove)

        let notes = try XCTUnwrap(model.row(folderID: 3))
        XCTAssertEqual(notes.captions, ["Not a git repository"])
        XCTAssertFalse(notes.showsPicker)
    }

    /// Also on a fresh load: the app relaunched after the owner committed
    /// the removal and switched back to In Git (spec §4, last row).
    func testInGitWithUntrackedRecipesWarns() async throws {
        let runner = AutomationsRunner { args in Self.json(Self.folderID(args), "git", untracked: Self.recipes) }
        let model = await loaded(runner)
        XCTAssertEqual(model.row(folderID: 2)?.warnings, ["Recipes will show up in git status"])

        // A refused one stays in git status, and so does one of two queued.
        let pushes = FakePushes()
        try pushes.rows(folderID: 2, states: ["refused_hook"])
        model.pushes = pushes
        XCTAssertEqual(model.row(folderID: 2)?.warnings, ["Recipes will show up in git status"])
    }

    func testInGitWithQueuedRecipesDoesNotWarn() async throws {
        let untracked = [".watchtower/automations/r0.md", ".watchtower/automations/r1.md"]
        let runner = AutomationsRunner { args in Self.json(Self.folderID(args), "git", untracked: untracked) }
        let model = await loaded(runner)
        let pushes = FakePushes()
        try pushes.rows(folderID: 2, states: ["pending", "waiting_network"])
        model.pushes = pushes
        XCTAssertEqual(model.row(folderID: 2)?.warnings, [])

        let answering = AutomationsRunner { args in
            Self.json(Self.folderID(args), "git", untracked: untracked,
                      queued: untracked.map { "/tmp/acme-docs/" + $0 })
        }
        let queued = await loaded(answering)
        XCTAssertEqual(queued.row(folderID: 2)?.warnings, [], "the answer's own `queued`")
    }

    func testTheCLIWarningShowsAndThePickerStaysEnabled() async throws {
        let runner = AutomationsRunner { args in
            Self.folderID(args) == 2 ? Self.json(2, "git", warning: "git not found; tracked files unknown") : Self.standard(args)
        }
        let model = await loaded(runner)
        let row = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertEqual(row.warnings, ["git not found; tracked files unknown"])
        XCTAssertTrue(row.pickerEnabled)
    }

    func testIgnoredElsewhereNamesTheRuleAndDisablesThePicker() async throws {
        let runner = AutomationsRunner { args in
            Self.folderID(args) == 2 ? Self.json(2, "ignored_elsewhere", ignoredBy: ".gitignore:12:.watchtower/", tracked: Self.recipes)
                : Self.standard(args)
        }
        let model = await loaded(runner)
        let row = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertEqual(row.captions.first, "Git already ignores it: .gitignore:12 .watchtower/")
        XCTAssertEqual(row.selection, .local)
        XCTAssertTrue(row.showsPicker)
        XCTAssertFalse(row.pickerEnabled)
        XCTAssertTrue(row.offersRemove, "tracked recipes under another rule can still leave git")
    }

    func testOverriddenNamesTheNegation() async throws {
        let runner = AutomationsRunner { args in
            Self.folderID(args) == 2 ? Self.json(2, "overridden", ignoredBy: ".gitignore:3:!.watchtower/automations/", tracked: Self.recipes)
                : Self.standard(args)
        }
        let model = await loaded(runner)
        let row = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertEqual(row.captions.first,
                       "Not ignored: .gitignore:3 !.watchtower/automations/ wins over Watchtower's line. Recipes still go to git.")
        XCTAssertTrue(row.pickerEnabled)
        XCTAssertFalse(row.offersRemove, "--untrack is refused while a negation wins")
    }

    func testAnUnknownStateAsksForAnUpdate() async throws {
        let runner = AutomationsRunner { args in
            Self.folderID(args) == 2 ? Self.json(2, "something_new") : Self.standard(args)
        }
        let model = await loaded(runner)
        let row = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertEqual(row.captions, ["Unknown state — update Watchtower"])
        XCTAssertFalse(row.pickerEnabled)
        XCTAssertNil(row.selection)
    }

    func testAFailedUntrackKeepsTheListAndTheButton() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        runner.answer { args in
            if args.contains("--untrack") { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "index.lock exists") }
            return Self.standard(args)
        }
        await model.untrack(folderID: 1)
        let row = try XCTUnwrap(model.row(folderID: 1))
        XCTAssertTrue(row.error?.contains("index.lock exists") ?? false, "the row carries the failure")
        XCTAssertEqual(row.stillInGit, Self.recipes)
        XCTAssertTrue(row.offersRemove)
        XCTAssertNil(model.row(folderID: 2)?.error)
    }

    func testAnUntrackStagesAndSaysSo() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        runner.answer { args in Self.folderID(args) == 1 ? Self.json(1, "local", staged: Self.recipes) : Self.standard(args) }
        let before = runner.invocations.count
        await model.untrack(folderID: 1)
        let calls = Array(runner.invocations.dropFirst(before))
        XCTAssertEqual(calls.first, ["workbench", "folder", "automations", "--workbench", "7", "--folder", "1", "--untrack", "--json"])
        XCTAssertEqual(calls.count, 4, "the untrack, then a read of each live folder")
        let row = try XCTUnwrap(model.row(folderID: 1))
        XCTAssertTrue(row.captions.contains("Removal staged. Commit it yourself to finish."))
        XCTAssertFalse(row.offersRemove)
        XCTAssertNil(row.error)
    }

    func testARefusedSetIsThatRowsErrorOnly() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        let before2 = model.row(folderID: 2)
        let before3 = model.row(folderID: 3)
        runner.answer { args in
            args.contains("--set")
                ? #"{"ok":false,"error_code":"ignored_elsewhere","error":"ignored_elsewhere: .gitignore already ignores it"}"#
                : Self.standard(args)
        }
        await model.set(.git, folderID: 1)
        let row = try XCTUnwrap(model.row(folderID: 1))
        XCTAssertEqual(row.error, ".gitignore already ignores it")
        XCTAssertEqual(row.selection, .local, "the state stays what it was")
        XCTAssertEqual(model.row(folderID: 2), before2)
        XCTAssertEqual(model.row(folderID: 3), before3)
    }

    /// A later good read of the folder (after the write is done) drops the
    /// stale refusal.
    func testAGoodReadAfterTheWriteClearsItsRefusal() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        runner.answer { args in
            args.contains("--set")
                ? #"{"ok":false,"error_code":"ignored_elsewhere","error":"ignored_elsewhere: .gitignore already ignores it"}"#
                : Self.standard(args)
        }
        await model.set(.git, folderID: 1)
        XCTAssertEqual(model.row(folderID: 1)?.error, ".gitignore already ignores it", "the write's own refresh keeps it")
        await model.load(workbenchID: 7, folders: Self.bench)
        XCTAssertNil(model.row(folderID: 1)?.error)
        XCTAssertNil(model.writeErrors[1])
    }

    /// A row with no answer yet reads as loading; an answer or an error ends it.
    func testARowWithoutAnAnswerIsLoading() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        runner.hold { Self.folderID($0) == 2 }
        let load = Task { await model.load(workbenchID: 7, folders: Self.bench) }
        await runner.waitForHeld()
        XCTAssertEqual(model.row(folderID: 2)?.isLoading, true)
        XCTAssertEqual(model.row(folderID: 2)?.captions, [])
        runner.release(Self.json(2, "git"))
        await load.value
        XCTAssertEqual(model.folderRows.map(\.isLoading), [false, false, false])

        let failing = AutomationsRunner { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "git is busy") }
        let failed = await loaded(failing)
        XCTAssertEqual(failed.row(folderID: 2)?.isLoading, false, "an error is an answer")
    }

    /// Two checkouts of one repository: a write on one changes what the
    /// other reads.
    func testAWriteRereadsTheOtherFolders() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        XCTAssertEqual(model.row(folderID: 2)?.selection, .git)
        runner.answer { args in
            switch Self.folderID(args) {
            case 1: return Self.json(1, "local", tracked: Self.recipes)
            case 2: return Self.json(2, "local")
            default: return Self.standard(args)
            }
        }
        await model.set(.local, folderID: 1)
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local, "the shared exclude file shows on the other row")
    }

    /// A refresh started before a write's own refresh never publishes over it.
    func testARefreshFromBeforeAWriteNeverPublishesOverIt() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        runner.hold { args in Self.folderID(args) == 2 && !args.contains("--set") }
        let slow = Task { await model.load(workbenchID: 7, folders: Self.bench) }
        await runner.waitForHeld()
        runner.answer { args in Self.folderID(args) == 2 ? Self.json(2, "local") : Self.standard(args) }
        await model.set(.local, folderID: 2)
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local)
        runner.release(Self.json(2, "git"))
        await slow.value
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local, "the older refresh's answer is dropped")
    }

    /// A folder moved while a refresh reads its old path: the new bench's
    /// refresh supersedes it, and only the new answer lands.
    func testAMoveSupersedesTheRefreshInFlight() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        runner.hold { Self.folderID($0) == 2 }
        let old = Task { await model.load(workbenchID: 7, folders: Self.bench) }
        await runner.waitForHeld()
        runner.answer { args in Self.folderID(args) == 2 ? Self.json(2, "local") : Self.standard(args) }
        await model.load(workbenchID: 7, folders: Self.moved)
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local, "the moved folder is read again at its new path")
        runner.release(Self.json(2, "git"))
        await old.value
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local, "the old path's answer is dropped")
    }

    func testDuringAWriteEveryRowsControlsAreOff() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        runner.hold { $0.contains("--set") }
        let write = Task { await model.set(.local, folderID: 2) }
        await runner.waitForHeld()
        XCTAssertEqual(model.writing, 2)
        for row in model.folderRows {
            XCTAssertFalse(row.pickerEnabled, "\(row.name)'s picker is off while a write runs")
            XCTAssertFalse(row.removeEnabled, "\(row.name)'s Remove from Git… is off while a write runs")
        }
        await model.untrack(folderID: 1)
        XCTAssertFalse(runner.invocations.contains { $0.contains("--untrack") }, "a second write waits for none: it does not start")
        runner.answer { args in Self.folderID(args) == 2 ? Self.json(2, "local") : Self.standard(args) }
        runner.release(Self.json(2, "local"))
        await write.value
        XCTAssertNil(model.writing)
        let main = try XCTUnwrap(model.row(folderID: 1))
        XCTAssertTrue(main.pickerEnabled)
        XCTAssertTrue(main.removeEnabled)
    }

    /// `workbench folder locate` keeps the id and changes the path: the old
    /// answer is cleared until the new folder's read arrives.
    func testAMovedFolderClearsItsRowUntilTheNewRead() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        XCTAssertEqual(model.row(folderID: 2)?.selection, .git)
        runner.hold { Self.folderID($0) == 2 }
        let reload = Task { await model.load(workbenchID: 7, folders: Self.moved) }
        await runner.waitForHeld()
        let pending = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertNil(pending.selection)
        XCTAssertFalse(pending.showsPicker)
        XCTAssertEqual(pending.captions, [])
        XCTAssertNotNil(model.row(folderID: 1)?.selection, "unmoved rows keep their answer")
        runner.release(Self.json(2, "local"))
        await reload.value
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local)
    }

    func testTheCLIWarningShowsForEveryState() async throws {
        let runner = AutomationsRunner { args in
            switch Self.folderID(args) {
            case 2: return Self.json(2, "something_new", warning: "w2")
            case 3: return Self.json(3, "not_git", warning: "w3")
            default: return Self.standard(args)
            }
        }
        let model = await loaded(runner)
        XCTAssertEqual(model.row(folderID: 2)?.warnings, ["w2"], "an unknown state")
        XCTAssertEqual(model.row(folderID: 3)?.warnings, ["w3"], "not a git repository")
    }

    func testControlsStayOffUntilTheWritesRefreshIsDone() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        runner.answer { args in Self.folderID(args) == 2 ? Self.json(2, "local") : Self.standard(args) }
        runner.hold { args in Self.folderID(args) == 2 && !args.contains("--set") }
        let write = Task { await model.set(.local, folderID: 2) }
        await runner.waitForHeld()
        XCTAssertTrue(runner.invocations.contains { $0.contains("--set") }, "the write itself is done")
        for row in model.folderRows {
            XCTAssertFalse(row.pickerEnabled, "\(row.name)'s picker stays off until the refresh is done")
            XCTAssertFalse(row.removeEnabled)
        }
        runner.release(Self.json(2, "local"))
        await write.value
        XCTAssertNil(model.writing)
        XCTAssertEqual(model.row(folderID: 2)?.selection, .local)
        XCTAssertTrue(model.row(folderID: 2)?.pickerEnabled ?? false)
    }

    func testFailedReadsAfterAFailedWriteKeepEveryRowsState() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        let before = model.folderRows.map(\.selection)
        // Reads work until the write; the one before it asks what would be pushed.
        runner.answer { [weak runner] args in
            if args.contains("--set") { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "exclude is read-only") }
            guard runner?.invocations.contains(where: { $0.contains("--set") }) == true else { return Self.standard(args) }
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "git is busy")
        }
        await model.set(.git, folderID: 1)
        XCTAssertEqual(model.folderRows.map(\.selection), before, "every row keeps its last good state")
        let main = try XCTUnwrap(model.row(folderID: 1))
        XCTAssertTrue(main.error?.contains("exclude is read-only") ?? false, "the attempted row shows the write error")
        XCTAssertTrue(main.pickerEnabled)
        XCTAssertTrue(main.offersRemove)
        let docs = try XCTUnwrap(model.row(folderID: 2))
        XCTAssertTrue(docs.error?.contains("git is busy") ?? false, "a failed read is the row's inline error")
        XCTAssertTrue(docs.pickerEnabled)
        XCTAssertEqual(try model.rows[2]?.get().state, .git)

        runner.answer(Self.standard)
        await model.load(workbenchID: 7, folders: Self.bench)
        XCTAssertNil(model.row(folderID: 2)?.error, "a good read clears it")
    }

    func testTheWritesOwnAnswerShowsWhenItsRefreshFails() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        XCTAssertEqual(model.row(folderID: 1)?.selection, .local)
        runner.answer { [weak runner] args in
            if args.contains("--set") { return Self.json(1, "git") }
            guard runner?.invocations.contains(where: { $0.contains("--set") }) == true else { return Self.standard(args) }
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "git is busy")
        }
        await model.set(.git, folderID: 1)
        let main = try XCTUnwrap(model.row(folderID: 1))
        XCTAssertEqual(main.selection, .git, "the write's answer is the folder's state")
        XCTAssertTrue(main.error?.contains("git is busy") ?? false)
    }

    /// A load during a write's refresh waits for the write: the write reads
    /// once more, and the lock holds until that read lands.
    func testALoadDuringAWriteIsReadBeforeTheLockLetsGo() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        runner.answer { args in Self.folderID(args) == 2 ? Self.json(2, "local") : Self.standard(args) }
        runner.hold { args in Self.folderID(args) == 2 && !args.contains("--set") }
        let write = Task { await model.set(.local, folderID: 2) }
        await runner.waitForHeld()
        // Folder 2's read is held, so its count is settled; the others may
        // still be landing from the write's refresh.
        func folder2Reads() -> Int { runner.invocations.filter { Self.folderID($0) == 2 && !$0.contains("--set") }.count }
        let before = folder2Reads()
        await model.load(workbenchID: 7, folders: Self.moved)
        XCTAssertEqual(folder2Reads(), before, "the load starts no refresh of its own")
        runner.answer { args in Self.folderID(args) == 2 ? Self.json(2, "local", warning: "follow-up") : Self.standard(args) }
        runner.hold { args in Self.folderID(args) == 2 && !args.contains("--set") }
        runner.release(Self.json(2, "local"))
        await runner.waitForHeld()
        XCTAssertNotNil(model.writing, "the lock holds through the follow-up refresh")
        XCTAssertFalse(model.folderRows.contains { $0.pickerEnabled })
        runner.release(Self.json(2, "local", warning: "follow-up"))
        await write.value
        XCTAssertNil(model.writing)
        XCTAssertEqual(model.row(folderID: 2)?.warnings, ["follow-up"], "the follow-up's answer is what shows")
        XCTAssertTrue(model.row(folderID: 2)?.pickerEnabled ?? false)
    }

    // MARK: - The push question (spec D10)

    func testChoosingInGitAsksWithNames() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage", "Weekly report"]))
        let model = await loaded(runner)
        await model.set(.git, folderID: 1)
        let question = try XCTUnwrap(model.pendingPushQuestion)
        XCTAssertEqual(question.folderID, 1)
        XCTAssertEqual(question.names, ["Triage", "Weekly report"])
        XCTAssertEqual(question.paths, ["Triage", "Weekly report"].map(Self.candidatePath))
        XCTAssertEqual(question.title, "Push 2 recipes to main?")
        XCTAssertEqual(question.message, "acme-app already has recipes that are not in git: Triage, Weekly report. "
                       + "Watchtower will commit them and push them to main.")
        XCTAssertEqual(writes(runner.invocations), [], "nothing is written before the answer")
        XCTAssertEqual(model.row(folderID: 1)?.selection, .local)
        XCTAssertNil(model.writing)
    }

    func testAQuestionAboutOneRecipe() async throws {
        let model = await loaded(AutomationsRunner(Self.withCandidates(["Triage"])))
        await model.set(.git, folderID: 1)
        XCTAssertEqual(model.pendingPushQuestion?.title, "Push 1 recipe to main?")
        XCTAssertEqual(model.pendingPushQuestion?.message, "acme-app already has a recipe that is not in git: Triage. "
                       + "Watchtower will commit it and push it to main.")
    }

    func testCancelLeavesTheSetting() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage", "Weekly report"]))
        let model = await loaded(runner)
        await model.set(.git, folderID: 1)
        XCTAssertNotNil(model.pendingPushQuestion)
        model.cancelPush()
        XCTAssertNil(model.pendingPushQuestion)
        await model.confirmPush()
        XCTAssertEqual(writes(runner.invocations), [])
        XCTAssertEqual(model.row(folderID: 1)?.selection, .local)
        XCTAssertTrue(model.row(folderID: 1)?.pickerEnabled ?? false)
    }

    func testConfirmPassesExactlyTheNamedPaths() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage", "Weekly report"]))
        let model = await loaded(runner)
        await model.set(.git, folderID: 1)
        // A third one appears while the question is open.
        runner.answer(Self.withCandidates(["Triage", "Weekly report", "Digest"]))
        await model.confirmPush()
        XCTAssertEqual(writes(runner.invocations), [[
            "workbench", "folder", "automations", "--workbench", "7", "--folder", "1", "--set", "git",
            "--push", Self.candidatePath("Triage"), "--push", Self.candidatePath("Weekly report"), "--json"
        ]])
        XCTAssertNil(model.pendingPushQuestion)
        XCTAssertNil(model.writing)
    }

    func testWithoutCandidatesSwitchesAtOnce() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        let before = runner.invocations.count
        await model.set(.git, folderID: 1)
        XCTAssertNil(model.pendingPushQuestion)
        XCTAssertEqual(Array(runner.invocations.dropFirst(before).prefix(2)), [
            ["workbench", "folder", "automations", "--workbench", "7", "--folder", "1", "--json"],
            ["workbench", "folder", "automations", "--workbench", "7", "--folder", "1", "--set", "git", "--json"]
        ], "a fresh read, then the switch")
    }

    func testAFailedReadBeforeTheQuestionWritesNothing() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        runner.answer { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "git is busy") }
        await model.set(.git, folderID: 1)
        XCTAssertEqual(writes(runner.invocations), [])
        XCTAssertNil(model.pendingPushQuestion)
        XCTAssertTrue(model.row(folderID: 1)?.error?.contains("git is busy") ?? false)
        XCTAssertEqual(model.row(folderID: 1)?.selection, .local)
        XCTAssertNil(model.writing)
    }

    /// Without git nobody can say what would be pushed.
    func testAReadThatCannotSayWhatWouldBePushedWritesNothing() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        runner.answer { args in Self.json(Self.folderID(args), "local", warning: "git is not available") }
        await model.set(.git, folderID: 1)
        XCTAssertEqual(writes(runner.invocations), [])
        XCTAssertEqual(model.row(folderID: 1)?.error, "git is not available")
    }

    func testAFailedPushAndSwitchShowsGosSetting() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage"]))
        let model = await loaded(runner)
        await model.set(.git, folderID: 1)
        // The exclude line went, the queue failed: a read says In Git.
        runner.answer { args in
            if args.contains("--set") { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "queueing the recipes failed") }
            return Self.folderID(args) == 1 ? Self.json(1, "git") : Self.standard(args)
        }
        await model.confirmPush()
        XCTAssertEqual(model.row(folderID: 1)?.selection, .git)
        XCTAssertTrue(model.row(folderID: 1)?.error?.contains("queueing the recipes failed") ?? false)
        XCTAssertNil(model.writing)
    }

    func testTheScreenClosingWithTheQuestionOpenWritesNothing() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage"]))
        var model: FolderAutomationsViewModel? = await loaded(runner)
        await model?.set(.git, folderID: 1)
        XCTAssertNotNil(model?.pendingPushQuestion)
        model = nil
        XCTAssertEqual(writes(runner.invocations), [])
    }

    func testWhileTheQuestionIsOpenNothingElseRuns() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage"]))
        let model = await loaded(runner)
        await model.set(.git, folderID: 1)
        let asked = runner.invocations.count
        await model.set(.local, folderID: 2)
        await model.set(.git, folderID: 1)
        await model.untrack(folderID: 1)
        XCTAssertEqual(runner.invocations.count, asked)
        XCTAssertFalse(model.folderRows.contains { $0.pickerEnabled || $0.removeEnabled })
    }

    func testAMovedOrRemovedFolderDropsTheQuestion() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage"]))
        let model = await loaded(runner)
        await model.set(.git, folderID: 1)
        let question = try XCTUnwrap(model.pendingPushQuestion)
        await model.load(workbenchID: 7, folders: Self.bench)
        XCTAssertNotNil(model.pendingPushQuestion, "the same folders keep it")
        let without = BenchFolders(folders: Self.bench.folders.filter { $0.id != 1 }, homeID: 2)
        await model.load(workbenchID: 7, folders: without)
        XCTAssertNil(model.pendingPushQuestion)
        XCTAssertEqual(question.folderID, 1)
        await model.confirmPush()
        XCTAssertEqual(writes(runner.invocations), [], "a press on the dropped question writes nothing")
    }

    func testAFolderThatMovesDuringTheReadIsNotAskedAbout() async throws {
        let runner = GatedRunner(Self.standard)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: runner))
        await model.load(workbenchID: 7, folders: Self.bench)
        runner.hold { Self.folderID($0) == 2 }
        let choose = Task { await model.set(.git, folderID: 2) }
        await runner.waitForHeld()
        await model.load(workbenchID: 7, folders: Self.moved)
        runner.release(Self.json(2, "local", candidates: ["Triage"]))
        await choose.value
        XCTAssertNil(model.pendingPushQuestion)
        XCTAssertNil(model.writing)
        XCTAssertEqual(writes(runner.invocations), [])
    }

    // MARK: - What waits for the network

    private func inGit(_ states: [String]) async throws -> (FolderAutomationsViewModel, FakePushes) {
        let model = await loaded(AutomationsRunner(Self.standard))
        let pushes = FakePushes()
        try pushes.rows(folderID: 2, states: states)
        model.pushes = pushes
        return (model, pushes)
    }

    func testOneRecipeWaitsForTheNetwork() async throws {
        let (model, pushes) = try await inGit(["waiting_network", "pending", "pushed"])
        let waiting = "1 recipe is waiting for the network. Watchtower will push it by itself."
        XCTAssertEqual(model.row(folderID: 2)?.captions.last, waiting)
        XCTAssertFalse(model.row(folderID: 1)?.captions.contains(waiting) ?? true, "this folder's only")
        pushes.statusReadFailed = true
        XCTAssertFalse(model.row(folderID: 2)?.captions.contains(waiting) ?? true, "a failed read says nothing")
        pushes.statusReadFailed = false
        pushes.hasRead = false
        XCTAssertFalse(model.row(folderID: 2)?.captions.contains(waiting) ?? true)
    }

    func testSeveralRecipesWait() async throws {
        let (model, _) = try await inGit(["waiting_network", "waiting_network"])
        XCTAssertEqual(model.row(folderID: 2)?.captions.last,
                       "2 recipes are waiting for the network. Watchtower will push them by itself.")
    }

    func testTheBranchNameIsTheStatuses() async throws {
        let model = await loaded(AutomationsRunner(Self.standard))
        let pushes = FakePushes()
        try pushes.rows(folderID: 2, states: ["pushed"], mainBranch: "master")
        model.pushes = pushes
        XCTAssertTrue(model.row(folderID: 2)?.captions.contains("Recipes are committed and pushed to master automatically.") ?? false)
    }

    func testTheStatusesAreAskedForAfterAWrite() async throws {
        let model = await loaded(AutomationsRunner(Self.standard))
        let pushes = FakePushes()
        model.pushes = pushes
        await model.set(.local, folderID: 2)
        XCTAssertEqual(pushes.refreshes, 1)
        await model.set(.git, folderID: 1)
        XCTAssertEqual(pushes.refreshes, 2)
    }

    /// The reads after the write answer no `queued`, and the statuses do not
    /// know the recipe until the center has read them.
    func testWhatAWriteQueuedDoesNotWarnUntilTheStatusesAreRead() async throws {
        let untracked = [".watchtower/automations/Triage.md"]
        let runner = AutomationsRunner { args in
            guard Self.folderID(args) == 1 else { return Self.standard(args) }
            if args.contains("--set") {
                return Self.json(1, "git", untracked: untracked, queued: [Self.candidatePath("Triage")])
            }
            return Self.json(1, "git", untracked: untracked, candidates: ["Triage"])
        }
        let model = await loaded(runner)
        let pushes = FakePushes()
        model.pushes = pushes
        await model.set(.git, folderID: 1)
        var during: [String]?
        pushes.whileRefreshing = { during = model.row(folderID: 1)?.warnings }
        await model.confirmPush()
        XCTAssertEqual(during, [])
        XCTAssertEqual(model.row(folderID: 1)?.warnings, ["Recipes will show up in git status"],
                       "once read, the statuses decide")
    }

    func testTheSheetsButtons() async throws {
        let runner = AutomationsRunner(Self.withCandidates(["Triage", "Weekly report"]))
        let model = await loaded(runner)
        await model.set(.git, folderID: 1)
        let question = try XCTUnwrap(model.pendingPushQuestion)
        var answers: [Bool] = []
        let sheet = try PushRecipesSheet(question: question, cancel: { answers.append(false) },
                                         push: { answers.append(true) }).inspect()
        XCTAssertNoThrow(try sheet.find(text: question.title))
        XCTAssertNoThrow(try sheet.find(text: question.message))
        try sheet.find(button: "Cancel").tap()
        try sheet.find(button: "Push and Switch").tap()
        XCTAssertEqual(answers, [false, true])
    }

    func testPlaceholder() async throws {
        let runner = AutomationsRunner(Self.standard)
        let model = await loaded(runner)
        typealias Placeholder = FolderAutomationsPlaceholder
        XCTAssertEqual(Placeholder.of(folders: nil, foldersError: nil, rows: []), .loading, "the bench is still being read")
        XCTAssertEqual(Placeholder.of(folders: nil, foldersError: "disk I/O error", rows: []), .failed("disk I/O error"))
        XCTAssertEqual(Placeholder.of(folders: BenchFolders(), foldersError: nil, rows: []), .empty)
        let gone = BenchFolders(folders: Self.bench.folders.filter { $0.isRemoved }, homeID: nil)
        XCTAssertEqual(Placeholder.of(folders: gone, foldersError: nil, rows: []), .empty, "only removed folders is empty")
        XCTAssertEqual(Placeholder.emptyText, "No folders on this bench.")
        XCTAssertEqual(Placeholder.of(folders: Self.bench, foldersError: nil, rows: []), .loading, "states not read yet")
        XCTAssertNil(Placeholder.of(folders: Self.bench, foldersError: nil, rows: model.folderRows))
    }

    func testIgnoredByRendering() {
        XCTAssertEqual(FolderAutomationsRow.rule(".gitignore:12:.watchtower/"), ".gitignore:12 .watchtower/")
        XCTAssertEqual(FolderAutomationsRow.rule("~/.config/git/ignore:4:.watchtower"), "~/.config/git/ignore:4 .watchtower")
        XCTAssertEqual(FolderAutomationsRow.rule("odd"), "odd", "a shape this build does not know stays as sent")
    }

    func testNoCLIIsEveryRowsError() async throws {
        let model = FolderAutomationsViewModel(cli: nil)
        await model.load(workbenchID: 7, folders: Self.bench)
        XCTAssertEqual(model.folderRows.map(\.error), Array(repeating: WorkbenchesViewModel.cliMissingMessage, count: 3))
    }
}
