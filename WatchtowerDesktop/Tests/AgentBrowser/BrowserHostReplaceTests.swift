import OSLog
import XCTest
@testable import WatchtowerDesktop

/// A newer grant of the same browser takes the place of the one in force, and a
/// grant's folder goes even when the disk refuses at first.
@MainActor
final class BrowserHostReplaceTests: XCTestCase {
    private var space: BrowserWorkspace!
    private var boundary: FakeBoundary!
    private var host: BrowserHost!
    private var client: BrowserTestClient!
    private var instance: BrowserInstance!

    private var invalidCookies: [Int] = []

    private let cookie = """
        {"name":"a","value":"v","domain":"allowed.example.com","path":"/","expires":-1,"httpOnly":true,"secure":true,"sameSite":"Lax"}
        """

    override func setUp() async throws {
        space = try BrowserWorkspace()
        let boundary = FakeBoundary()
        self.boundary = boundary
        host = space.host {
            $0.makeBoundary = { _ in boundary }
            let log = $0.onInvalidCookies
            $0.onInvalidCookies = { [weak self] in
                self?.invalidCookies.append($0)
                log($0)
            }
        }
        try host.start()
        await host.started()
        client = try await space.client()
        _ = try await client.ensure()
        instance = try XCTUnwrap(host.instance(for: key))
    }

    override func tearDown() async throws {
        boundary.gate?.open()
        host.stop()
        (client, instance, host, boundary, space) = (nil, nil, nil, nil, nil)
    }

    private var key: BrowserKey { .session(space.session) }

    private func answered(_ domain: String) throws -> Int64 {
        try space.grant(key, instance: instance.id.uuidString, granted: [domain]).id
    }

