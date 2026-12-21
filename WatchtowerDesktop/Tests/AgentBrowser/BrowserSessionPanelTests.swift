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

    /// Two sessions side by side, each with its browser: one expanded covers its own.
    func testExpandingOneSessionLeavesTheOther() async throws {
        let page = try await page(fits: true)
        let other = try await page.browser.space.pool.write { [project = page.project] in
            try BrowserWorkspace.insertSession($0, workbench: project)
        }
        try page.browser.makeAgent(other)
        await page.vm.loadSessions(projectID: page.project)
        page.vm.layout.split(with: .session(other))
        let second = try XCTUnwrap(page.vm.browserPanel(other, projectID: page.project))
        page.panel.open()
        second.open()
        func expansion(_ panel: BrowserPanelModel, hasAsk: Bool = false) -> OwnerAskDrawerExpansion {
            .init(asks: page.vm.asks, browser: panel, hasAsk: hasAsk)
        }
        func covered() -> [Bool] { [page.session, other].map { page.vm.isObscured(sessionID: $0, projectID: page.project) } }
        expansion(page.panel).toggle()
        XCTAssertEqual([expansion(page.panel).isExpanded, expansion(second).isExpanded], [true, false])
        XCTAssertEqual(covered(), [true, false])

        // An ask beside the second one: its drawer is as before, the first stays covered.
        _ = try await ask(page, session: other)
        page.vm.openAskDrawer(try XCTUnwrap(page.vm.asks.openAsks[page.project]?.first))
        XCTAssertFalse(expansion(second, hasAsk: true).isExpanded)
        expansion(second, hasAsk: true).toggle()
        XCTAssertEqual(covered(), [true, true])
        expansion(second, hasAsk: true).toggle()
        XCTAssertEqual(covered(), [true, false])

        // Closed and opened again it is beside its session.
        page.panel.close()
        page.panel.open()
        XCTAssertEqual(covered(), [false, false])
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

    /// The sign-in hosts did not close: the agent is not told that the owner is done.
    func testASigninThatDoesNotCloseAnswersNothing() async throws {
        let page = try await page(fits: true)
        let id = try await ask(page)
        try await signIn(page, "ask:\(id)")
        // One without a grant refuses to change anything.
        page.browser.instance.boundary = BrowserBoundary(instance: page.browser.instance, store: page.browser.space.store)
        await page.panel.signinDone()?.value
        XCTAssertEqual(try stored(page, "status", id), "open")
        let problem = try XCTUnwrap(page.panel.problem)
        XCTAssertTrue(problem.contains("did not close") && problem.contains("ask #\(id)"), problem)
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
