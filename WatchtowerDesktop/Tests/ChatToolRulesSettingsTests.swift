import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Settings → Profile → Allowed without asking: the model behind the rows.
@MainActor
final class ChatToolRulesSettingsTests: XCTestCase {
    /// A CLI stand-in over a mutable rules table, so a second window's
    /// removal or a card's Allow always can land between two reads.
    private final class TableRunner: CLIRunnerProtocol, @unchecked Sendable {
        var ids: [Int64]
        var failRemove: Error?
        var failList: Error?
        var calls: [[String]] = []
        init(ids: [Int64]) { self.ids = ids }

        func run(args: [String]) async throws -> Data {
            calls.append(args)
            if args[1] == "list" {
                if let failList { throw failList }
                let rows = ids.map { #"{"id":\#($0),"tool":"Bash","pattern":"cmd\#($0)","created_at":"2026-12-03T10:00:00Z"}"# }
                return Data(#"{"ok":true,"rules":[\#(rows.joined(separator: ","))]}"#.utf8)
            }
            if let failRemove { throw failRemove }
            ids.removeAll { String($0) == args[2] }  // already gone is a success, as in the CLI
            return Data()
        }
    }

    private func model(_ runner: TableRunner) -> ChatToolRulesModel {
        ChatToolRulesModel(service: ChatToolRulesService(runner: runner))
    }

    func testLoadListsRules() async {
        let m = model(TableRunner(ids: [1, 2]))
        await m.load()
        XCTAssertEqual(m.rules.map(\.id), [1, 2])
        XCTAssertNil(m.loadError)
    }

    func testRemoveRunsVerbAndRereads() async {
        let runner = TableRunner(ids: [1, 2])
        let m = model(runner)
        await m.load()
        await m.remove(m.rules[0])
        XCTAssertEqual(runner.calls.map { $0.prefix(2).joined(separator: " ") },
                       ["chat-rules list", "chat-rules remove", "chat-rules list"])
        XCTAssertEqual(runner.calls[1].last, "1")
        XCTAssertEqual(m.rules.map(\.id), [2])
    }

    /// CLI fails midway: the error sits on that row, the rule stays listed.
    func testRemoveFailureShowsErrorOnTheRow() async {
        let runner = TableRunner(ids: [1, 2])
        let m = model(runner)
        await m.load()
        runner.failRemove = CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked")
        await m.remove(m.rules[0])
        XCTAssertEqual(m.rules.map(\.id), [1, 2])
        XCTAssertTrue(m.removeErrors[1]?.contains("database is locked") == true)
        XCTAssertNil(m.removeErrors[2])
        // A retry that works clears it.
        runner.failRemove = nil
        await m.remove(m.rules[0])
        XCTAssertNil(m.removeErrors[1])
        XCTAssertEqual(m.rules.map(\.id), [2])
    }

    /// Another window removed the rule first: Remove still succeeds and the
    /// row is gone; a rule another card added shows up on the same re-read.
    func testRuleRemovedElsewhereMeanwhile() async {
        let runner = TableRunner(ids: [1, 2])
        let m = model(runner)
        await m.load()
        runner.ids = [2, 9]
        await m.remove(m.rules[0])
        XCTAssertNil(m.removeErrors[1])
        XCTAssertEqual(m.rules.map(\.id), [2, 9])
    }

    /// CLI missing: the list is replaced by the error; a stale error row is dropped.
    func testMissingCLIShowsLoadError() async {
        let m = ChatToolRulesModel(service: ChatToolRulesService(runner: nil))
        await m.load()
        XCTAssertTrue(m.rules.isEmpty)
        XCTAssertTrue(m.loadError?.contains("not found") == true)
    }

    /// Remove worked but the re-read failed: no stale rows, the load error says why.
    func testListFailureAfterRemoveClearsRows() async {
        let runner = TableRunner(ids: [1])
        let m = model(runner)
        await m.load()
        runner.failList = CLIRunnerError.nonZeroExit(code: 1, stderr: "boom")
        await m.remove(m.rules[0])
        XCTAssertTrue(m.rules.isEmpty)
        XCTAssertTrue(m.loadError?.contains("boom") == true)
    }
}
