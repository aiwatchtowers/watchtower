import GRDB
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerDesktop

@MainActor
final class BrowserInstanceLifecycleTests: XCTestCase {
    private var space: BrowserWorkspace!
    private var host: BrowserHost!
    private var gate: BrowserGate!

    override func setUp() async throws {
        space = try BrowserWorkspace()
        let gate = BrowserGate()
        self.gate = gate
        host = space.host {
            $0.makeBoundary = { _ in FakeBoundary() }
            $0.handler = FakeHandler { request, instance in
                do {
                    return try await instance.enqueue {
                        await gate.pass()
                        return .success(request.id)
                    }
                } catch {
                    return .failure(request.id, BrowserHost.failure(error))
                }
            }
        }
        try host.start()
        await host.started()
    }

    override func tearDown() async throws {
        gate?.open()
        host?.stop()
        host = nil
        space = nil
    }

    private var key: BrowserKey { .session(space.session) }

    private func browser() async throws -> (client: BrowserTestClient, instance: BrowserInstance) {
        let client = try await space.client()
        _ = try await client.ensure()
        return (client, try XCTUnwrap(host.instance(for: key)))
    }

    private func install(_ client: BrowserTestClient, _ instance: BrowserInstance) async throws -> BrowserWorkspace.Grant {
        let grant = try space.grant(key, instance: instance.id.uuidString, granted: ["allowed.example.com"])
        let response = try await client.call("install_grant", args: #"{"grant_id":\#(grant.id),"cookies":[]}"#)
        XCTAssertNil(response.error)
        return grant
    }

    // MARK: - The session, the chat, the switch

    /// F3. Here the app sees its own write, with no check asked for.
    func testSessionEndEndsGrant() async throws {
        let (client, instance) = try await browser()
        let grant = try await install(client, instance)
        let pending = try space.grant(key, instance: instance.id.uuidString)
        try space.execute("DELETE FROM terminal_sessions WHERE id = \(space.session)")
        await eventually("the browser closed") { host.instance(for: key) == nil }
        XCTAssertEqual(instance.closed?.code, .closed)
        try await eventually("the grants ended") { try space.endedAt(pending.id) != nil && space.endedAt(grant.id) != nil }
        XCTAssertEqual(try space.string("SELECT status FROM owner_asks WHERE id = \(XCTUnwrap(pending.ask))"), "withdrawn")
        let response = try await client.call("ensure")
        XCTAssertEqual(response.error?.code, .unknownKey)
    }

    func testSessionBeingDeletedCounts() async throws {
        let (_, instance) = try await browser()
        try space.execute("UPDATE terminal_sessions SET delete_requested_at = '2026-12-18T10:00:00Z'")
        await host.recheck()
        XCTAssertEqual(instance.closed?.code, .closed)
    }

    func testDeletedChatEndsGrant() async throws {
        let chat = try space.chat()
        let client = try await space.client(.chat(chat), cwd: space.ownFolder(chat: chat))
        let grant = try space.grant(.chat(chat), instance: try await client.ensure())
        try space.execute("DELETE FROM chat_conversations WHERE id = \(chat)")
        await host.recheck()
        XCTAssertNil(host.instance(for: .chat(chat)))
        XCTAssertNotNil(try space.endedAt(grant.id))
        XCTAssertEqual(try space.string("SELECT status FROM agent_actions WHERE id = \(XCTUnwrap(grant.action))"), "failed")
    }

    /// Deleting the workbench takes the grant's row along: its folder still goes.
    func testDeletedWorkbenchRemovesTheFolder() async throws {
        let (client, instance) = try await browser()
        let grant = try await install(client, instance)
        XCTAssertTrue(FileManager.default.fileExists(atPath: space.folders.path(grant.id)))
        try space.execute("DELETE FROM projects")
        XCTAssertEqual(try space.string("SELECT count(*) FROM browser_grants"), "0")
        await host.recheck()
        XCTAssertNotNil(instance.closed)
        XCTAssertFalse(FileManager.default.fileExists(atPath: space.folders.path(grant.id)))
    }

    /// F11.
    func testSwitchOffClosesInstances() async throws {
        let (client, instance) = try await browser()
        let grant = try space.grant(key, instance: instance.id.uuidString)
        let chat = try space.chat()
        let other = try await space.client(.chat(chat), cwd: space.ownFolder(chat: chat))
        let card = try space.grant(.chat(chat), instance: try await other.ensure())
        async let running = client.call("act", id: 5)
        await eventually("the call runs") { gate.arrived == 1 }

        try space.execute("UPDATE projects SET agent_browser = 0")
        await host.recheck()
        let response = try await running
        XCTAssertEqual(response.error?.code, .off)
        XCTAssertNil(host.instance(for: key))
        XCTAssertNotNil(try space.endedAt(grant.id))
        XCTAssertNotNil(host.instance(for: .chat(chat)), "the workbench's switch is not the chats'")
        XCTAssertNil(try space.endedAt(card.id))

        try space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        await host.recheck()
        XCTAssertNil(host.instance(for: .chat(chat)))
        XCTAssertNotNil(try space.endedAt(card.id))
    }

    /// A write of another process reaches the app through the tick only.
    func testTickSeesOtherProcessesWrites() async throws {
        host.stop()
        host = space.host { $0.timing = .init(busy: .milliseconds(20), idle: .milliseconds(20)) }
        try host.start()
        await host.started()
        let (_, instance) = try await browser()
        let outside = try DatabaseQueue(path: space.dbPath)
        try await outside.write { try $0.execute(sql: "UPDATE projects SET agent_browser = 0") }
        await eventually("the browser closed") { instance.closed?.code == .off }
    }

    /// A read that fails closes nothing.
    func testFailedReadKeepsTheBrowser() async throws {
        let (_, instance) = try await browser()
        try space.execute("ALTER TABLE terminal_sessions RENAME TO gone_sessions")
        await host.recheck()
        XCTAssertNil(instance.closed)
        XCTAssertTrue(host.instance(for: key) === instance)
    }

    // MARK: - Crashes

    /// F4: the first crash opens the last page of the grant again.
    func testCrashOnceReloads() async throws {
        let (client, instance) = try await browser()
        let grant = try await install(client, instance)
        var reloaded: [String] = []
        instance.reload = { reloaded.append($0.absoluteString) }
        instance.didShow(URL(string: "https://docs.allowed.example.com/a"))
        instance.didShow(URL(string: "https://other.example.net/b"))
        instance.didShow(URL(string: "about:blank"))
        instance.webView.navigationDelegate?.webViewWebContentProcessDidTerminate?(instance.webView)
        XCTAssertEqual(reloaded, ["https://docs.allowed.example.com/a"])
        XCTAssertNil(instance.closed)
        XCTAssertNil(try space.endedAt(grant.id))

        space.now += 61
        instance.webContentProcessDidTerminate()
        XCTAssertEqual(reloaded.count, 2, "more than a minute later it is a first crash again")
        XCTAssertNil(instance.closed)
    }

    func testCrashOnTheStartPageReloadsNothing() async throws {
        let (_, instance) = try await browser()
        instance.reload = { XCTFail("reloaded \($0)") }
        instance.webContentProcessDidTerminate()
        XCTAssertNil(instance.closed)
    }

    func testCrashTwiceEnds() async throws {
        let (client, instance) = try await browser()
        let grant = try await install(client, instance)
        async let running = client.call("act", id: 5)
        await eventually("the call runs") { gate.arrived == 1 }
        instance.webContentProcessDidTerminate()
        space.now += 60
        instance.webContentProcessDidTerminate()
        let response = try await running
        XCTAssertEqual(response.error?.code, .crashed)
        XCTAssertNil(host.instance(for: key))
        try await eventually("the grant ended") { try space.endedAt(grant.id) != nil }
        let next = try await client.call("act", id: 6)
        XCTAssertEqual(next.error?.code, .noGrant)
    }

    // MARK: - The popup and the question

    /// What a test holds of an open question and a popup over the page.
    private struct Open {
        let client: BrowserTestClient
        let instance: BrowserInstance
        let question: BrowserQuestion
        let popup: BrowserPopup
        /// The popup keeps it weakly.
        let boundary: BrowserBoundary
        /// The page under the popup.
        let page: BrowserWebView
    }

    /// A browser with a question open and, after the owner's take-over, a popup too.
    private func asked() async throws -> Open {
        let (client, instance) = try await browser()
        let grant = try await install(client, instance)
        let question = instance.ask("document.title", host: "allowed.example.com", grantID: grant.id)
        instance.wheel.takeOver()
        let boundary = BrowserBoundary(instance: instance)
        let popup = instance.openPopup(WKWebViewConfiguration(), boundary: boundary)
        XCTAssertTrue(instance.popup === popup)
        XCTAssertTrue(instance.question === question)
        let page = try XCTUnwrap(instance.webView as? BrowserWebView)
        XCTAssertTrue(page.isCovered)
        return Open(client: client, instance: instance, question: question, popup: popup, boundary: boundary, page: page)
    }

    private func assertBothEnded(_ open: Open, _ why: String, file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertNil(open.instance.popup, "\(why): the popup", file: file, line: line)
        XCTAssertTrue(open.popup.isClosed, "\(why): the popup's view", file: file, line: line)
        XCTAssertFalse(open.page.isCovered, "\(why): the page is uncovered", file: file, line: line)
        XCTAssertNil(open.instance.question, "\(why): the question", file: file, line: line)
        guard case .withdrawn = open.question.given else {
            return XCTFail("\(why): the question was \(String(describing: open.question.given))", file: file, line: line)
        }
    }

    /// Stop, a new grant and the window closing end both; the first crash and Give
    /// back end the popup and leave the question; a second crash withdraws it.
    func testEveryEndReachesPopupAndQuestion() async throws {
        let stopped = try await asked()
        await host.stopBrowser(key)
        assertBothEnded(stopped, "Stop")

        let regranted = try await asked()
        _ = try await install(regranted.client, regranted.instance)
        assertBothEnded(regranted, "a new grant")

        let closed = try await asked()
        closed.instance.close(.init(.closed, "the window closed"))
        assertBothEnded(closed, "the window closing")
        // The host still holds the closed browser; the next one is a new one.
        await host.stopBrowser(key)

        let crashed = try await asked()
        crashed.instance.reload = { _ in }
        crashed.instance.webContentProcessDidTerminate()
        XCTAssertNil(crashed.instance.popup, "the first crash ends the popup")
        XCTAssertTrue(crashed.popup.isClosed)
        XCTAssertFalse(crashed.page.isCovered, "the first crash uncovers the page")
        XCTAssertTrue(crashed.instance.question === crashed.question, "the first crash leaves the question")
        XCTAssertNil(crashed.question.given)

        let again = crashed.instance.openPopup(WKWebViewConfiguration(), boundary: crashed.boundary)
        crashed.instance.wheel.giveBack()
        XCTAssertNil(crashed.instance.popup, "Give back ends the popup")
        XCTAssertTrue(again.isClosed)
        XCTAssertFalse(crashed.page.isCovered, "Give back uncovers the page")
        XCTAssertTrue(crashed.instance.question === crashed.question, "Give back leaves the question")
        XCTAssertNil(crashed.question.given)

        space.now += 60
        crashed.instance.webContentProcessDidTerminate()
        assertBothEnded(crashed, "the second crash")
    }

    /// A press or a key in the popup gives the owner the wheel, as in the page.
    func testInputInThePopupTakesTheWheel() async throws {
        try WindowServerTestGate.skipIfAbsent()
        for input in ["press", "key"] {
            let (client, instance) = try await browser()
            _ = try await install(client, instance)
            let boundary = BrowserBoundary(instance: instance)
            let popup = instance.openPopup(WKWebViewConfiguration(), boundary: boundary)
            let window = NSWindow(
                contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: [.titled], backing: .buffered, defer: false
            )
            window.isReleasedWhenClosed = false
            defer { window.close() }
            popup.view.frame = window.contentView?.bounds ?? .zero
            window.contentView?.addSubview(popup.view)
            XCTAssertEqual(instance.wheel.holder, .agent)
            let event: NSEvent? = input == "press"
                ? NSEvent.mouseEvent(
                    with: .leftMouseDown, location: NSPoint(x: 20, y: 20), modifierFlags: [],
                    timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber, context: nil,
                    eventNumber: 0, clickCount: 1, pressure: 1
                )
                : NSEvent.keyEvent(
                    with: .keyDown, location: .zero, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                    windowNumber: window.windowNumber, context: nil, characters: "a", charactersIgnoringModifiers: "a",
                    isARepeat: false, keyCode: 0
                )
            let pressed = try XCTUnwrap(event)
            if input == "press" { popup.view.mouseDown(with: pressed) } else { popup.view.keyDown(with: pressed) }
            XCTAssertEqual(instance.wheel.holder, .owner, "a \(input) in the popup")
            await host.stopBrowser(key)
        }
    }

    /// While a sign-in window covers the page, the page has the keyboard no more and
    /// cannot take it back; the window does not take it either unless the owner clicks
    /// in it. Once it closes the page may have it again.
    func testPopupKeepsTheKeyboardOffTheCoveredPage() async throws {
        try WindowServerTestGate.skipIfAbsent()
        let (client, instance) = try await browser()
        _ = try await install(client, instance)
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: [.titled], backing: .buffered, defer: false
        )
        window.isReleasedWhenClosed = false
        defer { window.close() }
        let page = try XCTUnwrap(instance.webView as? BrowserWebView)
        page.frame = window.contentView?.bounds ?? .zero
        window.contentView?.addSubview(page)
        instance.wheel.takeOver()
        XCTAssertTrue(window.makeFirstResponder(page))
        XCTAssertTrue(page.hasKeyboard, "the owner types in the page")

        let popup = instance.openPopup(WKWebViewConfiguration(), boundary: BrowserBoundary(instance: instance))
        let view = try XCTUnwrap(popup.view as? BrowserWebView)
        XCTAssertFalse(view.mayTakeKeyboard)
        view.frame = window.contentView?.bounds ?? .zero
        window.contentView?.addSubview(view)
        XCTAssertFalse(page.hasKeyboard, "the covered page gave the keyboard up")
        XCTAssertFalse(view.hasKeyboard, "the window did not take it by itself")
        // The window takes the keyboard itself when the page refuses it.
        window.makeFirstResponder(page)
        XCTAssertFalse(page.hasKeyboard, "the covered page cannot take it back")
        XCTAssertFalse(page.acceptsFirstResponder)

        popup.close()
        XCTAssertTrue(page.acceptsFirstResponder)
        XCTAssertTrue(window.makeFirstResponder(page))
        XCTAssertTrue(page.hasKeyboard, "uncovered, the page may have it again")
    }