    private func install(_ id: Int64, cookies: String = "") async throws -> BrowserWire.Code? {
        try await client.call("install_grant", args: #"{"grant_id":\#(id),"cookies":[\#(cookies)]}"#).error?.code
    }

    private func installed(_ domain: String, cookies: String = "") async throws -> Int64 {
        let id = try answered(domain)
        let refusal = try await install(id, cookies: cookies)
        XCTAssertNil(refusal)
        return id
    }

    private func hasFolder(_ id: Int64) -> Bool { FileManager.default.fileExists(atPath: space.folders.path(id)) }

    private func cookieNames() async -> [String] {
        await instance.webView.configuration.websiteDataStore.httpCookieStore.allCookies().map(\.name)
    }

    func testReplacementEndsTheOldGrant() async throws {
        let old = try await installed("allowed.example.com")
        let new = try await installed("other.example.net")
        try await eventually("the old grant ended") { try space.endedAt(old) != nil && !hasFolder(old) }
        XCTAssertNil(try space.endedAt(new))
        XCTAssertTrue(hasFolder(new))
        XCTAssertEqual(instance.grant?.id, new)
        XCTAssertNil(instance.closed)
        // The old one is not taken back.
        let again = try await install(old)
        XCTAssertEqual(again, .noGrant)
        XCTAssertEqual(instance.grant?.id, new)
    }

    private func assertOldStays(_ old: Int64, _ new: Int64, line: UInt = #line) async throws {
        await host.recheck()
        XCTAssertNil(try space.endedAt(old), line: line)
        XCTAssertTrue(hasFolder(old), line: line)
        XCTAssertEqual(instance.grant?.id, old, line: line)
        XCTAssertEqual(instance.grant?.domains, ["allowed.example.com"], line: line)
        XCTAssertEqual(boundary.applied, [["allowed.example.com"]], line: line)
        let names = await cookieNames()
        XCTAssertEqual(names, ["a"], line: line)
        XCTAssertNil(try space.endedAt(new), "it may be sent again", line: line)
    }

    func testFailedReplacementKeepsTheOldGrant() async throws {
        let old = try await installed("allowed.example.com", cookies: cookie)
        boundary.error = BrowserWire.Failure(.failed, "no rules")
        let new = try answered("other.example.net")
        let refusal = try await install(new)
        XCTAssertEqual(refusal, .failed)
        try await assertOldStays(old, new)
        XCTAssertFalse(hasFolder(new))

        boundary.error = nil
        let retried = try await install(new)
        XCTAssertNil(retried)
        try await eventually("the old grant ended") { try space.endedAt(old) != nil }
    }

    /// The folder cannot be made: the boundary still holds the old domains.
    func testReplacementWithoutAFolderKeepsTheOldGrant() async throws {
        let old = try await installed("allowed.example.com", cookies: cookie)
        let new = try answered("other.example.net")
        try Data().write(to: URL(fileURLWithPath: space.folders.path(new)))
        let refusal = try await install(new)
        XCTAssertEqual(refusal, .failed)
        try await assertOldStays(old, new)
    }

    func testSameGrantTwiceEndsNothing() async throws {
        let id = try await installed("allowed.example.com", cookies: cookie)
        let file = space.folders.path(id) + "/page.txt"
        try Data("page".utf8).write(to: URL(fileURLWithPath: file))
        let again = try await install(id)
        XCTAssertNil(again)
        await host.recheck()
        // Nothing is applied again, so nothing can fail.
        boundary.error = BrowserWire.Failure(.failed, "no rules")
        let third = try await install(id)
        XCTAssertNil(third)
        XCTAssertEqual(boundary.applied.count, 1)
        await host.recheck()
        XCTAssertNil(try space.endedAt(id))
        XCTAssertTrue(FileManager.default.fileExists(atPath: file))
        XCTAssertEqual(instance.grant?.id, id)
        let names = await cookieNames()
        XCTAssertEqual(names, ["a"])
    }

    func testRefusedEndOfTheOldGrantIsTriedAgain() async throws {
        let old = try await installed("allowed.example.com")
        try space.execute("CREATE TRIGGER refuse BEFORE UPDATE ON browser_grants BEGIN SELECT RAISE(ABORT, 'no'); END")
        let new = try await installed("other.example.net")
        await host.recheck()
        XCTAssertNil(try space.endedAt(old))
        // Its row is open, but it is over.
        let back = try await install(old)
        XCTAssertEqual(back, .noGrant)
        XCTAssertEqual(instance.grant?.id, new)

        try space.execute("DROP TRIGGER refuse")
        await host.recheck()
        XCTAssertNotNil(try space.endedAt(old))
        XCTAssertFalse(hasFolder(old))
        XCTAssertNil(try space.endedAt(new))
        XCTAssertTrue(hasFolder(new))
    }

    func testStopDuringAReplacementEndsBoth() async throws {
        let old = try await installed("allowed.example.com")
        let new = try answered("other.example.net")
        let gate = BrowserGate()
        boundary.gate = gate
        async let response = install(new)
        await eventually("the install reached the boundary") { gate.arrived == 1 }
        await host.stopBrowser(key)
        let refusal = try await response
        XCTAssertEqual(refusal, .closed)
        for id in [old, new] { XCTAssertNotNil(try space.endedAt(id)) }
        gate.open()
        await eventually("the install ended") { boundary.applied.count == 2 }
        for _ in 0..<20 { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertFalse(hasFolder(old))
        XCTAssertFalse(hasFolder(new))
        XCTAssertEqual(instance.grant?.id, old, "a closed browser takes no grant")
    }

    // MARK: - The higher id is the newer grant

    /// Sends an install from a second `watchtower` process, and returns once the
    /// host has it: requests of one client are taken up in order.
    private func sendInstall(_ id: Int64) async throws -> BrowserTestClient {
        let other = try await space.client()
        try other.send(#"{"args":{"grant_id":\#(id),"cookies":[]},"cmd":"install_grant","id":7}"#)
        let status = try await other.call("status", id: 8)
        XCTAssertEqual(status.id, 8)
        return other
    }

    private func installAnswer(_ client: BrowserTestClient) async throws -> BrowserWire.Response {
        let line = await client.line()
        return try BrowserWire.decode(BrowserWire.Response.self, from: Data(try XCTUnwrap(line).utf8))
    }

    private func assertInForce(_ id: Int64, over old: Int64, line: UInt = #line) async throws {
        try await eventually("the older grant ended", line: line) { try space.endedAt(old) != nil && !hasFolder(old) }
        XCTAssertNil(try space.endedAt(id), line: line)
        XCTAssertTrue(hasFolder(id), line: line)
        XCTAssertEqual(instance.grant?.id, id, line: line)
    }

    func testOlderGrantArrivingLastIsRefused() async throws {
        let (old, new) = (try answered("allowed.example.com"), try answered("other.example.net"))
        let gate = BrowserGate()
        boundary.gate = gate
        async let first = install(new)
        await eventually("the newer install reached the boundary") { gate.arrived == 1 }
        let other = try await sendInstall(old)
        gate.open()
        let refusal = try await first
        XCTAssertNil(refusal)
        let late = try await installAnswer(other)
        XCTAssertEqual(late.error?.code, .noGrant)
        XCTAssertEqual(boundary.applied, [["other.example.net"]])
        try await assertInForce(new, over: old)
    }

    func testNewerGrantArrivingLastWins() async throws {
        let (old, new) = (try answered("allowed.example.com"), try answered("other.example.net"))
        let gate = BrowserGate()
        boundary.gate = gate
        async let first = install(old)
        await eventually("the older install reached the boundary") { gate.arrived == 1 }
        let other = try await sendInstall(new)
        gate.open()
        let refusal = try await first
        XCTAssertNil(refusal)
        let late = try await installAnswer(other)
        XCTAssertNil(late.error)
        try await assertInForce(new, over: old)
    }

    func testInstallEndsEveryOlderRowAndNoNewerOne() async throws {
        let unanswered = try space.grant(key, instance: instance.id.uuidString)
        let neverInstalled = try answered("allowed.example.com")
        let foreign = try space.grant(.session(space.session), instance: "other").id
        let id = try answered("allowed.example.com")
        let newer = try space.grant(key, instance: instance.id.uuidString)

        boundary.error = BrowserWire.Failure(.failed, "no rules")
        let failed = try await install(id)
        XCTAssertEqual(failed, .failed)
        for old in [unanswered.id, neverInstalled] { XCTAssertNil(try space.endedAt(old), "a failed install ends nothing") }

        boundary.error = nil
        try space.execute("CREATE TRIGGER refuse BEFORE UPDATE ON browser_grants BEGIN SELECT RAISE(ABORT, 'no'); END")
        let refusal = try await install(id)
        XCTAssertNil(refusal)
        let late = try await install(neverInstalled)
        XCTAssertEqual(late, .noGrant, "older than the one in force, its row still open")
        await host.recheck()
        XCTAssertNil(try space.endedAt(neverInstalled))
        try space.execute("DROP TRIGGER refuse")
        await host.recheck()

        for old in [unanswered.id, neverInstalled, foreign] { XCTAssertNotNil(try space.endedAt(old)) }
        let ask = try XCTUnwrap(unanswered.ask), open = try XCTUnwrap(newer.ask)
        XCTAssertEqual(try space.string("SELECT status FROM owner_asks WHERE id = \(ask)"), "withdrawn")
        XCTAssertNil(try space.endedAt(id))
        XCTAssertNil(try space.endedAt(newer.id))
        XCTAssertEqual(try space.string("SELECT status FROM owner_asks WHERE id = \(open)"), "open")
    }

    // MARK: - Cookies

    private func cookies() async -> [String] {
        await instance.webView.configuration.websiteDataStore.httpCookieStore.allCookies().map { "\($0.name)=\($0.value)" }
    }

    func testNewerGrantWithoutLoginsClearsThoseOfASharedHost() async throws {
        _ = try await installed("allowed.example.com", cookies: cookie)
        _ = try await installed("allowed.example.com")
        let left = await cookies()
        XCTAssertEqual(left, [])
    }

    func testSameGrantKeepsACookieTheSiteChanged() async throws {
        let id = try await installed("allowed.example.com", cookies: cookie)
        let rotated = try XCTUnwrap(HTTPCookie(properties: [
            .name: "a", .value: "rotated", .domain: "allowed.example.com", .path: "/", .secure: "TRUE",
            HTTPCookiePropertyKey("HttpOnly"): "TRUE"
        ]))
        await instance.webView.configuration.websiteDataStore.httpCookieStore.setCookie(rotated)
        let changed = await cookies()
        XCTAssertEqual(changed, ["a=rotated"])
        let again = try await install(id, cookies: cookie)
        XCTAssertNil(again)
        let left = await cookies()
        XCTAssertEqual(left, ["a=rotated"])
    }

    func testRefusedCookiesAreCountedInTheLogWithoutNames() async throws {
        let start = Date()
        // A line break in the value makes it invalid; it has a name all the same.
        let refused = cookie
            .replacingOccurrences(of: #""name":"a""#, with: #""name":"login-id""#)
            .replacingOccurrences(of: #""value":"v""#, with: #""value":"sekret\nrest""#)
        _ = try await installed("allowed.example.com", cookies: "\(refused),\(refused),\(cookie)")
        let left = await cookies()
        XCTAssertEqual(left, ["a=v"])
        XCTAssertEqual(invalidCookies, [2])
        let log = try OSLogStore(scope: .currentProcessIdentifier)
        let ours = NSPredicate(format: "category == 'agent-browser'")
        // The position is not exact: lines of the tests before come as well.
        let lines: [String]
        do {
            lines = try log.getEntries(at: log.position(date: start), matching: ours)
                .filter { $0.date >= start }
                .map(\.composedMessage)
        } catch where "\(error)" == "nilError" && !Self.canReadTheLogArchive {
            // Seen on the Mac CI runner, whose account is outside admin: getEntries gives
            // nilError, while an admin account on the same Mac and Xcode reads its lines
            // (#3346). There only the count is checked; the names are checked wherever
            // the archive opens (the local gate, GitHub's runners), and a nilError there
            // still fails.
            throw XCTSkip("the count is right; this account may not read the log archive")
        }
        // The system drops every line of a process that logs as much as a long run of
        // WebKit tests does.
        try XCTSkipIf(lines.isEmpty, "the count is right; the system kept no log line to look at")
        XCTAssertTrue(lines.contains("agent browser: cookies not installed, not valid: 2"), "\(lines)")
        for secret in ["login-id", "sekret"] {
            XCTAssertFalse(lines.contains { $0.contains(secret) }, "\(secret) is in the log")
        }
    }

    /// The unified log's archive is root:admin 0750: only an admin account opens it.
    private static var canReadTheLogArchive: Bool {
        (try? FileManager.default.contentsOfDirectory(atPath: "/private/var/db/diagnostics")) != nil
    }

    // MARK: - A folder the disk does not let go

    private func setLocked(_ locked: Bool, _ id: Int64) throws {
        try FileManager.default.setAttributes([.posixPermissions: locked ? 0o500 : 0o700], ofItemAtPath: space.folders.path(id))
    }

    /// A folder with a file in it that cannot be removed.
    private func lockedFolder(_ id: Int64) throws {
        try space.folders.create(id)
        try Data("page".utf8).write(to: URL(fileURLWithPath: space.folders.path(id) + "/page.txt"))
        try setLocked(true, id)
    }

    func testFailedFolderRemovalIsTriedAgain() async throws {
        let id = try await installed("allowed.example.com")
        try lockedFolder(id)
        await host.stopBrowser(key)
        XCTAssertNotNil(try space.endedAt(id))
        XCTAssertTrue(hasFolder(id))
        try setLocked(false, id)
        await host.recheck()
        XCTAssertFalse(hasFolder(id))
    }

    /// The same for a grant the app learns of only from its row.
    func testFailedFolderRemovalOfAForeignRowIsTriedAgain() async throws {
        let id = try space.grant(key, instance: "dead").id
        try lockedFolder(id)
        await host.recheck()
        XCTAssertNotNil(try space.endedAt(id))
        XCTAssertTrue(hasFolder(id))
        try setLocked(false, id)
        await host.recheck()
        XCTAssertFalse(hasFolder(id))
    }

    /// The same for a folder the last run left.
    func testFailedFolderRemovalAtStartIsTriedAgain() async throws {
        host.stop()
        try lockedFolder(99)
        host = space.host()
        try host.start()
        await host.started()
        XCTAssertTrue(hasFolder(99))
        try setLocked(false, 99)
        await host.recheck()
        XCTAssertFalse(hasFolder(99))
    }

    // MARK: - What the CLI relies on

    /// `browser status` sends no key: the refusal is the sign that the app runs.
    func testHelloWithoutAKeyIsAnswered() async throws {
        for hello in [#"{"cwd":"/","pid":1,"v":1}"#, #"{"cwd":"","key":"","pid":1,"v":1}"#] {
            let client = try BrowserTestClient(space.socket)
            try client.send(hello)
            let line = await client.line()
            let reply = try BrowserWire.decode(BrowserWire.HelloReply.self, from: Data(try XCTUnwrap(line).utf8))
            XCTAssertEqual(reply.error?.code, .badHello)
        }
    }
}
