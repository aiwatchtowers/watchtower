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

    // MARK: - Connect runs

    /// A connect run with a browser and a grant on it; the grant's id.
    private func granted(_ run: Int64, _ host: BrowserHost, _ client: BrowserTestClient) async throws -> Int64 {
        let id = try await client.ensure()
        let grant = try space.grant(.connect(run), instance: id, granted: ["allowed.example.com"]).id
        let answer = try await client.call("install_grant", args: #"{"grant_id":\#(grant),"cookies":[]}"#)
        XCTAssertNil(answer.error)
        return grant
    }

    func testEndedConnectRunGetsNoNewBrowser() async throws {
        let host = try await started()
        let client = try await space.connectClient(7, on: host)
        _ = try await client.ensure()
        host.endConnectRun(7)
        // The client was let in before the end.
        for cmd in ["ensure", "status", "read"] {
            let answer = try await client.call(cmd)
            XCTAssertEqual(answer.error?.code, .unknownKey, cmd)
        }
        XCTAssertFalse(host.connectRunHasBrowser(7))
        host.registerConnectRun(7, token: BrowserWorkspace.token(7))
        let late = try await BrowserTestClient(space.socket).hello(.connect(7), cwd: space.folder, token: BrowserWorkspace.token(7))
        XCTAssertEqual(try code(late), .unknownKey)

        // Stop, which nobody told the run about, ends it as well.
        var ended: [Int64] = []
        host.onConnectRunEnded = { ended.append($0) }
        let other = try await space.connectClient(8, on: host)
        _ = try await other.ensure()
        await host.stopBrowser(.connect(8))
        XCTAssertEqual(ended, [8])
        let again = try await other.call("ensure")
        XCTAssertEqual(again.error?.code, .unknownKey)
    }

    func testRunEndEndsTheConnectGrant() async throws {
        let host = try await started()
        var ended: [Int64] = []
        host.onConnectRunEnded = { ended.append($0) }
        let grant = try await granted(7, host, try await space.connectClient(7, on: host))
        let instance = try XCTUnwrap(host.instance(for: .connect(7)))
        XCTAssertTrue(FileManager.default.fileExists(atPath: space.folders.path(grant)))
        // A check of the database, which knows no connect run, ends nothing.
        await host.recheck()
        XCTAssertNil(instance.closed)
        XCTAssertNil(try space.endedAt(grant))
        host.endConnectRun(7)
        XCTAssertEqual(instance.closed?.code, .closed)
        XCTAssertFalse(host.connectRunHasBrowser(7))
        try await eventually("the grant's row ends") { try space.endedAt(grant) != nil }
        await eventually("its folder goes") { !FileManager.default.fileExists(atPath: space.folders.path(grant)) }
        let first = try space.endedAt(grant)
        space.now += 60
        host.endConnectRun(7)
        await host.recheck()
        XCTAssertEqual(try space.endedAt(grant), first, "the first end stays")
        XCTAssertEqual(ended, [], "whoever ends a run knows it")
    }

    /// The database refused the end: the browser is closed, the row follows at the next check.
    func testRefusedEndOfAConnectGrantIsMadeUpFor() async throws {
        let host = try await started()
        let grant = try await granted(7, host, try await space.connectClient(7, on: host))
        try space.execute("CREATE TRIGGER refuse BEFORE UPDATE ON browser_grants BEGIN SELECT RAISE(ABORT, 'no'); END")
        host.endConnectRun(7)
        await host.recheck()
        XCTAssertNil(try space.endedAt(grant))
        try space.execute("DROP TRIGGER refuse")
        await host.recheck()
        XCTAssertNotNil(try space.endedAt(grant))
    }

    func testTwoConnectRunsAreIndependent() async throws {
        let host = try await started()
        let first = try await space.connectClient(7, on: host), second = try await space.connectClient(8, on: host)
        let swapped = try await BrowserTestClient(space.socket).hello(.connect(8), cwd: space.folder, token: BrowserWorkspace.token(7))
        XCTAssertEqual(try code(swapped), .unknownKey)
        let grants = [try await granted(7, host, first), try await granted(8, host, second)]
        let one = try XCTUnwrap(host.instance(for: .connect(7))), two = try XCTUnwrap(host.instance(for: .connect(8)))
        XCTAssertNotEqual(one.id, two.id)
        XCTAssertFalse(one.webView.configuration.websiteDataStore === two.webView.configuration.websiteDataStore)
        XCTAssertEqual([one.grant?.id, two.grant?.id], grants)
        // The other run's grant is not taken.
        let stolen = try await second.call("install_grant", args: #"{"grant_id":\#(grants[0]),"cookies":[]}"#)
        XCTAssertNotNil(stolen.error)
        XCTAssertEqual(two.grant?.id, grants[1])

        host.sealConnectRun(7)
        XCTAssertTrue(one.isSealed)
        XCTAssertFalse(two.isSealed)
        host.endConnectRun(7)
        try await eventually("the first grant ends") { try space.endedAt(grants[0]) != nil }
        XCTAssertNil(two.closed)
        XCTAssertNil(try space.endedAt(grants[1]))
        let answer = try await second.call("status")
        XCTAssertNil(answer.error)
    }

    /// Retired and ended runs in the middle of a command: it is answered, and does nothing more.
    func testRunEndsInTheMiddleOfACommand() async throws {
        let gate = BrowserGate()
        let host = try await started {
            $0.handler = FakeHandler { request, _ in
                await gate.pass()
                return .success(request.id, .string("page text"))
            }
        }
        let first = try await space.connectClient(7, on: host), second = try await space.connectClient(8, on: host)
        _ = try await (first.ensure(), second.ensure())
        async let retired = first.call("read")
        async let ended = second.call("read")
        await eventually("both run") { gate.arrived == 2 }
        host.retireConnectRun(7)
        host.endConnectRun(8)
        gate.open()
        for answer in try await [retired, ended] {
            XCTAssertNil(answer.result)
            XCTAssertEqual(answer.error?.code, .unknownKey)
        }
        XCTAssertTrue(host.connectRunHasBrowser(7), "the owner keeps the last page")
        XCTAssertFalse(host.connectRunHasBrowser(8))
    }

    func testQuitEndsEveryConnectRun() async throws {
        let host = try await started()
        var grants: [Int64] = []
        for run in [Int64(7), 8] { grants.append(try await granted(run, host, try await space.connectClient(run, on: host))) }
        host.registerConnectRun(9, token: BrowserWorkspace.token(9))
        host.retireConnectRun(8)
        let instances = [Int64(7), 8].compactMap { host.instance(for: .connect($0)) }
        host.stop()
        for run in [Int64(7), 8, 9] {
            XCTAssertFalse(host.connectRuns.standing(of: run, token: BrowserWorkspace.token(run)))
            XCTAssertFalse(host.connectRunHasBrowser(run))
        }
        XCTAssertEqual(instances.count, 2)
        XCTAssertTrue(instances.allSatisfy { $0.closed != nil })
        // The rows are the next start's, which knows none of the runs.
        let next = try await started()
        for grant in grants { XCTAssertNotNil(try space.endedAt(grant)) }
        let late = try await BrowserTestClient(space.socket).hello(.connect(7), cwd: space.folder, token: BrowserWorkspace.token(7))
        XCTAssertEqual(try code(late), .unknownKey)
        XCTAssertTrue(next.connectRuns.isEmpty)
    }

    func testNoSocketCommandRegistersAConnectRun() async throws {
        let host = try await started()
        let commands = [
            BrowserWire.Command.ensure, BrowserWire.Command.installGrant, BrowserWire.Command.open, BrowserWire.Command.read,
            BrowserWire.Command.act, BrowserWire.Command.eval, BrowserWire.Command.screenshot, BrowserWire.Command.loginOpen,
            BrowserWire.Command.loginState, BrowserWire.Command.cookies, BrowserWire.Command.status, "register", "register_connect_run"
        ]
        let session = try await space.client()
        for cmd in commands {
            let client = try BrowserTestClient(space.socket)
            let reply = await client.hello(.connect(7), cwd: space.folder, token: "tok-7")
            XCTAssertEqual(try code(reply), .unknownKey, cmd)
            // It sends the command all the same.
            try? client.send(#"{"args":{"key":"connect:7","token":"tok-7"},"cmd":"\#(cmd)","id":1}"#)
            let answer = await client.line()
            XCTAssertNil(answer, cmd)
            // Nor does somebody who was let in.
            _ = try await session.call(cmd, args: #"{"key":"connect:7","token":"tok-7","run":7}"#)
            XCTAssertTrue(host.connectRuns.isEmpty, cmd)
            XCTAssertFalse(host.connectRunHasBrowser(7), cmd)
        }
    }

    /// The agent of a connect run gets no script and no picture of the page, sealed or
    /// not; a session or a chat has both as before.
    func testConnectRunHasNoEvalAndNoScreenshot() async throws {
        let handler = FakeHandler { request, _ in .success(request.id, .string(request.cmd)) }
        let host = try await started { $0.handler = handler }
        let run = try await space.connectClient(7, on: host)
        let chat = try space.chat()
        let others = [try await space.client(), try await space.client(.chat(chat), cwd: space.ownFolder(chat: chat))]
        for client in others + [run] { _ = try await client.ensure() }
        for cmd in ["eval", "screenshot"] {
            let refusal = BrowserWire.Failure(.badArgs, "this connection's browser has no \(cmd)")
            for isSealed in [false, true] {
                if isSealed { host.sealConnectRun(7) } else { host.unsealConnectRun(7) }
                let answer = try await run.call(cmd, args: #"{"js":"return 1"}"#)
                XCTAssertEqual(answer.error, refusal, "\(cmd), sealed: \(isSealed)")
                XCTAssertNil(answer.result)
            }
            for client in others {
                let answer = try await client.call(cmd)
                XCTAssertNil(answer.error, cmd)
                XCTAssertEqual(answer.result, .string(cmd))
            }
        }
        host.unsealConnectRun(7)
        let read = try await run.call("read")
        XCTAssertNil(read.error)
        XCTAssertEqual(read.result, .string("read"))
    }

    /// Before a grant the page's end is no crash either: two steps in a row leave the browser.
    func testOwnersStepsBeforeAGrantAreNoCrashes() async throws {
        let host = try await started { $0.handler = FakeHandler { request, _ in .success(request.id, .string(request.cmd)) } }
        var ended: [Int64] = []
        host.onConnectRunEnded = { ended.append($0) }
        let run = try await space.connectClient(7, on: host)
        _ = try await run.ensure()
        let instance = try XCTUnwrap(host.instance(for: .connect(7)))
        for _ in 0..<2 {
            let old = instance.webView, listener = try XCTUnwrap(old.navigationDelegate)
            host.sealConnectRun(7)
            host.unsealConnectRun(7)
            XCTAssertFalse(instance.webView === old)
            // Nor when the word of the old page's end comes late.
            listener.webViewWebContentProcessDidTerminate?(old)
        }
        XCTAssertEqual(instance.crashes, 0)
        XCTAssertTrue(host.connectRunHasBrowser(7))
        XCTAssertEqual(ended, [])
        let read = try await run.call("read")
        XCTAssertNil(read.error)
    }

    /// A run without a token is none, and leaves its place to the one with the token.
    func testEmptyTokenIsNotRegistered() async throws {
        let host = try await started()
        host.registerConnectRun(7, token: "")
        XCTAssertTrue(host.connectRuns.isEmpty)
        let early = try await BrowserTestClient(space.socket).hello(.connect(7), cwd: space.folder, token: "")
        XCTAssertEqual(try code(early), .unknownKey)
        host.registerConnectRun(7, token: BrowserWorkspace.token(7))
        let late = try await BrowserTestClient(space.socket).hello(.connect(7), cwd: space.folder, token: BrowserWorkspace.token(7))
        XCTAssertEqual(late, #"{"ok":true}"#)
    }

    /// The first token of a live run stays.
    func testRegisteringALiveRunAgainKeepsItsToken() async throws {
        let host = try await started()
        let client = try await space.connectClient(7, on: host)
        for token in ["other", BrowserWorkspace.token(7)] { host.registerConnectRun(7, token: token) }
        _ = try await client.ensure()
        let late = try await BrowserTestClient(space.socket).hello(.connect(7), cwd: space.folder, token: "other")
        XCTAssertEqual(try code(late), .unknownKey)
        _ = try await space.connectClient(7).ensure()
    }

    func testCrashedConnectBrowserReportsTheEnd() async throws {
        let host = try await started()
        var ended: [Int64] = []
        host.onConnectRunEnded = { run in
            XCTAssertFalse(host.connectRuns.isLive(run), "the run is over before anybody hears of it")
            ended.append(run)
        }
        let grant = try await granted(7, host, try await space.connectClient(7, on: host))
        let instance = try XCTUnwrap(host.instance(for: .connect(7)))
        let view = instance.webView
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        XCTAssertEqual(ended, [])
        XCTAssertTrue(host.connectRunHasBrowser(7))
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        XCTAssertEqual(ended, [7])
        XCTAssertEqual(instance.closed?.code, .crashed)
        XCTAssertFalse(host.connectRunHasBrowser(7))
        XCTAssertFalse(host.connectRuns.standing(of: 7, token: BrowserWorkspace.token(7)))
        try await eventually("the grant's row ends") { try space.endedAt(grant) != nil }
    }
}