    // MARK: - The queue

    func testClosedBrowserRunsNothingMore() async throws {
        let (_, instance) = try await browser()
        var ran = 0
        let held = Task { try await instance.enqueue { await self.gate.pass() } }
        await eventually("the first call runs") { gate.arrived == 1 }
        let waiting = Task { try await instance.enqueue { ran += 1 } }
        for _ in 0..<5 { await Task.yield() }
        await host.stopBrowser(key)
        for task in [held, waiting] {
            let result = await task.result
            XCTAssertThrowsError(try result.get()) { XCTAssertEqual(($0 as? BrowserWire.Failure)?.code, .closed) }
        }
        gate.open()
        do {
            try await instance.enqueue { ran += 1 }
            XCTFail("a closed browser took a call")
        } catch {
            XCTAssertEqual((error as? BrowserWire.Failure)?.code, .closed)
        }
        XCTAssertEqual(ran, 0)
    }

    func testFailedCallDoesNotStopTheQueue() async throws {
        let (_, instance) = try await browser()
        do {
            try await instance.enqueue { throw BrowserWire.Failure(.failed, "x") }
            XCTFail("no error")
        } catch {
            XCTAssertEqual((error as? BrowserWire.Failure)?.code, .failed)
        }
        let value = try await instance.enqueue { 7 }
        XCTAssertEqual(value, 7)
    }

    // MARK: - The queue

    /// The running call ends first and takes up the next one before the
    /// cancelled caller is dropped from the queue.
    func testCancelledCallNeverRunsWhenItsTurnComes() async throws {
        let instance = BrowserInstance(key: key, clock: Date.init)
        let gate = BrowserGate()
        var ran: [Int] = []
        let running = Task { try await instance.enqueue { await gate.pass(); ran.append(1) } }
        await eventually("the first call runs") { gate.arrived == 1 }
        let cancelled = Task { try await instance.enqueue { ran.append(2) } }
        let next = Task { try await instance.enqueue { ran.append(3) } }
        // Both tasks started before this one, so both calls are queued after it.
        await Task { @MainActor in }.value

        // No await in between: the end of the first call comes before the drop.
        gate.open()
        cancelled.cancel()
        try await running.value
        do {
            try await cancelled.value
            XCTFail("the cancelled caller got a result")
        } catch {
            XCTAssertTrue(error is CancellationError, "\(error)")
        }
        try await next.value
        XCTAssertEqual(ran, [1, 3])
    }

}
