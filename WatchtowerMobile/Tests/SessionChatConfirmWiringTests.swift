import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Session speed metrics (#4099): a confirm sample is written with the transport of the session's own route.
@MainActor
final class SessionChatConfirmWiringTests: XCTestCase {
    private func makeSession(_ hubID: String, route: HubRoute?) async throws -> HubSession {
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            hubID: hubID,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            route: route,
            remoteFetch: { _ in },
            sleep: { _ in try await sleepUntilCancelled() }
        )
        addTeardownBlock { @MainActor in session.stop() }
        await session.waitForBoot()
        return session
    }

    private func rows(_ session: HubSession) throws -> [ConfirmSample] {
        try session.store.confirmSamples(since: .distantPast)
    }

    func testRelaySessionWritesRelayRows() async throws {
        let session = try await makeSession(TestHub.acme, route: .hostedRelay(macDeviceID: "mac-acme"))

        session.recordConfirm(.sessionChatRequest, 300)

        let written = try rows(session)
        XCTAssertEqual(written.map(\.transport), [.relay])
        XCTAssertEqual(written.map(\.kind), [ActionKind.sessionChatRequest.rawValue])
        XCTAssertEqual(written.map(\.confirmMs), [300])
    }

    func testCloudKitSessionWritesICloudRows() async throws {
        let session = try await makeSession(TestHub.acme, route: nil)

        session.recordConfirm(.sessionChatRequest, 300)

        let written = try rows(session)
        XCTAssertEqual(written.map(\.transport), [.cloudKit])
        XCTAssertEqual(written.map(\.kind), [ActionKind.sessionChatRequest.rawValue])
        XCTAssertEqual(written.map(\.confirmMs), [300])
    }

    func testEnvironmentUsesTheActiveSession() async throws {
        let cloud = try await makeSession(TestHub.acme, route: .cloudKit(.private))
        let relay = try await makeSession(TestHub.home, route: .hostedRelay(macDeviceID: "mac-home"))
        let env = AppEnvironment(backend: .live, defaults: try makeDefaults())
        env.add(cloud)
        env.add(relay)
        env.activate(TestHub.home)

        env.recordConfirm(.sessionInput, 200)

        let written = try rows(relay)
        XCTAssertEqual(written.map(\.transport), [.relay])
        XCTAssertEqual(written.map(\.kind), [ActionKind.sessionInput.rawValue])
        XCTAssertEqual(written.map(\.confirmMs), [200])
        XCTAssertEqual(try rows(cloud), [], "the other hub's replica is untouched")
    }

    func testNegativeIntervalWritesNoRow() async throws {
        let session = try await makeSession(TestHub.acme, route: nil)

        session.recordConfirm(.sessionInput, -1)

        XCTAssertEqual(try rows(session), [])
    }
}
