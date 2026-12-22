import AppKit
import SwiftUI
import ViewInspector
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// The panel of an agent browser (#3215, spec §13) over a real host: what it shows,
/// when it opens and what the owner's buttons do.
@MainActor
final class BrowserPanelModelTests: XCTestCase {
    private var made: [BoundaryFixture] = []

    private static let allowed = "http://allowed.example.com"

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
    }

    /// A browser and its panel.
    private func fixture(
        _ domains: [String] = [BoundaryFixture.allowed],
        chat: Bool = false
    ) async throws -> (BoundaryFixture, BrowserPanelModel) {
        let browser = try await BoundaryFixture(domains, chat: chat)
        made.append(browser)
        browser.host.commands.signinAddress = { URL(string: "http://\($0)/") }
        let panel = try XCTUnwrap(BrowserPanelCenter(host: browser.host).model(for: browser.key))
        return (browser, panel)
    }

    private func pageURL(_ panel: BrowserPanelModel) -> String? {
        guard case let .page(url, _) = panel.state else { return nil }
        return url.absoluteString
    }

    private func requests(_ browser: BoundaryFixture, _ path: String) -> Int {
        browser.proxy.requests.filter { $0 == "GET allowed.example.com\(path)" }.count
    }

    // MARK: - Opening

    func testPanelOpensOnceOnFirstOpen() async throws {
        let (browser, panel) = try await fixture()
        XCTAssertFalse(panel.isOpen)
        XCTAssertEqual(panel.state, .start)
        XCTAssertNil(BrowserChip.text(for: panel), "no page: no chip")

        try await browser.open(html: "<title>Invoices</title>One", at: "/one")
        await eventually("the panel opened") { panel.isOpen }
        XCTAssertTrue(panel.isInFront)
        XCTAssertEqual(panel.state, .page(url: try BoundaryFixture.url(Self.allowed + "/one"), title: "Invoices"))
        XCTAssertEqual(BrowserChip.text(for: panel), "🌐 browser")

        panel.close()
        try await browser.open(html: "Two", at: "/two")
        await eventually("the second page is there") { pageURL(panel) == Self.allowed + "/two" }
        XCTAssertFalse(panel.isOpen, "the owner closed it")
        XCTAssertEqual(BrowserChip.text(for: panel), "🌐 browser · allowed.example.com — open")

        panel.open()
        XCTAssertTrue(panel.isOpen && panel.isInFront)
    }

    /// An `open` that failed, or the grant alone, opens nothing.
    func testPanelStaysClosedWithoutAPage() async throws {
        let (browser, panel) = try await fixture()
        let answer = try await browser.command("open", ["url": "http://other.example.net/a"])
        XCTAssertNotNil(answer.error)
        XCTAssertFalse(panel.isOpen)
        XCTAssertFalse(panel.autoOpened)
    }

    /// The model was made after the page: the owner came to the session late.
    func testPanelMadeAfterThePageIsOpen() async throws {
        let browser = try await BoundaryFixture()
        made.append(browser)
        try await browser.open(html: "One")
        let panel = try XCTUnwrap(BrowserPanelCenter(host: browser.host).model(for: browser.key))
        XCTAssertTrue(panel.isOpen)
    }

    func testEachBrowserHasItsOwnPanel() throws {
        let space = try BrowserWorkspace()
        let host = space.host()
        defer { host.stop() }
        let center = BrowserPanelCenter(host: host)
        let one = try XCTUnwrap(center.model(for: .session(1)))
        XCTAssertTrue(center.model(for: .session(1)) === one)
        XCTAssertFalse(center.model(for: .chat(1)) === one)
        center.host = nil
        XCTAssertNil(center.model(for: .session(1)), "no browsers here: another app serves the workspace")
    }

    func testLookingAtAPanelMakesNone() throws {
        let space = try BrowserWorkspace()
        let host = space.host()
        defer { host.stop() }
        let center = BrowserPanelCenter(host: host)
        XCTAssertNil(center.existingModel(for: .chat(1)), "the live line only looks")
        XCTAssertNil(center.existingModel(for: .chat(1)))
        let made = try XCTUnwrap(center.model(for: .chat(1)))
        XCTAssertTrue(center.existingModel(for: .chat(1)) === made)
        center.host = nil
        XCTAssertNil(center.existingModel(for: .chat(1)))
    }

    // MARK: - Stop, the switch, the end

    func testStopEndsGrantAndShowsStart() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { panel.isOpen }
        let grant = try XCTUnwrap(browser.instance.grant?.id)
        XCTAssertNil(try browser.space.endedAt(grant))
        await panel.stop().value
        XCTAssertNotNil(try browser.space.endedAt(grant))
        XCTAssertEqual(panel.state, .start)
        XCTAssertNil(panel.browser)
        XCTAssertNil(panel.status)
        XCTAssertTrue(panel.isOpen, "the start page is in the panel")
        XCTAssertNil(panel.problem, "the owner's own Stop needs no word")
        XCTAssertNil(BrowserChip.text(for: panel))
        XCTAssertFalse(panel.go(to: Self.allowed), "no grant: no address")
    }

    /// The next browser of the same session opens the panel again.
    func testNextBrowserOpensThePanelAgain() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { panel.isOpen }
        await panel.stop().value
        panel.close()
        _ = try await browser.client.ensure()
        let next = try XCTUnwrap(browser.host.instance(for: browser.key))
        let id = try browser.space.grant(browser.key, instance: next.id.uuidString, granted: [BoundaryFixture.allowed]).id
        _ = try await browser.client.call("install_grant", args: #"{"grant_id":\#(id),"cookies":[]}"#)
        XCTAssertFalse(panel.isOpen)
        try await browser.open(html: "Two", at: "/two")
        await eventually("it opened for the new browser") { panel.isOpen && pageURL(panel) == Self.allowed + "/two" }
    }

    /// The switch goes off in the database, by another process: no toggle of this app.
    func testSwitchOffClosesInstances() async throws {
        for chat in [false, true] {
            let (browser, panel) = try await fixture(chat: chat)
            try await browser.open(html: "One")
            await eventually("the panel opened") { panel.isOpen }
            let grant = try XCTUnwrap(browser.instance.grant?.id)
            try browser.space.execute(chat
                ? "INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)" : "UPDATE projects SET agent_browser = 0")
            await browser.host.recheck()
            XCTAssertNotNil(browser.instance.closed)
            XCTAssertNotNil(try browser.space.endedAt(grant))
            await eventually("the panel closed") { !panel.isOpen }
            XCTAssertEqual(panel.state, .start)
            XCTAssertNil(BrowserChip.text(for: panel))
        }
    }

    /// S6 and decision 280: a chat in a workbench, or one with another context, has no browser.
    func testChatSwitchOnlyForUnboundChats() async throws {
        let space = try BrowserWorkspace()
        let host = space.host()
        defer { host.stop() }
        try host.start()
        let big = try space.chat()
        let bound = try space.chat(type: "project", context: "\(space.workbench)")
        func reply(_ chat: Int64) async throws -> String? {
            let client = try BrowserTestClient(space.socket)
            return await client.hello(.chat(chat), cwd: space.ownFolder(chat: chat))
        }
        var bigReply = try await reply(big)
        var boundReply = try await reply(bound)
        XCTAssertEqual(bigReply, #"{"ok":true}"#)
        XCTAssertNotEqual(boundReply, #"{"ok":true}"#)
        // The chats' switch is the big chat's; the workbench's is not.
        try space.execute("UPDATE projects SET agent_browser = 0")
        bigReply = try await reply(big)
        XCTAssertEqual(bigReply, #"{"ok":true}"#)
        try space.execute("UPDATE projects SET agent_browser = 1")
        try space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        bigReply = try await reply(big)
        boundReply = try await reply(bound)
        XCTAssertNotEqual(bigReply, #"{"ok":true}"#)
        XCTAssertNotEqual(boundReply, #"{"ok":true}"#)
    }

    /// The second crash within a minute closes the browser: the owner reads why.
    func testCrashedBrowserTellsWhy() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { panel.isOpen }
        let view = browser.view
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        await eventually("it is loaded again") { requests(browser, "/page") == 2 }
        XCTAssertNil(panel.problem)
        view.navigationDelegate?.webViewWebContentProcessDidTerminate?(view)
        await eventually("the browser was closed and the panel heard of it") { panel.browser == nil && panel.problem != nil }
        XCTAssertTrue(panel.isOpen)
        XCTAssertEqual(panel.state, .start)
        XCTAssertEqual(panel.problem, "The page crashed twice in a minute, so the browser was closed.")
    }

    /// The session's row is gone: nothing to show a panel for.
    func testPanelClosesWithItsSession() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { panel.isOpen }
        try browser.space.execute("DELETE FROM terminal_sessions WHERE id = \(browser.space.session)")
        await browser.host.recheck()
        await eventually("the panel closed") { !panel.isOpen }
    }

    /// The app quits or another takes the workspace: buttons pressed then do nothing.
    func testStoppedHostLeavesNoLiveButtons() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { panel.isOpen }
        browser.host.stop()
        XCTAssertNil(panel.browser)
        XCTAssertEqual(panel.state, .start)
        panel.back()
        panel.reload()
        panel.takeOver()
        XCTAssertFalse(panel.go(to: Self.allowed))
        await panel.stop().value
    }

    // MARK: - Moving

    func testBackForwardReloadTakeWheel() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One", at: "/one")
        try await browser.open(html: "Two", at: "/two")
        XCTAssertTrue(panel.canGoBack)
        XCTAssertFalse(panel.canGoForward)
        XCTAssertEqual(panel.status, .agent)

        panel.back()
        XCTAssertEqual(panel.status, .owner)
        await browser.shown(Self.allowed + "/one")
        await eventually("forward is there") { panel.canGoForward }

        panel.giveBack()
        XCTAssertEqual(panel.status, .agent)
        panel.forward()
        XCTAssertEqual(panel.status, .owner)
        await browser.shown(Self.allowed + "/two")

        panel.giveBack()
        let before = requests(browser, "/two")
        panel.reload()
        XCTAssertEqual(panel.status, .owner)
        await eventually("it was asked for again") { requests(browser, "/two") == before + 1 }

        panel.giveBack()
        XCTAssertTrue(panel.go(to: Self.allowed + "/one"))
        XCTAssertEqual(panel.status, .owner)
        await browser.shown(Self.allowed + "/one")
    }

    /// The owner may go where he likes; the agent has nothing of it.
    func testTypedForeignAddressOpensForTheOwner() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        browser.proxy.serve(BoundaryFixture.foreign + "/in", .html("Other"))
        XCTAssertTrue(panel.go(to: BoundaryFixture.foreignPage))
        await eventually("the page is there") { pageURL(panel) == BoundaryFixture.foreignPage }
        XCTAssertEqual(panel.status, .owner)
        XCTAssertEqual(panel.address?.absoluteString, BoundaryFixture.foreignPage)
        let read = try await browser.command("read")
        XCTAssertEqual(read.error?.code, .ownerWheel, read.line)

        panel.giveBack()
        await eventually("the panel says so") { panel.state == .closed(host: BoundaryFixture.foreign) }
        try await browser.assertClosed()
    }

    /// Addresses of this Mac or its network, and what is no site at all.
    func testTypedClosedAddressIsBlocked() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        for (text, host) in [("http://192.0.2.7/a", "192.0.2.7"), ("http://nas.local/a", "nas.local")] {
            XCTAssertTrue(panel.go(to: text))
            await eventually("the blocked page is there") { panel.state == .blocked(host) }
            try await browser.settleBlocked(host)
            XCTAssertEqual(panel.state, .blocked(host))
            browser.assertNotContacted(host)
        }
    }

    func testReloadOfAForeignPageStaysForTheOwner() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        try await browser.visitForeign()
        let visits = { browser.proxy.requests.filter { $0 == "GET \(BoundaryFixture.foreign)/in" }.count }
        let before = visits()
        panel.reload()
        await eventually("it was asked for again") { visits() == before + 1 }
        await browser.shown(BoundaryFixture.foreignPage)
        XCTAssertEqual(panel.status, .owner)
        XCTAssertNil(try browser.boundary.blockedURL)
    }

    func testAddressesTyped() {
        let good = [
            "example.com": "https://example.com", " https://example.com/a?b=c ": "https://example.com/a?b=c",
            "http://example.com": "http://example.com", "example.com:8443/x": "https://example.com:8443/x"
        ]
        for (text, url) in good {
            XCTAssertEqual(BrowserPanelModel.address(from: text)?.absoluteString, url, text)
        }
        for text in ["", "   ", "two words", "file:///etc/hosts", "javascript:alert(1)//x", "ftp://example.com", "https://",
                     "https://name:secret@example.com/", "data://text/html,x"] {
            XCTAssertNil(BrowserPanelModel.address(from: text), text)
        }
    }

    /// A refused text changes nothing: the wheel stays and nothing loads.
    func testRefusedTextTakesNoWheel() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        XCTAssertFalse(panel.go(to: "file:///etc/hosts"))
        XCTAssertEqual(panel.status, .agent)
        XCTAssertEqual(pageURL(panel), Self.allowed + "/page")
    }

    /// An address nobody answers at: the panel says so, the former page stays.
    func testFailedLoadIsTold() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        browser.proxy.stop()
        XCTAssertTrue(panel.go(to: Self.allowed + "/two"))
        await eventually("the failure is told") { panel.problem?.hasPrefix("The page did not open: ") == true }
        XCTAssertFalse(panel.isLoading)
    }

    func testLastClickMarkerClearedOnNavigation() async throws {
        try WindowServerTestGate.skipIfAbsent()
        let (browser, panel) = try await fixture()
        let window = browser.window()
        defer { window.contentView = nil }
        try await browser.open(html: "<button onclick='1'>Order</button>")
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertNil(answer.error)
        let act = try XCTUnwrap(panel.lastAct)
        XCTAssertEqual(act.label, "click o1")
        XCTAssertTrue(BrowserActMarker.fits(act, act.size))
        XCTAssertFalse(BrowserActMarker.fits(act, CGSize(width: act.size.width + 40, height: act.size.height)),
                       "another size: the point is beside what was clicked")
        try await browser.open(html: "Two", at: "/two")
        XCTAssertNil(panel.lastAct)
    }

    // MARK: - The lines

    func testGrantLine() async throws {
        let (browser, panel) = try await fixture()
        await eventually("the cookies are read") { panel.grantLine == "The agent works on: allowed.example.com · cookies: none" }
        panel.takeOver()
        XCTAssertEqual(panel.grantLine, "The agent works on: allowed.example.com")
        await panel.stop().value
        XCTAssertNil(panel.grantLine)
        withExtendedLifetime(browser) {}
    }

    private static let agentLine = "● The agent is using the browser"
    private static let waitsLine = "✋ You are using the browser · the agent waits"
    private static let hiddenLine = "✋ You are using the browser · hidden from the agent"
    private static let scriptLine = "An agent's script ran on this page · reload it before you type a password"

    /// On a page outside the grant the owner is told the agent sees none of it.
    func testForeignPageStatusLine() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        XCTAssertEqual(panel.statusLines, [Self.agentLine])
        panel.takeOver()
        XCTAssertEqual(panel.statusLines, [Self.waitsLine])
        try await browser.visitForeign()
        await eventually("the line says so") { panel.statusLines == [Self.hiddenLine] }
        // A script of the agent's still running when the foreign page came: its
        // warning goes under the line of who uses the browser.
        let pages = try browser.boundary.scriptBegins()
        XCTAssertEqual(panel.statusLines, [Self.hiddenLine, Self.scriptLine])
        try browser.boundary.scriptEnds(pages)
        panel.giveBack()
        await eventually("the agent has it again") { panel.statusLines == [Self.agentLine] }
    }

    /// F18: a script of the agent's may have left something behind on the page.
    func testPanelWarnsOfAScriptUntilANewDocument() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        let ran = try await browser.command("eval", ["js": "document.title = 'touched'; return 1"])
        XCTAssertNil(ran.error, ran.line)
        XCTAssertEqual(panel.statusLines, [Self.agentLine], "only with the owner's wheel")
        panel.takeOver()
        XCTAssertEqual(panel.statusLines, [Self.waitsLine, Self.scriptLine])
        panel.reload()
        await eventually("a new document has no warning") { panel.statusLines == [Self.waitsLine] }
    }

    /// A question waits: the chip gets a dot, and the panel does not open by itself.
    func testChipDotWhileAsked() async throws {
        let (browser, panel) = try await fixture()
        browser.host.commands.asked = { _ in }
        try await browser.open(html: "One")
        await eventually("the panel opened") { panel.isOpen }
        panel.close()
        XCTAssertFalse(BrowserChip.hasQuestion(panel))
        XCTAssertThrowsError(try BrowserChip(model: panel).inspect().find(ViewType.Shape.self) {
            try $0.accessibilityLabel().string() == "A script waits for your answer"
        })

        let grant = try XCTUnwrap(browser.instance.grant)
        let question = browser.instance.ask("document.title", host: BoundaryFixture.allowed, grantID: grant.id)
        XCTAssertTrue(BrowserChip.hasQuestion(panel))
        XCTAssertNoThrow(try BrowserChip(model: panel).inspect().find(ViewType.Shape.self) {
            try $0.accessibilityLabel().string() == "A script waits for your answer"
        })
        XCTAssertFalse(panel.isOpen)

        question.give(.doNotRun)
        XCTAssertFalse(BrowserChip.hasQuestion(panel))
    }

    // MARK: - Signing in

    /// A sign-in waits for the owner before its page is there: the chip leads to it.
    func testChipOfASigninWithoutAPage() async throws {
        let (browser, panel) = try await fixture()
        browser.proxy.serve("allowed.example.com/", .init(body: "Sign in", held: true))
        let answer = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        XCTAssertNil(answer.error)
        XCTAssertFalse(panel.hasPage)
        XCTAssertFalse(panel.isOpen)
        XCTAssertEqual(BrowserChip.text(for: panel), "🌐 sign-in · allowed.example.com — open")
        browser.proxy.release()
    }

    func testBlockedPageSaysWhatMayOpen() {
        let page = BrowserBoundary.blockedPage("other.example.net")
        XCTAssertTrue(page.contains("This browser opens only the sites you allowed, and this one is not among them."), page)
    }

    /// The agent that the answer wakes finds no page of the owner's.
    func testSigninIsAnsweredOnceItsPageIsClosed() async throws {
        let (browser, panel) = try await fixture()
        try await browser.signinSentToForeign()
        let boundary = try browser.boundary
        var closed: [URL?] = []
        panel.answer = { _, _ in
            closed.append(boundary.closedURL)
            return nil
        }
        await panel.signinDone()?.value
        XCTAssertEqual(closed.map { $0?.absoluteString }, [BoundaryFixture.foreignPage])
        try await browser.assertClosed()
    }

    /// The row of a sign-in and both its ends.
    func testSigninRowDoneAndCancel() async throws {
        for isDone in [true, false] {
            let (browser, panel) = try await fixture()
            browser.proxy.serve("allowed.example.com/", .html("Sign in"))
            let answer = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
            XCTAssertNil(answer.error)
            XCTAssertEqual(panel.status, .signin("allowed.example.com"))
            XCTAssertEqual(panel.grantLine, "The agent works on: allowed.example.com")
            await browser.shown(Self.allowed + "/")
            XCTAssertEqual(BrowserChip.text(for: panel)?.hasPrefix("🌐 sign-in"), true)
            let before = requests(browser, "/")
            panel.loadSigninAgain()
            await eventually("asked for again") { requests(browser, "/") == before + 1 }
            await (isDone ? panel.signinDone() : panel.signinCancel())?.value
            XCTAssertEqual(browser.instance.signin?.state, isDone ? .done : .cancelled)
            XCTAssertNotEqual(panel.status, .signin("allowed.example.com"))
            XCTAssertNil(panel.problem)
        }
    }
}

private extension BoundaryFixture {
    /// The blocked page is there and nothing more comes.
    func settleBlocked(_ host: String = other, line: UInt = #line) async throws {
        try await assertBlocked(host, line: line)
        try await Task.sleep(for: .milliseconds(200))
    }
}
