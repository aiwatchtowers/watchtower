import Darwin
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

@MainActor
final class BrowserHostTests: XCTestCase {
    private var space: BrowserWorkspace!
    private var hosts: [BrowserHost] = []

    override func setUp() async throws { space = try BrowserWorkspace() }

    override func tearDown() async throws {
        hosts.forEach { $0.stop() }
        hosts = []
        space = nil
    }

    private func started(_ change: (inout BrowserHost.Parts) -> Void = { _ in }) async throws -> BrowserHost {
        let host = space.host(change)
        hosts.append(host)
        try host.start()
        await host.started()
        return host
    }

    private func code(_ reply: String?) throws -> BrowserWire.Code? {
        try BrowserWire.decode(BrowserWire.HelloReply.self, from: Data(try XCTUnwrap(reply).utf8)).error?.code
    }

    // MARK: - The socket

    /// F13: a socket file nobody listens on is replaced; the new one is the owner's only.
    func testStaleSocketReplaced() async throws {
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: Array(space.socket.utf8)) }
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        let bound = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { Darwin.bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        XCTAssertEqual(bound, 0)
        close(fd)
        XCTAssertTrue(FileManager.default.fileExists(atPath: space.socket))

        _ = try await started()
        let mode = try FileManager.default.attributesOfItem(atPath: space.socket)[.posixPermissions] as? Int
        XCTAssertEqual(mode, 0o600)
        _ = try await space.client()
    }

    /// F9: the second app is refused and the first keeps serving.
    func testSecondServerRefused() async throws {
        _ = try await started()
        let second = space.host()
        XCTAssertThrowsError(try second.start()) { XCTAssertEqual($0 as? BrowserSocketServer.ServerError, .alreadyServed) }
        second.stop()
        XCTAssertTrue(FileManager.default.fileExists(atPath: space.socket))
        let id = try await space.client().ensure()
        XCTAssertFalse(id.isEmpty)
    }

    /// Two apps started together: the one without the lock is refused even while
    /// the other's socket file is not there yet.
    func testSecondServerRefusedWithoutASocketFile() async throws {
        _ = try await started()
        unlink(space.socket)
        XCTAssertThrowsError(try space.host().start()) { XCTAssertEqual($0 as? BrowserSocketServer.ServerError, .alreadyServed) }
    }

    func testStopRemovesTheSocketAndANewHostServes() async throws {
        let first = try await started()
        let client = try await space.client()
        _ = try await client.ensure()
        let instance = try XCTUnwrap(first.instance(for: .session(space.session)))
        first.stop()
        XCTAssertFalse(FileManager.default.fileExists(atPath: space.socket))
        XCTAssertNotNil(instance.closed)
        let end = await client.line()
        XCTAssertNil(end)
        _ = try await started()
        _ = try await space.client()
    }

    func testPathTooLong() {
        let host = BrowserHost(dbPath: "/tmp/" + String(repeating: "x", count: 100) + "/w.db", store: space.store)
        XCTAssertThrowsError(try host.start()) { XCTAssertEqual($0 as? BrowserSocketServer.ServerError, .pathTooLong) }
    }

    func testPeerOtherUidRefused() async throws {
        _ = try await started { $0.peerUID = { _ in getuid() + 1 } }
        // A hello that would let its owner in is not even answered.
        let reply = try await BrowserTestClient(space.socket).hello(.session(space.session), cwd: space.folder)
        XCTAssertNil(reply)
    }

    /// A peer the system cannot name is not the owner.
    func testPeerUnknownUidRefused() async throws {
        _ = try await started { $0.peerUID = { _ in nil } }
        let reply = try await BrowserTestClient(space.socket).hello(.session(space.session), cwd: space.folder)
        XCTAssertNil(reply)
    }

    func testSilentClientIsClosed() async throws {
        _ = try await started { $0.helloTimeout = 0.05 }
        // Nil only when the server closes the connection: a silent client is not kept.
        let line = try await BrowserTestClient(space.socket).line()
        XCTAssertNil(line)
    }

    func testBadHellos() async throws {
        _ = try await started()
        let session = "session:\(space.session)"
        let newer = try await BrowserTestClient(space.socket).hello(wire: session, cwd: space.folder, version: BrowserWire.version + 1)
        XCTAssertEqual(try code(newer), .badHello)
        // Version 1 knows no question before an eval: a CLI of it is refused, not served.
        let older = try await BrowserTestClient(space.socket).hello(wire: session, cwd: space.folder, version: 1)
        XCTAssertEqual(try code(older), .badHello)
        XCTAssertEqual(BrowserWire.version, 2)
        let key = try await BrowserTestClient(space.socket).hello(wire: "tab:1", cwd: space.folder)
        XCTAssertEqual(try code(key), .badHello)
        let client = try BrowserTestClient(space.socket)
        try client.send("not json")
        let garbage = await client.line()
        XCTAssertEqual(try code(garbage), .badHello)
        let end = await client.line()
        XCTAssertNil(end)
    }

    /// A line over the limit ends the connection, and only that one.
    func testTooLongLineClosesTheConnection() async throws {
        _ = try await started()
        let client = try await space.client()
        try? client.send(String(repeating: "x", count: BrowserWire.maxLine + 70_000))
        let line = await client.line()
        XCTAssertNil(line)
        _ = try await space.client().ensure()
    }

    // MARK: - Who may connect

    /// F19.
    func testHelloUnknownKey() async throws {
        let host = try await started()
        let reply = try await BrowserTestClient(space.socket).hello(wire: "session:999", cwd: space.folder)
        let decoded = try BrowserWire.decode(BrowserWire.HelloReply.self, from: Data(XCTUnwrap(reply).utf8))
        XCTAssertFalse(decoded.ok)
        XCTAssertEqual(decoded.error?.code, .unknownKey)
        XCTAssertNil(host.instance(for: .session(999)))
        let chat = try await BrowserTestClient(space.socket).hello(wire: "chat:999", cwd: space.folder)
        XCTAssertEqual(try code(chat), .unknownKey)
    }

    /// A session the owner is deleting is gone already, in its own folder too.
    func testHelloOfASessionBeingDeletedRefused() async throws {
        _ = try await started()
        _ = try await space.client()
        try space.execute("UPDATE terminal_sessions SET delete_requested_at = '2026-12-18T10:00:00Z'")
        let reply = try await BrowserTestClient(space.socket).hello(.session(space.session), cwd: space.folder)
        let refusal = try BrowserWire.decode(BrowserWire.HelloReply.self, from: Data(XCTUnwrap(reply).utf8)).error
        XCTAssertEqual(refusal, BrowserIdentity.refusal(.gone, .session(space.session)))
    }

    func testHelloFromAnotherFolderRefused() async throws {
        _ = try await started()
        let key = BrowserKey.session(space.session)
        for cwd in [space.dir, space.folder + "x", "app", "", space.folder + "/.."] {
            let reply = try await BrowserTestClient(space.socket).hello(key, cwd: cwd)
            XCTAssertEqual(try code(reply), .unknownKey, cwd)
        }
        let sub = space.folder + "/sub/deep"
        try FileManager.default.createDirectory(atPath: sub, withIntermediateDirectories: true)
        _ = try await space.client(cwd: sub)
    }

    /// A database that cannot be read refuses; it is not "unknown" and not "allowed".
    func testHelloRefusedWhenTheReadFails() async throws {
        _ = try await started()
        try space.execute("ALTER TABLE terminal_sessions RENAME TO gone_sessions")
        let reply = try await BrowserTestClient(space.socket).hello(.session(space.session), cwd: space.folder)
        XCTAssertEqual(try code(reply), .failed)
    }

    /// The hello, the folder and the switch of a big chat; a workbench's switch is none of its.
    func testHelloRefusedWhenChatSwitchOff() async throws {
        _ = try await started()
        let chat = try space.chat()
        func hello(_ key: BrowserKey, _ cwd: String) async throws -> BrowserWire.Code? {
            try code(try await BrowserTestClient(space.socket).hello(key, cwd: cwd))
        }
        // No settings row: on.
        var answer = try await hello(.chat(chat), space.ownFolder(chat: chat))
        XCTAssertNil(answer)

        try space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        answer = try await hello(.chat(chat), space.ownFolder(chat: chat))
        XCTAssertEqual(answer, .off)
        answer = try await hello(.session(space.session), space.folder)
        XCTAssertNil(answer)

        try space.execute("UPDATE agent_browser_settings SET chats = 1")
        try space.execute("UPDATE projects SET agent_browser = 0")
        answer = try await hello(.chat(chat), space.ownFolder(chat: chat))
        XCTAssertNil(answer)
        answer = try await hello(.session(space.session), space.folder)
        XCTAssertEqual(answer, .off)
    }

    /// Ask #2763: the chats of a target, an automation and an explanation have no
    /// browser, in the workbench's folder or their own.
    func testHelloOfAnotherChatIsRefused() async throws {
        _ = try await started()
        let target = try space.target()
        for (type, context) in [("target", "\(target)"), ("automation", "1"), ("owner_ask_explain", "\(space.workbench):1:q1")] {
            let chat = try space.chat(type: type, context: context)
            for folder in [space.folder, space.ownFolder(chat: chat)] {
                let reply = try await BrowserTestClient(space.socket).hello(.chat(chat), cwd: folder)
                XCTAssertEqual(try code(reply), .unknownKey, type)
                XCTAssertTrue((reply ?? "").contains("works only in the main AI Chat and in workbench sessions, not in this chat"), reply ?? "")
            }
        }
    }

    /// A big chat that becomes one of something else loses its browser.
    func testBrowserOfAChatThatIsNoLongerBigCloses() async throws {
        let host = try await started()
        let chat = try space.chat()
        let client = try BrowserTestClient(space.socket)
        _ = try await client.hello(.chat(chat), cwd: space.ownFolder(chat: chat))
        _ = try await client.ensure()
        let instance = try XCTUnwrap(host.instance(for: .chat(chat)))
        try space.execute("UPDATE chat_conversations SET context_type = 'target', context_id = '1' WHERE id = \(chat)")
        await host.recheck()
        XCTAssertEqual(instance.closed?.code, .unknownKey)
        XCTAssertNil(host.instance(for: .chat(chat)))
    }

    // MARK: - install_grant

    private func cookie(_ name: String, _ domain: String) -> String {
        #"{"name":"\#(name)","value":"v","domain":"\#(domain)","path":"/","expires":-1,"httpOnly":true,"secure":true,"sameSite":"Lax"}"#
    }

    private func jar(_ host: BrowserHost) async throws -> [HTTPCookie] {
        let instance = try XCTUnwrap(host.instance(for: .session(space.session)))
        return await instance.webView.configuration.websiteDataStore.httpCookieStore.allCookies()
    }

    func testInstallGrantInstallsCookiesOfGrantedHostsOnly() async throws {
        let boundary = FakeBoundary()
        let host = try await started { $0.makeBoundary = { _ in boundary } }
        let client = try await space.client()
        let instance = try await client.ensure()
        let grant = try space.grant(.session(space.session), instance: instance, granted: ["allowed.example.com"])
        let cookies = [cookie("a", "allowed.example.com"), cookie("b", "other.example.net"), cookie("c", ".sub.allowed.example.com"),
                       cookie("d", "notallowed.example.com"), cookie("e", ".example.com"),
                       cookie("f", "example.com"), cookie("g", ".com")]
        // Domains the caller names are ignored.
        let response = try await client.call(
            "install_grant",
            args: #"{"grant_id":\#(grant.id),"domains":["other.example.net"],"cookies":[\#(cookies.joined(separator: ","))]}"#
        )
        XCTAssertNil(response.error)
        XCTAssertEqual(boundary.applied, [["allowed.example.com"]])
        let stored = try await jar(host)
        // A parent's domain cookie goes to the granted host too; its host-only one does not.
        XCTAssertEqual(Set(stored.map(\.name)), ["a", "c", "e"])
        XCTAssertTrue(stored.allSatisfy { $0.isHTTPOnly && $0.isSecure })
        let live = host.instance(for: .session(space.session))?.grant
        XCTAssertEqual(live, LiveGrant(id: grant.id, domains: ["allowed.example.com"], folder: space.folders.path(grant.id)))

        // Another grant of the same browser: the first one's cookies do not stay.
        let next = try space.grant(.session(space.session), instance: instance, granted: ["other.example.net"])
        let again = try await client.call("install_grant", args: #"{"grant_id":\#(next.id),"cookies":[\#(cookies[1])]}"#)
        XCTAssertNil(again.error)
        let names = try await jar(host).map(\.name)
        XCTAssertEqual(names, ["b"])
    }

    func testInstallGrantRefusals() async throws {
        let boundary = FakeBoundary()
        let host = try await started { $0.makeBoundary = { _ in boundary } }
        let client = try await space.client()
        let early = try await client.call("install_grant", args: #"{"grant_id":1}"#)
        XCTAssertEqual(early.error?.code, .noGrant, "no browser yet")
        let instance = try await client.ensure()
        let key = BrowserKey.session(space.session)
        let pending = try space.grant(key, instance: instance)
        let foreign = try space.grant(key, instance: UUID().uuidString, granted: ["allowed.example.com"])
        let empty = try space.grant(key, instance: instance, granted: [])
        let ended = try space.grant(key, instance: instance, granted: ["allowed.example.com"])
        try await space.store.endGrant(id: ended.id, at: space.now)
        for id in [pending.id, foreign.id, empty.id, ended.id, 999] {
            let response = try await client.call("install_grant", args: #"{"grant_id":\#(id),"cookies":[]}"#)
            XCTAssertEqual(response.error?.code, .noGrant, "\(id)")
        }
        for args in ["null", "{}", #"{"grant_id":"1"}"#, #"{"grant_id":1,"cookies":[{"name":"x"}]}"#] {
            let response = try await client.call("install_grant", args: args)
            XCTAssertEqual(response.error?.code, .badArgs, args)
        }
        XCTAssertEqual(boundary.applied, [])
        XCTAssertNil(host.instance(for: key)?.grant)
    }

    /// A failure half way: without the boundary there is no grant and no cookie.
    func testInstallGrantWithoutABoundaryInstallsNothing() async throws {
        let host = try await started { $0.makeBoundary = { _ in NoBrowserBoundary() } }
        let client = try await space.client()
        let instance = try await client.ensure()
        let grant = try space.grant(.session(space.session), instance: instance, granted: ["allowed.example.com"])
        let response = try await client.call(
            "install_grant", args: #"{"grant_id":\#(grant.id),"cookies":[\#(cookie("a", "allowed.example.com"))]}"#
        )
        XCTAssertEqual(response.error?.code, .failed)
        XCTAssertNil(host.instance(for: .session(space.session))?.grant)
        let stored = try await jar(host)
        XCTAssertEqual(stored, [])
    }

    /// Stop while a grant is being installed: Stop wins, nothing is left behind.
    func testStopDuringInstallGrantWins() async throws {
        let boundary = FakeBoundary()
        let gate = BrowserGate()
        boundary.gate = gate
        let host = try await started { $0.makeBoundary = { _ in boundary } }
        let client = try await space.client()
        let id = try await client.ensure()
        let instance = try XCTUnwrap(host.instance(for: .session(space.session)))
        let grant = try space.grant(.session(space.session), instance: id, granted: ["allowed.example.com"])
        async let response = client.call("install_grant", args: #"{"grant_id":\#(grant.id),"cookies":[]}"#)
        await eventually("the install reached the boundary") { gate.arrived == 1 }
        await host.stopBrowser(.session(space.session))
        let answer = try await response
        XCTAssertEqual(answer.error?.code, .closed)
        XCTAssertNotNil(try space.endedAt(grant.id))
        gate.open()
        await eventually("the install ended") { boundary.applied.count == 1 }
        for _ in 0..<20 { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertNil(instance.grant)
        XCTAssertFalse(FileManager.default.fileExists(atPath: space.folders.path(grant.id)))
    }

    /// F17: the folder of a grant goes with it, by Stop and by the sweep at start.
    func testGrantEndRemovesItsFolder() async throws {
        let left = space.folders.path(77)
        try space.folders.create(77)
        let dead = try space.grant(.session(space.session), instance: "dead", granted: ["allowed.example.com"])
        try space.folders.create(dead.id)
        let host = try await started { $0.makeBoundary = { _ in FakeBoundary() } }
        XCTAssertFalse(FileManager.default.fileExists(atPath: left), "a folder no grant has")
        XCTAssertFalse(FileManager.default.fileExists(atPath: space.folders.path(dead.id)))

        let client = try await space.client()
        let instance = try await client.ensure()
        let grant = try space.grant(.session(space.session), instance: instance, granted: ["allowed.example.com"])
        _ = try await client.call("install_grant", args: #"{"grant_id":\#(grant.id),"cookies":[]}"#)
        let folder = space.folders.path(grant.id)
        XCTAssertEqual(try FileManager.default.attributesOfItem(atPath: folder)[.posixPermissions] as? Int, 0o700)
        try Data("page".utf8).write(to: URL(fileURLWithPath: folder + "/shot-1.png"))

        await host.stopBrowser(.session(space.session))
        XCTAssertFalse(FileManager.default.fileExists(atPath: folder))
        XCTAssertNotNil(try space.endedAt(grant.id))
        XCTAssertNil(host.instance(for: .session(space.session)))
        let status = try await client.call("status")
        XCTAssertEqual(status.result, .object([:]))
        // The next browser is a new one.
        let next = try await client.ensure()
        XCTAssertNotEqual(next, instance)
    }

    /// Go's `browserwire.GrantDir`.
    func testGrantFolderPathMatchesGo() {
        XCTAssertEqual(BrowserGrantFolders(dbPath: "/w/acme/watchtower.db").path(12), "/w/acme/browser/grant-12")
    }

    // MARK: - Calls

    /// F8: calls of one browser run one at a time in arrival order, also over two connections.
    /// The answers are matched by id: two that end close together may arrive either way round.
    func testCallsOfOneInstanceRunInOrder() async throws {
        let gate = BrowserGate()
        var events: [String] = []
        let handler = FakeHandler { request, instance in
            do {
                return try await instance.enqueue {
                    events.append("\(request.id)+")
                    if request.id == 1 { await gate.pass() }
                    await Task.yield()
                    events.append("\(request.id)-")
                    return .success(request.id)
                }
            } catch {
                return .failure(request.id, BrowserHost.failure(error))
            }
        }
        _ = try await started { $0.handler = handler }
        let first = try await space.client()
        let second = try await space.client()
        _ = try await first.ensure()
        async let one = first.call("read", id: 1)
        await eventually("the first call runs") { gate.arrived == 1 }
        try first.send(#"{"cmd":"read","id":2}"#)
        try first.send(#"{"cmd":"read","id":3}"#)
        _ = try await second.call("status") // the second connection works meanwhile
        XCTAssertEqual(events, ["1+"])
        gate.open()
        _ = try await one
        let answers = [await first.line(), await first.line()].map { $0 ?? "none" }.sorted()
        XCTAssertEqual(answers, [#"{"id":2,"result":{}}"#, #"{"id":3,"result":{}}"#])
        XCTAssertEqual(events, ["1+", "1-", "2+", "2-", "3+", "3-"])
    }

    /// F5: the running call finishes, its answer goes nowhere, and the browser works on.
    func testClientGoneMidCall() async throws {
        let gate = BrowserGate()
        var ran: [Int64] = []
        var answered: [Int64] = []
        let handler = FakeHandler { request, instance in
            defer { answered.append(request.id) }
            do {
                return try await instance.enqueue {
                    await gate.pass()
                    ran.append(request.id)
                    return .success(request.id)
                }
            } catch {
                return .failure(request.id, BrowserHost.failure(error))
            }
        }
        let host = try await started { $0.handler = handler }
        let client = try await space.client()
        let id = try await client.ensure()
        try client.send(#"{"cmd":"act","id":1}"#)
        await eventually("the call runs") { gate.arrived == 1 }
        try client.send(#"{"cmd":"act","id":2}"#)
        _ = try await space.client().call("status")
        client.close()
        await eventually("the waiting call was dropped") { answered == [2] }
        XCTAssertEqual(ran, [])
        gate.open()
        await eventually("the running call finished") { answered == [2, 1] }
        XCTAssertEqual(ran, [1])
        XCTAssertEqual(host.instance(for: .session(space.session))?.id.uuidString, id)
        let next = try await space.client().call("act", id: 3)
        XCTAssertEqual(next, .success(3))
    }

    /// The test's client: one that the test closes while a call of its own waits gets
    /// that call back at once, as a CLI that left. It must not wait out its budget and
    /// then fail whichever test runs by then.
    func testClosedClientEndsItsOwnWaitingCall() async throws {
        let gate = BrowserGate()
        let handler = FakeHandler { request, _ in
            await gate.pass()
            return .success(request.id)
        }
        _ = try await started { $0.handler = handler }
        let client = try await space.client()
        _ = try await client.ensure()
        var outcome: String?
        Task {
            do {
                outcome = "answered: \(try await client.call("act"))"
            } catch {
                outcome = error is BrowserTestClient.Left ? "left" : "failed: \(error)"
            }
        }
        await eventually("the call waits") { gate.arrived == 1 }
        client.close()
        await eventually("the call came back") { outcome != nil }
        XCTAssertEqual(outcome, "left")
        gate.open()
    }

    func testCommandsWithoutABrowserOrAHandler() async throws {
        _ = try await started()
        let client = try await space.client()
        let none = try await client.call("open", args: #"{"url":"https://example.com"}"#)
        XCTAssertEqual(none.error?.code, .noGrant)
        _ = try await client.ensure()
        let unknown = try await client.call("nonsense")
        XCTAssertEqual(unknown.error?.code, .badArgs)
    }

    /// The hello may be old: a switch turned off since refuses the browser.
    func testEnsureChecksAgain() async throws {
        let host = try await started()
        let client = try await space.client()
        try space.execute("UPDATE projects SET agent_browser = 0")
        let response = try await client.call("ensure")
        XCTAssertEqual(response.error?.code, .off)
        XCTAssertNil(host.instance(for: .session(space.session)))
    }

    func testEnsureAgainKeepsTheBrowserAndTellsListeners() async throws {
        let host = try await started()
        var changes = host.instancesChanged.makeAsyncIterator()
        let client = try await space.client()
        let first = try await client.ensure()
        _ = await changes.next()
        let second = try await client.ensure()
        XCTAssertEqual(first, second)
        let store = host.instance(for: .session(space.session))?.webView.configuration.websiteDataStore
        XCTAssertEqual(store?.isPersistent, false)
        await host.stopBrowser(.session(space.session))
        _ = await changes.next()
    }
}
