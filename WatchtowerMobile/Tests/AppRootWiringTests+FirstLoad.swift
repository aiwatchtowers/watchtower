import GRDB
import os
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

extension AppRootWiringTests {
    /// The first load is pending before the session goes on with its device (#3549).
    func testLinkedWritesTheMarkBeforeTheDevice() async throws {
        let root = try makeRoot(links: [linkRecord()])
        _ = try await root.prepare(route: .cloudKit(.private), hubID: TestHub.home, fresh: false)
        let home = try session(root, TestHub.home)
        let atTheDevice = OSAllocatedUnfairLock<String?>(initialState: nil)
        let store = home.store
        withObservationTracking {
            _ = home.linkedDevice
        } onChange: {
            let link = try? store.firstLoadMark()?.link
            atTheDevice.withLock { $0 = link }
        }

        try await root.linked(linkRecord(TestHub.home, macName: "Home Mac"), device: device)

        XCTAssertEqual(atTheDevice.withLock { $0 }, "nonce-\(TestHub.home)")
        XCTAssertEqual(home.firstLoad?.phase, .loading)
    }

    /// A mark that cannot be written costs the first-load screen, never the link.
    func testAFailedMarkDoesNotStopTheLink() async throws {
        let root = try makeRoot(links: [linkRecord()])
        _ = try await root.prepare(route: .cloudKit(.private), hubID: TestHub.home, fresh: false)
        let home = try session(root, TestHub.home)
        let writer = try XCTUnwrap(home.store.reader as? any DatabaseWriter)
        try await writer.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_mark BEFORE INSERT ON replica_meta
                WHEN NEW.key = 'first_load_mark' BEGIN SELECT RAISE(ABORT, 'no space left'); END
                """)
        }

        try await root.linked(linkRecord(TestHub.home, macName: "Home Mac"), device: device)

        XCTAssertNil(home.firstLoad)
        XCTAssertEqual(home.linkedDevice, device)
        XCTAssertEqual(root.env.activeHubID, TestHub.home)
    }
}
