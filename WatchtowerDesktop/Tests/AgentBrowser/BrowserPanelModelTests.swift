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
    private static let signin = "login.example.net"

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
    }

    /// A browser and its panel.
    private func fixture(
        _ domains: [String] = [BoundaryFixture.allowed],
        chat: Bool = false,
        kept: (@MainActor (String) async -> Void)? = nil
    ) async throws -> (BoundaryFixture, BrowserPanelModel) {
        let browser = try await BoundaryFixture(domains, chat: chat, kept: kept)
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
        XCTAssertNil(panel.allow())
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

    /// A typed address outside the grant is offered to the owner, who typed it himself:
    /// no page sent him there, and the prompt does not say one did.
    func testTypedAddressOutsideTheGrantIsOffered() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        browser.proxy.serve("other.example.net/a", .html("Other"))
        XCTAssertTrue(panel.go(to: "http://other.example.net/a"))
        await eventually("the offer is there") { panel.state == .signinPrompt(from: "", host: "other.example.net") }
        XCTAssertEqual(panel.address?.absoluteString, "http://other.example.net/a")
        let prompt = BrowserPanelView(model: panel, title: "", onClose: {}, expand: { EmptyView() })
        XCTAssertNoThrow(try prompt.inspect().find(text: "other.example.net is not among the sites this browser may open."))
        XCTAssertThrowsError(try prompt.inspect().find(ViewType.Text.self) { try $0.string().contains("sends the sign-in") })
        browser.assertNotContacted()

        panel.notNow()
        XCTAssertEqual(panel.state, .blocked("other.example.net"))
        // Said "not now": a reload is refused again and does not ask him again.
        panel.reload()
        try await browser.settleBlocked()
        XCTAssertEqual(panel.state, .blocked("other.example.net"))
        browser.assertNotContacted()

        XCTAssertTrue(panel.go(to: "http://other.example.net/a"))
        await eventually("typed again: offered again") { panel.state == .signinPrompt(from: "", host: "other.example.net") }
        await panel.allow()?.value
        await eventually("the page is there") { pageURL(panel) == "http://other.example.net/a" }
    }

    /// What cannot be allowed is never offered, typed or not.
    func testTypedAddressThatCannotBeAllowedIsBlocked() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "One")
        for (text, host) in [("http://192.0.2.7/a", "192.0.2.7"), ("http://co.uk/a", "co.uk")] {
            XCTAssertTrue(panel.go(to: text))
            await eventually("the blocked page is there") { panel.state == .blocked(host) }
            try await browser.settleBlocked(host)
            XCTAssertEqual(panel.state, .blocked(host))
        }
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
        await eventually("the cookies are read") { panel.grantLine == "Allowed: allowed.example.com · cookies: none" }
        panel.takeOver()
        XCTAssertEqual(panel.grantLine, "Allowed: allowed.example.com · a link outside it stays blank")
        await panel.stop().value
        XCTAssertNil(panel.grantLine)
        withExtendedLifetime(browser) {}
    }

    // MARK: - Signing in

    /// The owner opened a page that sends him on to a sign-in host.
    private func offered(_ kept: (@MainActor (String) async -> Void)? = nil) async throws -> (BoundaryFixture, BrowserPanelModel) {
        let (browser, panel) = try await fixture(kept: kept)
        try await browser.open(html: "One")
        browser.proxy.serve("allowed.example.com/r", .redirect("http://\(Self.signin)/sso"))
        browser.proxy.serve("\(Self.signin)/sso", .html("Sign in"))
        XCTAssertTrue(panel.go(to: Self.allowed + "/r"))
        await eventually("the offer is there") { panel.state == .signinPrompt(from: "allowed.example.com", host: Self.signin) }
        return (browser, panel)
    }

    /// The same while a sign-in the agent asked for is open.
    private func signinOffered(_ kept: (@MainActor (String) async -> Void)? = nil) async throws -> (BoundaryFixture, BrowserPanelModel) {
        let (browser, panel) = try await fixture(kept: kept)
        browser.proxy.serve("allowed.example.com/", .html("Sign in"))
        let answer = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        XCTAssertNil(answer.error)
        await browser.shown(Self.allowed + "/")
        browser.proxy.serve("allowed.example.com/r", .redirect("http://\(Self.signin)/sso"))
        XCTAssertTrue(panel.go(to: Self.allowed + "/r"))
        await eventually("the offer is there") { panel.state == .signinPrompt(from: "allowed.example.com", host: Self.signin) }
        try await browser.settleBlocked(Self.signin)
        return (browser, panel)
    }

    func testSigninPromptAllowAndNotNow() async throws {
        let (refused, refusing) = try await offered()
        refusing.notNow()
        await eventually("the blocked page is there") { refusing.state == .blocked(Self.signin) }
        XCTAssertEqual(try refused.boundary.signinHosts, [])
        refused.assertNotContacted(Self.signin)
        // Said "not now": a reload asks for that address again and shows the same page, not the offer.
        refusing.reload()
        await eventually("still the blocked page") { refusing.state == .blocked(Self.signin) }

        let (browser, panel) = try await offered()
        try await browser.settleBlocked(Self.signin)
        XCTAssertEqual(BrowserChip.text(for: panel), "🌐 sign-in")
        await panel.allow()?.value
        XCTAssertNil(panel.allowFailure)
        XCTAssertFalse(panel.isAllowing)
        await eventually("the sign-in page is there") { pageURL(panel) == "http://\(Self.signin)/sso" }
        XCTAssertEqual(try browser.boundary.signinHosts, [Self.signin])
        XCTAssertEqual(
            try browser.space.string("SELECT signin_domains FROM browser_grants"), #"["\#(Self.signin)"]"#
        )
        XCTAssertEqual(panel.status, .owner)
    }

    /// A second press, and a Stop, while the first one is under way.
    func testStopDuringAllowAllowsNothing() async throws {
        let gate = BrowserGate()
        let (browser, panel) = try await offered { _ in await gate.pass() }
        let allowing = try XCTUnwrap(panel.allow())
        XCTAssertTrue(panel.isAllowing)
        XCTAssertNil(panel.allow(), "one at a time")
        let grant = try XCTUnwrap(browser.instance.grant?.id)
        let stopping = panel.stop()
        gate.open()
        await allowing.value
        await stopping.value
        XCTAssertNotNil(try browser.space.endedAt(grant))
        XCTAssertNil(panel.browser)
        XCTAssertEqual(panel.state, .start)
        XCTAssertFalse(panel.isAllowing)
        browser.assertNotContacted(Self.signin)
    }

    /// The grant ended behind the panel's back: Allow says so and writes nothing.
    func testAllowOnAnEndedGrantTellsWhy() async throws {
        let (browser, panel) = try await offered()
        try browser.space.execute("UPDATE browser_grants SET ended_at = '2026-12-18T11:00:00.000000000Z'")
        await panel.allow()?.value
        XCTAssertEqual(panel.allowFailure, "This browser's access has ended, so the host was not allowed.")
        XCTAssertFalse(panel.isAllowing)
        XCTAssertEqual(try browser.space.string("SELECT signin_domains FROM browser_grants"), "")
        browser.assertNotContacted(Self.signin)
    }

    /// Opening the host starts a page a script of the agent touched once more. That
    /// load is not the sign-in page, which still has to come.
    func testAllowGoesOnAfterThePageStartsAnew() async throws {
        let gate = BrowserGate()
        let (browser, panel) = try await offered { _ in await gate.pass() }
        let allowing = try XCTUnwrap(panel.allow())
        let boundary = try browser.boundary
        browser.proxy.serve("allowed.example.com/else", .html("Elsewhere"))
        boundary.load(try BoundaryFixture.url(Self.allowed + "/else"), for: .page)
        await browser.shown(Self.allowed + "/else")
        boundary.scriptEnds(boundary.scriptBegins())
        XCTAssertTrue(boundary.isAgentTouched)
        gate.open()
        await allowing.value
        await eventually("the sign-in page is there") { pageURL(panel) == "http://\(Self.signin)/sso" }
    }

    /// The owner went elsewhere while Allow waited: it does not take him back.
    func testAllowDoesNotTakeTheOwnerBack() async throws {
        let gate = BrowserGate()
        let (browser, panel) = try await offered { _ in await gate.pass() }
        let allowing = try XCTUnwrap(panel.allow())
        browser.proxy.serve("allowed.example.com/else", .html("Elsewhere"))
        XCTAssertTrue(panel.go(to: Self.allowed + "/else"))
        await browser.shown(Self.allowed + "/else")
        gate.open()
        await allowing.value
        try await browser.settle()
        XCTAssertEqual(pageURL(panel), Self.allowed + "/else")
    }

    /// Reload on the blocked page that carries the offer: the same offer, from the same page.
    func testReloadKeepsWhoSentTheOwner() async throws {
        let (browser, panel) = try await offered()
        try await browser.settleBlocked(Self.signin)
        let shows = browser.instance.facts.shows
        panel.reload()
        await eventually("the blocked page came again") { browser.instance.facts.shows > shows }
        XCTAssertEqual(panel.state, .signinPrompt(from: "allowed.example.com", host: Self.signin))
    }

    /// The owner gave the browser back while Allow was under way: the host is allowed, and
    /// nothing loads in the agent's turn.
    func testAllowLoadsNothingOnceTheAgentHasTheWheel() async throws {
        let gate = BrowserGate()
        let (browser, panel) = try await offered { _ in await gate.pass() }
        try await browser.settleBlocked(Self.signin)
        let allowing = try XCTUnwrap(panel.allow())
        panel.giveBack()
        try await browser.settleBlocked(Self.signin)
        let begun = browser.instance.facts.shows
        gate.open()
        await allowing.value
        try await browser.settleBlocked(Self.signin)
        XCTAssertEqual(browser.instance.facts.shows, begun, "the page was loaded again in the agent's turn")
        XCTAssertEqual(try browser.boundary.signinHosts, [Self.signin])
        XCTAssertEqual(panel.status, .agent)
        XCTAssertEqual(panel.state, .blocked(Self.signin), "he answered the offer")
        browser.assertNotContacted(Self.signin)
    }

    /// The same with Done, which gives the browser back as well.
    func testAllowLoadsNothingAfterDone() async throws {
        let gate = BrowserGate()
        let (browser, panel) = try await signinOffered { _ in await gate.pass() }
        let allowing = try XCTUnwrap(panel.allow())
        await panel.signinDone()?.value
        try await browser.settleBlocked(Self.signin)
        let begun = browser.instance.facts.shows
        gate.open()
        await allowing.value
        try await browser.settleBlocked(Self.signin)
        XCTAssertEqual(browser.instance.facts.shows, begun, "the page was loaded again in the agent's turn")
        XCTAssertEqual(panel.state, .blocked(Self.signin))
        browser.assertNotContacted(Self.signin)
    }

    /// Done, and then the wheel again: the offer was of the sign-in that is over.
    func testAllowLoadsNothingAfterDoneAndTakeOver() async throws {
        let gate = BrowserGate()
        let (browser, panel) = try await signinOffered { _ in await gate.pass() }
        let allowing = try XCTUnwrap(panel.allow())
        await panel.signinDone()?.value
        try await browser.settleBlocked(Self.signin)
        panel.takeOver()
        XCTAssertEqual(panel.status, .owner)
        let begun = browser.instance.facts.shows
        gate.open()
        await allowing.value
        try await browser.settleBlocked(Self.signin)
        XCTAssertEqual(browser.instance.facts.shows, begun, "the offer of a sign-in that is over was opened")
        XCTAssertEqual(try browser.boundary.signinHosts, [Self.signin])
        browser.assertNotContacted(Self.signin)
    }

    /// Allow has kept the host and waits for the agent's command when the sign-in ends. The
    /// wheel taken again opens the hosts, and nothing of the offer.
    func testTakeOverAfterASigninOpensNothingOfItsOffer() async throws {
        for end in ["done", "cancel", "withdrawn"] {
            let gate = BrowserGate()
            let (browser, panel) = try await signinOffered()
            let command = Task { try await browser.instance.enqueue { await gate.pass() } }
            await eventually("the command runs") { gate.arrived == 1 }
            let allowing = try XCTUnwrap(panel.allow())
            await eventually("the host is kept") { (try? browser.boundary.signinHosts) == [Self.signin] }
            switch end {
            case "done": await panel.signinDone()?.value
            case "cancel": await panel.signinCancel()?.value
            default:
                try await browser.instance.forgetSignin()
                panel.giveBack()
            }
            try await browser.settleBlocked(Self.signin)
            panel.takeOver()
            XCTAssertEqual(panel.status, .owner, end)
            gate.open()
            try await command.value
            await allowing.value
            XCTAssertNil(panel.allowFailure, end)
            XCTAssertTrue(try browser.boundary.signinOpen, end)
            try await browser.settleBlocked(Self.signin)
            browser.assertNotContacted(Self.signin)
        }
    }

    /// One of no sign-in stays: the wheel taken again goes where the owner wanted.
    func testTakeOverOpensAnOfferOfNoSignin() async throws {
        let gate = BrowserGate()
        let (browser, panel) = try await offered()
        try await browser.settleBlocked(Self.signin)
        let command = Task { try await browser.instance.enqueue { await gate.pass() } }
        await eventually("the command runs") { gate.arrived == 1 }
        let allowing = try XCTUnwrap(panel.allow())
        await eventually("the host is kept") { (try? browser.boundary.signinHosts) == [Self.signin] }
        panel.giveBack()
        panel.takeOver()
        gate.open()
        try await command.value
        await allowing.value
        await eventually("the sign-in page is there") { pageURL(panel) == "http://\(Self.signin)/sso" }
    }

    /// The owner followed a link of the page while Allow waited: that counts as going
    /// elsewhere as much as the panel's own buttons do.
    func testAllowDoesNotTakeTheOwnerBackFromALink() async throws {
        for isWindow in [false, true] {
            let gate = BrowserGate()
            let (browser, panel) = try await fixture { _ in await gate.pass() }
            try await browser.open(html: "One", at: "/one")
            browser.proxy.serve("\(Self.signin)/sso", .html("Sign in"))
            browser.proxy.serve("allowed.example.com/else", .html("Elsewhere"))
            panel.takeOver()
            // The page stays behind an offer for a new window.
            try browser.boundary.ownerGestureAt = browser.space.now
            try await browser.popup("http://\(Self.signin)/sso")
            await eventually("the offer is there") { panel.state == .signinPrompt(from: "allowed.example.com", host: Self.signin) }
            let allowing = try XCTUnwrap(panel.allow())
            try browser.boundary.ownerGestureAt = browser.space.now
            if isWindow { try await browser.popup("/else") } else { try await browser.run("location.href = '/else'") }
            await browser.shown(Self.allowed + "/else")
            gate.open()
            await allowing.value
            try await browser.settle()
            XCTAssertEqual(pageURL(panel), Self.allowed + "/else")
        }
    }

    /// He clicked on another part of the page, which is as much of a move: Allow does not
    /// take the page he is reading away. What a script does to the address is no move.
    func testAllowDoesNotTakeTheOwnerBackFromAPartOfThePage() async throws {
        for isOwners in [true, false] {
            let gate = BrowserGate()
            let (browser, panel) = try await fixture { _ in await gate.pass() }
            try await browser.open(html: "<a id=a href='#part'>Part</a><p id=part>Text</p>", at: "/one")
            browser.proxy.serve("\(Self.signin)/sso", .html("Sign in"))
            panel.takeOver()
            try browser.boundary.ownerGestureAt = browser.space.now
            try await browser.popup("http://\(Self.signin)/sso")
            await eventually("the offer is there") { panel.state == .signinPrompt(from: "allowed.example.com", host: Self.signin) }
            let allowing = try XCTUnwrap(panel.allow())
            let before = try browser.boundary.ownerMoves
            if isOwners { try browser.boundary.ownerGestureAt = browser.space.now }
            try await browser.run(isOwners ? "document.getElementById('a').click()" : "location.hash = 'part'")
            await eventually("the part is there") { browser.view.url?.fragment() == "part" }
            XCTAssertEqual(try browser.boundary.ownerMoves, before + (isOwners ? 1 : 0))
            gate.open()
            await allowing.value
            XCTAssertNil(panel.allowFailure)
            if isOwners {
                try await browser.settle()
                XCTAssertEqual(pageURL(panel), Self.allowed + "/one#part")
                browser.assertNotContacted(Self.signin)
            } else {
                await eventually("the offered page is there") { pageURL(panel) == "http://\(Self.signin)/sso" }
            }
        }
    }

    /// A script that changes the address right after the owner's click is none of his moves.
    func testScriptInThePageIsNoMoveOfTheOwners() async throws {
        let (browser, panel) = try await fixture()
        try await browser.open(html: "<p id=part>Text</p>", at: "/one")
        panel.takeOver()
        let before = try browser.boundary.ownerMoves
        try browser.boundary.ownerGestureAt = browser.space.now
        try await browser.run("location.hash = 'part'")
        await eventually("the part is there") { browser.view.url?.fragment() == "part" }
        XCTAssertEqual(try browser.boundary.ownerMoves, before)
    }

    /// The sign-in page itself sends him on to a host he has not allowed yet (spec §7.2).
    func testSigninSentToANewHostIsOffered() async throws {
        enum Answer: CaseIterable { case allow, notNow, cancel, done }
        for answer in Answer.allCases {
            let (browser, panel) = try await fixture()
            browser.proxy.serve("allowed.example.com/", .redirect("http://\(Self.signin)/sso"))
            browser.proxy.serve("\(Self.signin)/sso", .html("Sign in"))
            let opened = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
            XCTAssertNil(opened.error)
            await eventually("the offer is there") { panel.state == .signinPrompt(from: "allowed.example.com", host: Self.signin) }
            try await browser.settleBlocked(Self.signin)
            browser.assertNotContacted(Self.signin)
            XCTAssertEqual(panel.status, .signin("allowed.example.com"))
            switch answer {
            case .allow:
                await panel.allow()?.value
                XCTAssertNil(panel.allowFailure)
                await eventually("the sign-in page is there") { pageURL(panel) == "http://\(Self.signin)/sso" }
                XCTAssertEqual(browser.instance.signin?.state, .open)
                XCTAssertEqual(try browser.boundary.signinHosts, [Self.signin])
                continue
            case .notNow:
                panel.notNow()
                XCTAssertEqual(browser.instance.signin?.state, .open, "he can still sign in another way")
            case .cancel: await panel.signinCancel()?.value
            case .done: await panel.signinDone()?.value
            }
            await eventually("the blocked page is there") { panel.state == .blocked(Self.signin) }
            XCTAssertNil(panel.allow(), "the offer went with the sign-in")
            try await browser.settleBlocked(Self.signin)
            XCTAssertEqual(try browser.boundary.signinHosts, [])
            browser.assertNotContacted(Self.signin)
        }
    }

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

    /// The row of a sign-in and both its ends.
    func testSigninRowDoneAndCancel() async throws {
        for isDone in [true, false] {
            let (browser, panel) = try await fixture()
            browser.proxy.serve("allowed.example.com/", .html("Sign in"))
            let answer = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
            XCTAssertNil(answer.error)
            XCTAssertEqual(panel.status, .signin("allowed.example.com"))
            XCTAssertEqual(panel.grantLine, "Allowed: allowed.example.com")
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
