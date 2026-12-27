import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The browser panel beside a session on the workbench page (#3215): when it comes by
/// itself, who stays in front of it, what it covers, and the question its Done answers.
@MainActor
final class BrowserSessionPanelTests: XCTestCase {
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
    }

    private static let question = #"{"questions":[{"id":"signin","question":"Sign in to allowed.example.com","#
        + #""options":[{"label":"Done"},{"label":"Cancel"}]}]}"#

    private struct Page {
        let browser: BoundaryFixture
        let vm: WorkbenchesViewModel
        let panel: BrowserPanelModel
        var project: Int64 { browser.space.workbench }
        var session: Int64 { browser.space.session }
    }

    /// The session is on screen; `fits`: with room for a drawer beside it.
    private func page(fits: Bool) async throws -> Page {
        let browser = try await BoundaryFixture()
        made.append(browser)
        let vm = try await browser.workbenches()
        let page = Page(browser: browser, vm: vm, panel: try XCTUnwrap(vm.browserPanel(browser.space.session, projectID: browser.space.workbench)))
        vm.selectedWorkbenchID = page.project
        vm.layout.show(.session(page.session))
        vm.sessionPaneMeasured(page.session, projectID: page.project, fits: fits)
        return page
    }

    private func ask(_ page: Page, session: Int64? = nil, payload: String = question) async throws -> Int64 {
        let id = try await page.browser.space.pool.write { [project = page.project, own = session ?? page.session] in
            try TestDatabase.insertOwnerAsk($0, projectID: project, sessionID: own, title: "Sign in", payload: payload)
        }
        await page.vm.asks.load(projectID: page.project)
        return id
    }

    private func drawerAsk(_ page: Page) -> Int64? { page.vm.asks.drawerAsk(projectID: page.project)?.id }

    /// What the drawer's host tells the panel when the ask beside it changes.
    private func tellAsks(_ page: Page) { page.panel.asksChanged(hasAsk: drawerAsk(page) != nil) }

    // MARK: - Opening by itself

    func testOpensBesideASessionWithRoom() async throws {
        let page = try await page(fits: true)
        try await page.browser.open(html: "One")
        await eventually("the panel opened") { page.panel.isOpen }
        XCTAssertTrue(page.panel.isInFront)
        XCTAssertFalse(page.panel.isExpanded)
    }

    /// No room beside the terminal: only the chip says that there is a browser, also when the
    /// pane gets room later. The owner's own click opens it, and the terminal it covers
    /// gives up the keyboard.
    func testNarrowPaneOnlyShowsTheChip() async throws {
        let page = try await page(fits: false)
        var released = 0
        page.vm.releaseTerminalKeyboard = { released += 1 }
        try await page.browser.open(html: "One")
        await eventually("the first page was seen") { page.panel.autoOpened }
        XCTAssertFalse(page.panel.isOpen)
        XCTAssertEqual(BrowserChip.text(for: page.panel), "🌐 browser · allowed.example.com — open")
        page.vm.sessionPaneMeasured(page.session, projectID: page.project, fits: true)
        try await page.browser.open(html: "Two", at: "/two")
        XCTAssertFalse(page.panel.isOpen, "its moment has passed")
        XCTAssertEqual(released, 0)

        page.vm.sessionPaneMeasured(page.session, projectID: page.project, fits: false)
        try BrowserChip(model: page.panel) { page.vm.openBrowserPanel(page.session, projectID: page.project) }
            .inspect().find(ViewType.Button.self).tap()
        XCTAssertTrue(page.panel.isOpen && page.panel.isInFront)
        XCTAssertEqual(released, 1)

        page.panel.close()
        page.vm.sessionPaneMeasured(page.session, projectID: page.project, fits: true)
        page.vm.openBrowserPanel(page.session, projectID: page.project)
        XCTAssertEqual(released, 1, "beside the terminal it takes nothing")
    }

    /// The session is not on screen, and its panel is made only when it is: the browser had
    /// its first page long before.
    func testDoesNotOpenForASessionSeenLate() async throws {
        let browser = try await BoundaryFixture()
        made.append(browser)
        try await browser.open(html: "One")
        let vm = try await browser.workbenches()
        let panel = try XCTUnwrap(vm.browserPanel(browser.space.session, projectID: browser.space.workbench))
        XCTAssertFalse(panel.isOpen)
        XCTAssertNotNil(BrowserChip.text(for: panel))
    }

    func testDoesNotOpenForASessionOffScreen() async throws {
        let page = try await page(fits: true)
        page.vm.selectedWorkbenchID = nil
        try await page.browser.open(html: "One")
        await eventually("the first page was seen") { page.panel.autoOpened }
        XCTAssertFalse(page.panel.isOpen)
    }

    // MARK: - In front

    /// A new ask does not take the page away from the owner: its tab has the red dot.
    func testNewAskStaysBehindTheBrowser() async throws {
        let page = try await page(fits: true)
        try await page.browser.open(html: "One")
        await eventually("the panel opened") { page.panel.isOpen }
        let id = try await ask(page)
        page.vm.openNewAsk(projectID: page.project)
        XCTAssertEqual(drawerAsk(page), id, "the drawer has it")
        tellAsks(page)
        XCTAssertTrue(page.panel.isInFront)
        let tabs = BrowserDrawerTabs(vm: page.vm, browser: page.panel, hasAsk: true) { EmptyView() }
        XCTAssertNoThrow(try tabs.inspect().find(ViewType.Shape.self) { try $0.accessibilityLabel().string() == "An ask waits for you" })

        // The owner's own click on it shows it.
        _ = await page.vm.showAsk(id, projectID: page.project)
        tellAsks(page)
        XCTAssertFalse(page.panel.isInFront)
        page.panel.bringToFront()
        page.vm.openAskDrawer(try XCTUnwrap(page.vm.asks.openAsks[page.project]?.first))
        XCTAssertFalse(page.panel.isInFront, "from its banner or its card in the chat as well")
        page.panel.bringToFront()
        await page.vm.showClosedList(projectID: page.project, sessionID: page.session)
        XCTAssertFalse(page.panel.isInFront, "and so do the closed asks")
    }

    /// The first page does not take an ask away that the owner reads.
    func testFirstPageStaysBehindAnOpenAsk() async throws {
        let page = try await page(fits: true)
        let id = try await ask(page)
        page.vm.openNewAsk(projectID: page.project)
        XCTAssertEqual(drawerAsk(page), id)
        try await page.browser.open(html: "One")
        await eventually("the Browser tab is there") { page.panel.isOpen }
        XCTAssertFalse(page.panel.isInFront)
        page.vm.asks.closeDrawer(projectID: page.project)
        tellAsks(page)
        XCTAssertTrue(page.panel.isInFront, "the last ask is closed")
    }

    // MARK: - Covering

    /// An ask was left expanded; the browser that comes by itself covers nothing.
    func testDoesNotComeExpanded() async throws {
        let page = try await page(fits: true)
        page.vm.asks.drawerExpanded = true
        try await page.browser.open(html: "One")
        await eventually("the panel opened") { page.panel.isOpen }
        XCTAssertFalse(OwnerAskDrawerExpansion(asks: page.vm.asks, browser: page.panel, hasAsk: false).isExpanded)
        XCTAssertFalse(page.vm.isObscured(sessionID: page.session, projectID: page.project))
    }

    /// The page's session and another agent's side by side.
    private func split(_ page: Page) async throws -> (other: Int64, second: BrowserPanelModel) {
        let other = try await page.browser.space.pool.write { [project = page.project] in
            try BrowserWorkspace.insertSession($0, workbench: project)
        }
        try page.browser.makeAgent(other)
        await page.vm.loadSessions(projectID: page.project)
        page.vm.layout.split(with: .session(other))
        return (other, try XCTUnwrap(page.vm.browserPanel(other, projectID: page.project)))
    }

    private func covered(_ page: Page, _ other: Int64) -> [Bool] {
        [page.session, other].map { page.vm.isObscured(sessionID: $0, projectID: page.project) }
    }

    private func drawer(_ page: Page) -> WorkspaceDrawer.Content? { page.vm.splitDrawer(projectID: page.project)?.content }

    /// Two sessions side by side, each with its browser: one drawer, the first pane's; it
    /// covers the other session, expanded both. An ask of the second one goes before it.
    func testTwoSessionsShareOneDrawer() async throws {
        let page = try await page(fits: true)
        let (other, second) = try await split(page)
        page.panel.open()
        second.open()
        func expansion(_ panel: BrowserPanelModel, hasAsk: Bool = false) -> OwnerAskDrawerExpansion {
            .init(asks: page.vm.asks, browser: panel, hasAsk: hasAsk)
        }
        XCTAssertEqual(drawer(page), .browser(sessionID: page.session))
        XCTAssertEqual(covered(page, other), [false, true])
        expansion(page.panel).toggle()
        XCTAssertEqual([expansion(page.panel).isExpanded, expansion(second).isExpanded], [true, false])
        XCTAssertEqual(covered(page, other), [true, true])

        _ = try await ask(page, session: other)
        page.vm.openAskDrawer(try XCTUnwrap(page.vm.asks.openAsks[page.project]?.first))
        XCTAssertEqual(drawer(page), .asks(sessionID: other))
        XCTAssertFalse(expansion(second, hasAsk: true).isExpanded)
        XCTAssertEqual(covered(page, other), [true, false])
        expansion(second, hasAsk: true).toggle()
        XCTAssertEqual(covered(page, other), [true, true])
        expansion(second, hasAsk: true).toggle()
        XCTAssertEqual(covered(page, other), [true, false])

        // The ask gone, the first pane's browser is back; that closed, the second's.
        page.vm.asks.closeDrawer(projectID: page.project)
        XCTAssertEqual(drawer(page), .browser(sessionID: page.session))
        page.panel.close()
        XCTAssertEqual(drawer(page), .browser(sessionID: other))
        XCTAssertEqual(covered(page, other), [true, false])
    }

    // MARK: - In a split

    /// Closed while it was expanded, a panel comes back beside its session.
    func testAReopenedPanelIsNotExpanded() async throws {
        let page = try await page(fits: true)
        let (other, _) = try await split(page)
        page.panel.open()
        OwnerAskDrawerExpansion(asks: page.vm.asks, browser: page.panel, hasAsk: false).toggle()
        XCTAssertEqual(covered(page, other), [true, true])
        page.panel.close()
        XCTAssertEqual(covered(page, other), [false, false])
        page.panel.open()
        XCTAssertFalse(page.panel.isExpanded)
        XCTAssertEqual(covered(page, other), [false, true])
    }

    /// Asked for, the covered pane is seen: the ask goes and the browser under it too.
    func testAskingForTheCoveredPaneClosesTheAskAndTheBrowser() async throws {
        let page = try await page(fits: true)
        page.vm.layout.split(with: .board)
        page.panel.open()
        _ = await page.vm.showAsk(try await ask(page), projectID: page.project)
        XCTAssertNotNil(drawerAsk(page))
        page.vm.showTargetOnBoard(1, projectID: page.project)
        XCTAssertNil(drawer(page))
        XCTAssertNil(drawerAsk(page))
        XCTAssertFalse(page.panel.isOpen)
        XCTAssertTrue(page.panel.isOffered, "the chip brings it back")
    }

    /// The ask over the pane asked for goes; that session's own browser, expanded before, comes back beside it.
    func testAskingForAPaneCollapsesItsOwnExpandedBrowser() async throws {
        let page = try await page(fits: true)
        let (other, second) = try await split(page)
        second.open()
        second.setExpanded(true)
        _ = await page.vm.showAsk(try await ask(page), projectID: page.project)
        XCTAssertEqual(drawer(page), .asks(sessionID: page.session))
        XCTAssertEqual(covered(page, other), [false, true])
        page.vm.setLayout(page.vm.layout, projectID: page.project, asking: .session(other))
        XCTAssertNil(drawerAsk(page))
        XCTAssertEqual(drawer(page), .browser(sessionID: other))
        XCTAssertFalse(second.isExpanded)
        XCTAssertEqual(covered(page, other), [true, false])
    }

    /// The keyboard goes back to its lender once the drawer is gone, not under the next drawer.
    func testALenderUnderAnotherDrawerGetsNoKeyboard() async throws {
        let page = try await page(fits: true)
        let (other, _) = try await split(page)
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 100), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        defer { window.close() }
        let panes = [NSView(frame: NSRect(x: 0, y: 0, width: 200, height: 100)), NSView(frame: NSRect(x: 200, y: 0, width: 200, height: 100))]
        for (view, id) in zip(panes, [page.session, other]) {
            window.contentView?.addSubview(view)
            page.vm.paneKeyboard.register(view, pane: .session(id), projectID: page.project)
        }
        let lender = NSView(frame: NSRect(x: 220, y: 20, width: 50, height: 20))
        window.contentView?.addSubview(lender)
        let loan = page.vm.asks.keyboardLoan(projectID: page.project)
        loan.lender = lender

        // The ask of the lender's session over the first pane, and the first session's browser behind it.
        _ = try await ask(page, session: other)
        page.vm.openAskDrawer(try XCTUnwrap(page.vm.asks.openAsks[page.project]?.first))
        XCTAssertFalse(page.vm.drawerHandsBackKeyboard(projectID: page.project), "the drawer is still there")
        XCTAssertTrue(loan.lender === lender)
        page.vm.asks.closeDrawer(projectID: page.project)
        XCTAssertTrue(page.vm.drawerHandsBackKeyboard(projectID: page.project))
        XCTAssertTrue(loan.lender === lender, "nothing covers it")

        page.panel.open()
        XCTAssertTrue(page.vm.drawerHandsBackKeyboard(projectID: page.project))
        XCTAssertNil(loan.lender, "the browser covers it")
    }

    /// Over the pane with the keyboard it does not come by itself; the chip opens it.
    func testDoesNotOpenOverThePaneWithTheKeyboard() async throws {
        let page = try await page(fits: true)
        page.vm.layout.split(with: .board)
        page.vm.paneHoldsKeyboard = { pane, _ in pane == .board }
        try await page.browser.open(html: "One")
        await eventually("the first page was seen") { page.panel.autoOpened }
        XCTAssertFalse(page.panel.isOpen)
        XCTAssertNotNil(BrowserChip.text(for: page.panel))
        page.vm.openBrowserPanel(page.session, projectID: page.project)
        XCTAssertEqual(page.vm.splitDrawer(projectID: page.project),
                       .init(content: .browser(sessionID: page.session), host: .session(page.session), covered: .board))
    }

    /// Neither takes the place of what another session shows there.
    func testNothingTakesTheOtherSessionsDrawerByItself() async throws {
        let page = try await page(fits: true)
        let (other, second) = try await split(page)
        page.vm.asks.setRoomBeside(true, sessionID: other)
        second.open()
        _ = try await ask(page)
        page.vm.openNewAsk(projectID: page.project)
        XCTAssertNil(drawerAsk(page), "a new ask takes no page from the owner")
        XCTAssertEqual(page.vm.browserOpening(page.session, projectID: page.project), .no)
        second.close()
        page.vm.openNewAsk(projectID: page.project)
        XCTAssertNotNil(drawerAsk(page))
        XCTAssertEqual(page.vm.browserOpening(page.session, projectID: page.project), .behind)
        XCTAssertEqual(page.vm.browserOpening(other, projectID: page.project), .no)
    }

    /// The chip beside an ask with no session puts that ask away: they share one place.
    func testTheChipTakesThePlaceOfAnAskWithNoSession() async throws {
        let page = try await page(fits: true)
        page.vm.layout.split(with: .board)
        let id = try await page.browser.space.pool.write { [project = page.project] in
            try TestDatabase.insertOwnerAsk($0, projectID: project, sessionID: nil, payload: Self.question)
        }
        _ = await page.vm.showAsk(id, projectID: page.project)
        XCTAssertEqual(drawer(page), .asks(sessionID: nil))
        page.vm.openBrowserPanel(page.session, projectID: page.project)
        XCTAssertEqual(drawer(page), .browser(sessionID: page.session))
    }

    /// The owner asks for the pane under the browser: the panel closes, the browser goes on.
    func testAskingForTheCoveredPaneClosesThePanel() async throws {
        let page = try await page(fits: true)
        page.vm.layout.split(with: .board)
        page.panel.open()
        page.vm.showTargetOnBoard(1, projectID: page.project)
        XCTAssertFalse(page.panel.isOpen)
        XCTAssertNotNil(page.panel.browser)
    }

    /// The host inside the pane tells the browser of an ask once, though the split draws the drawer.
    func testTheHostTellsTheBrowserOfAnAskOnce() async throws {
        let page = try await page(fits: true)
        page.vm.layout.split(with: .board)
        page.panel.open()
        let id = try await ask(page)
        _ = await page.vm.showAsk(id, projectID: page.project)
        XCTAssertFalse(page.panel.isInFront)
        let host = NSHostingView(rootView: AskHost(vm: page.vm, panel: page.panel, project: page.project))
        host.frame = NSRect(x: 0, y: 0, width: 900, height: 400)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        RunLoop.main.run(until: Date().addingTimeInterval(0.1))
        XCTAssertFalse(page.panel.isInFront)
        page.vm.asks.closeDrawer(projectID: page.project)
        await eventually("the browser is what is left") { page.panel.isInFront }
        // A second call would take back what the owner chose since.
        page.panel.showBehind()
        RunLoop.main.run(until: Date().addingTimeInterval(0.1))
        XCTAssertFalse(page.panel.isInFront)
    }

    // MARK: - The answer

    /// Opens a sign-in with `ref` and waits for its page.
    private func signIn(_ page: Page, _ ref: String) async throws {
        page.browser.host.commands.signinAddress = { URL(string: "http://\($0)/") }
        page.browser.proxy.serve("allowed.example.com/", .html("Sign in"))
        let answer = try await page.browser.command("login_open", ["host": "allowed.example.com", "ref": ref])
        XCTAssertNil(answer.error)
        await page.browser.shown("http://allowed.example.com/")
    }

    private func stored(_ page: Page, _ column: String, _ id: Int64) throws -> String {
        try page.browser.space.string("SELECT \(column) FROM owner_asks WHERE id = \(id)") ?? ""
    }

    func testDoneAndCancelAnswerTheAsk() async throws {
        for isDone in [true, false] {
            let page = try await page(fits: true)
            let id = try await ask(page)
            try await signIn(page, "ask:\(id)")
            await (isDone ? page.panel.signinDone() : page.panel.signinCancel())?.value
            XCTAssertEqual(page.browser.instance.signin?.state, isDone ? .done : .cancelled)
            XCTAssertEqual(try stored(page, "status", id), "answered")
            let answer = try stored(page, "answer", id)
            XCTAssertTrue(answer.contains(isDone ? "Done" : "Cancel"), answer)
            XCTAssertTrue(answer.contains("signin"), answer)
            XCTAssertNil(page.panel.problem)
        }
    }

    /// Answered in the Inbox or on the phone first: that answer stays, and nobody is told of an error.
    func testAnAnswerFromElsewhereStays() async throws {
        let page = try await page(fits: true)
        let id = try await ask(page)
        try await signIn(page, "ask:\(id)")
        // The page has not read it yet.
        try page.browser.space.execute("UPDATE owner_asks SET status = 'answered', answer = '{\"note\":\"phone\"}' WHERE id = \(id)")
        await page.panel.signinCancel()?.value
        XCTAssertEqual(page.browser.instance.signin?.state, .cancelled)
        XCTAssertEqual(try stored(page, "answer", id), #"{"note":"phone"}"#)
        XCTAssertNil(page.panel.problem)
    }

    /// The answer cannot be written: the sign-in is over, the question open, and the panel names it.
    func testAFailedAnswerIsTold() async throws {
        let page = try await page(fits: true)
        let id = try await ask(page)
        try await signIn(page, "ask:\(id)")
        try page.browser.space.execute("""
            CREATE TRIGGER no_answer BEFORE UPDATE ON owner_asks BEGIN SELECT RAISE(ABORT, 'the disk is full'); END
            """)
        await page.panel.signinDone()?.value
        XCTAssertEqual(page.browser.instance.signin?.state, .done)
        XCTAssertEqual(try stored(page, "status", id), "open")
        let problem = try XCTUnwrap(page.panel.problem)
        XCTAssertTrue(problem.contains("the disk is full") && problem.contains("Answer ask #\(id)"), problem)

        // Answered by hand later, as any ask.
        try page.browser.space.execute("DROP TRIGGER no_answer")
        let open = try XCTUnwrap(page.vm.asks.openAsks[page.project]?.first)
        let result = await page.vm.asks.answer(open, with: .quick(label: "Done", questionID: "signin"))
        guard case .delivered = result else { return XCTFail("\(result)") }
        XCTAssertEqual(try stored(page, "status", id), "answered")
    }

    /// `ref` comes from the agent's own command: it answers nothing but a sign-in of this session.
    func testOnlyTheSessionsOwnSigninIsAnswered() async throws {
        let page = try await page(fits: true)
        let other = try await page.browser.space.pool.write { [project = page.project] in
            try BrowserWorkspace.insertSession($0, workbench: project)
        }
        let foreign = try await ask(page, session: other)
        let plain = try await ask(page, payload: #"{"questions":[{"id":"a","question":"Ship?","options":[{"label":"Done"}]}]}"#)
        for id in [foreign, plain] {
            page.browser.instance.signin = nil
            try await signIn(page, "ask:\(id)")
            await page.panel.signinDone()?.value
            XCTAssertEqual(try stored(page, "status", id), "open")
            XCTAssertEqual(page.panel.problem?.contains("ask #\(id)"), true)
        }
    }

    /// A second press does not answer again.
    func testASecondPressIsNothing() async throws {
        let page = try await page(fits: true)
        let id = try await ask(page)
        try await signIn(page, "ask:\(id)")
        let first = page.panel.signinDone()
        let second = page.panel.signinCancel()
        await first?.value
        await second?.value
        XCTAssertEqual(page.browser.instance.signin?.state, .done)
        XCTAssertTrue(try stored(page, "answer", id).contains("Done"))
        XCTAssertNil(page.panel.problem)
    }
}

/// The host of a session's pane in a split.
private struct AskHost: View {
    let vm: WorkbenchesViewModel
    let panel: BrowserPanelModel
    let project: Int64

    var body: some View {
        OwnerAskDrawerHost(vm: vm, ask: vm.asks.drawerAsk(projectID: project), browser: panel, standsAside: true) { Text("the session") }
    }
}
