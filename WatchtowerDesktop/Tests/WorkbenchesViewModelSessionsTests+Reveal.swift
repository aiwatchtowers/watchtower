import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Open #N from the project console (#2731 §4.2): the session goes on screen,
/// read first when the list does not hold it yet, and nothing is started.
extension WorkbenchesViewModelSessionsTests {
    /// The console's Open #N: a stopped session created after the last read
    /// is read, shown and not started; a gone one is reported gone, with no
    /// other session put in its place.
    func testRevealSessionOnlyReadsFirstAndStartsNothing() async throws {
        let p = try await workbenchWithFolder()
        let vm = makeVM()
        let live = try await liveSession(p, "live")
        await vm.open(live)
        let stopped = try await insertSession(.init(
            projectID: p, kind: .claude, title: "stopped", folderPath: acme,
            claudeSessionID: UUID().uuidString.lowercased()
        ))
        XCTAssertNil(vm.terminalSessions[p]?.first { $0.id == stopped.id }, "created after the last read")
        let launchesBefore = launches.count

        let shown = await vm.revealSessionOnly(projectID: p, sessionID: stopped.id)
        XCTAssertEqual(shown, .shown)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(stopped.id)])
        XCTAssertEqual(launches.count, launchesBefore, "Open #N never resumes a session")

        let gone = try await liveSession(p, "gone")
        try await pool.write { try TerminalSessionQueries.delete($0, id: gone.id) }
        let missing = await vm.revealSessionOnly(projectID: p, sessionID: gone.id)
        XCTAssertEqual(missing, .gone)
        XCTAssertEqual(vm.layout(projectID: p).visiblePanes, [.session(stopped.id)], "nothing in its place")
    }
}
