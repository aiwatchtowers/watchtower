import XCTest
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class ChatToolRulesServiceTests: XCTestCase {
    private let listing = Data("""
    {"ok":true,"rules":[
     {"id":3,"tool":"Bash","pattern":"git log","created_at":"2026-12-03T10:00:00Z"},
     {"id":4,"tool":"Edit","pattern":"/work/acme","created_at":"2026-12-02T10:00:00Z"},
     {"id":5,"tool":"Read","pattern":"/work/docs","created_at":"2026-12-02T09:00:00Z"},
     {"id":6,"tool":"WebFetch","pattern":"example.com","created_at":"2026-12-01T10:00:00Z"}]}
    """.utf8)

    func testListDecodesTheCLIJSON() async throws {
        let runner = FakeCLIRunner(stdout: listing)
        let rules = try await ChatToolRulesService(runner: runner).list()
        XCTAssertEqual(runner.invocations, [["chat-rules", "list", "--json"]])
        XCTAssertEqual(rules.map(\.kindLabel), ["Command", "Edits", "Reads", "Web"])
        XCTAssertEqual(rules[0].pattern, "git log")
        XCTAssertFalse(rules[0].createdLabel(timeZone: .gmt).isEmpty)
    }

    func testRemoveRunsTheVerbWithTheID() async throws {
        let runner = FakeCLIRunner()
        try await ChatToolRulesService(runner: runner).remove(id: 4)
        XCTAssertEqual(runner.invocations, [["chat-rules", "remove", "4"]])
    }

    /// CLI missing: both verbs throw binaryNotFound.
    func testMissingCLIThrows() async {
        let service = ChatToolRulesService(runner: nil)
        do { _ = try await service.list(); XCTFail("expected a throw") } catch {
            XCTAssertTrue("\(error)".contains("binaryNotFound") || error.localizedDescription.contains("not found"))
        }
        do { try await service.remove(id: 1); XCTFail("expected a throw") } catch {
            XCTAssertTrue(error.localizedDescription.contains("not found"))
        }
    }

    /// A reply that is not the pinned JSON is an error, not an empty list.
    func testGarbledListThrows() async {
        let service = ChatToolRulesService(runner: FakeCLIRunner(stdout: Data("nope".utf8)))
        do { _ = try await service.list(); XCTFail("expected a throw") } catch {}
    }

    func testUnknownToolShowsItsName() {
        let rule = ChatToolRule(id: 1, tool: "Grep", pattern: "x", createdAt: "bad")
        XCTAssertEqual(rule.kindLabel, "Grep")
        XCTAssertEqual(rule.createdLabel(), "")
    }
}
