import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// What the commands do when something goes wrong midway: the page, the client,
/// the grant, the app or the disk, and the owner's sign-in.
@MainActor
final class BrowserCommandFailureTests: XCTestCase {
    private var made: [BoundaryFixture] = []
    private var windows: [NSWindow] = []
    private static let signin = BoundaryFixture.other

    override func tearDown() async throws {
        made.forEach { $0.end() }
        (made, windows) = ([], [])
        BrowserScripts.resource = BrowserScripts.bundled
        try await super.tearDown()
    }

    private func fixture(_ page: String? = "form", window: Bool = false) async throws -> BoundaryFixture {
        if window { try WindowServerTestGate.skipIfAbsent() }
        let fixture = try await BoundaryFixture()
        made.append(fixture)
        if window { windows.append(fixture.window()) }
        if let page { try await fixture.open(page) }
        return fixture
    }

    /// A writer during which a sign-in opens.
    private func signinWhileWriting(_ browser: BoundaryFixture) throws {
        let boundary = try browser.boundary
        browser.host.commands.writeFile = { data, folder, name, ext in
            let opened = DispatchSemaphore(value: 0)
            Task { @MainActor in
                try? await boundary.setSigninOpen(true)
                opened.signal()
            }
            opened.wait()
            return try BrowserResultFile.write(data, folder: folder, name: name, ext: ext)
        }
    }

    // MARK: - The page

    func testScriptWithoutEndAnswersTimeoutAndTheNextRuns() async throws {
        let browser = try await fixture()
        browser.host.commands.budget = { $0 == "eval" ? .seconds(1) : .seconds(15) }
        let late = try await browser.command("eval", ["js": "new Promise(() => {})"])
        XCTAssertEqual(late.error?.code, .timeout)
        let busy = try await browser.command("eval", ["js": "for (;;) {}"])
        XCTAssertEqual(busy.error?.code, .timeout)
        XCTAssertTrue(busy.error?.message.contains("loaded again") ?? false, busy.line)
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Order"), text)
        XCTAssertEqual(browser.instance.crashes, 0)
    }

    /// What ran may have done its work: the answer does not say it did not.
    func testLateCommandThatRanDoesNotSayItDidNotRun() async throws {
        let browser = try await fixture()
        try await browser.open(html: "One")
        browser.host.commands.budget = { _ in .seconds(1) }
        let answer = try await browser.command("eval", ["js": "await new Promise(() => {})"])
        XCTAssertEqual(answer.error?.code, .timeout)
        XCTAssertNil(answer.error?.notRun)
    }

    /// WebKit ends a call whose promise nothing refers to when it collects garbage,
    /// with the error code of a script that does not parse.
    func testScriptWithoutEndRunsOnceThoughThePageCollectsGarbage() async throws {
        let browser = try await fixture()
        browser.host.commands.budget = { $0 == "eval" ? .seconds(3) : .seconds(15) }
        let late = try await browser.command("eval", ["js": """
            (document.title += '+', setInterval(() => Array.from({ length: 2e5 }, (_, i) => ({ i, s: 'x' + i })), 100), new Promise(() => {}))
            """])
        XCTAssertEqual(late.error?.code, .timeout, late.line)
        XCTAssertEqual(browser.view.title, "Order+")
    }

    func testOpenOfAHostThatDoesNotAnswerEnds() async throws {
        let browser = try await fixture()
        browser.host.commands.budget = { _ in .seconds(1) }
        browser.proxy.serve("allowed.example.com/held", .init(held: true))
        let answer = try await browser.command("open", ["url": "http://allowed.example.com/held"])
        XCTAssertEqual(answer.error?.code, .timeout)
        await eventually("the load stopped") { !browser.view.isLoading }
        browser.proxy.release()
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Order"), text)
    }

    func testOpenOfAFileSaysThereIsNoPage() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/file", .init(type: "application/zip", body: "PK"))
        let answer = try await browser.command("open", ["url": "http://allowed.example.com/file"])
        XCTAssertEqual(answer.error?.code, .failed)
        XCTAssertTrue(answer.error?.message.contains("no page") ?? false, answer.line)
    }

    func testCrashDuringACommandAnswersCrashed() async throws {
        let browser = try await fixture()
        let call = await browser.waitingScript()
        browser.view.perform(BrowserBoundary.endPage)
        let answer = try await call.value
        XCTAssertEqual(answer.error?.code, .crashed)
        XCTAssertEqual(browser.instance.crashes, 1)
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Order"), text)
    }

    func testSecondCrashClosesTheBrowserDuringACommand() async throws {
        let browser = try await fixture()
        browser.instance.webContentProcessDidTerminate()
        await eventually("the page is back") { !browser.view.isLoading }
        let call = await browser.waitingScript()
        browser.view.perform(BrowserBoundary.endPage)
        let answer = try await call.value
        XCTAssertEqual(answer.error?.code, .crashed)
        XCTAssertNil(browser.host.instance(for: browser.key))
    }

    // MARK: - The client, the app and the grant

    func testClientGoneBeforeItsTurnNeverActs() async throws {
        let browser = try await fixture(window: true)
        _ = try await browser.read()
        let call = await browser.waitingScript()
        let second = try await browser.space.client()
        _ = try await second.ensure()
        try second.send(#"{"args":{"action":"click","ref":"o3"},"cmd":"act","id":9}"#)
        await eventually("the act waits") { browser.instance.waitingCalls == 1 }
        second.close()
        await eventually("the act is dropped") { browser.instance.waitingCalls == 0 }
        try await browser.endScript()
        _ = try await call.value
        let text = try await browser.read("text")
        XCTAssertFalse(text.contains("Ordered:"), text)
    }

    func testClientGoneWhileTheOwnerHasTheWheelNeverActs() async throws {
        let browser = try await fixture(window: true)
        _ = try await browser.read()
        var (isWaiting, isDone) = (false, false)
        browser.host.commands.mayAct = { _, _ in
            isWaiting = true
            try? await Task.sleep(for: .seconds(60))
            isDone = Task.isCancelled
            return true
        }
        let second = try await browser.space.client()
        _ = try await second.ensure()
        try second.send(#"{"args":{"action":"click","ref":"o3"},"cmd":"act","id":9}"#)
        await eventually("the act waits") { isWaiting }
        second.close()
        await eventually("the wait ended, its client gone") { isDone }
        let text = try await browser.read("text")
        XCTAssertFalse(text.contains("Ordered:"), text)
    }

    func testOwnersWheelRefusesWhatActs() async throws {
        let browser = try await fixture()
        browser.host.commands.mayAct = { _, _ in false }
        let calls: [(String, [String: Any])] = [
            ("open", ["url": "http://allowed.example.com/form"]), ("act", ["ref": "o1", "action": "click"]),
            ("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        ]
        for (cmd, args) in calls {
            let answer = try await browser.command(cmd, args)
            XCTAssertEqual(answer.error?.code, .ownerWheel, cmd)
        }
        // Without sign-in hosts the owner's wheel does not keep the agent from looking.
        try await browser.boundary.setSigninOpen(true)
        for (cmd, args) in [("read", [:]), ("eval", ["js": "1"]), ("screenshot", [:])] as [(String, [String: Any])] {
            let answer = try await browser.command(cmd, args)
            XCTAssertNil(answer.error, cmd)
        }
    }

    func testBrowserStoppedDuringACommand() async throws {
        let browser = try await fixture()
        let call = await browser.waitingScript()
        await browser.host.stopBrowser(browser.key)
        let answer = try await call.value
        XCTAssertEqual(answer.error?.code, .closed)
        let next = try await browser.command("read")
        XCTAssertEqual(next.error?.code, .noGrant)
    }

    /// The end of the grant wins over a result still being written.
    func testBrowserStoppedWhileAResultIsWritten() async throws {
        let browser = try await fixture()
        let (folder, host, key) = (browser.grantFolder, browser.host, browser.key)
        browser.host.commands.writeFile = { data, folder, name, ext in
            let path = try BrowserResultFile.write(data, folder: folder, name: name, ext: ext)
            let stopped = DispatchSemaphore(value: 0)
            Task { @MainActor in
                await host.stopBrowser(key)
                stopped.signal()
            }
            stopped.wait()
            return path
        }
        let answer = try await browser.command("screenshot")
        XCTAssertEqual(answer.error?.code, .closed)
        // The call hears of the stop at once, before the folder is removed.
        await eventually("the folder is gone, the file with it") { !FileManager.default.fileExists(atPath: folder) }
    }

    func testAppQuitsDuringACommand() async throws {
        let browser = try await fixture()
        let folder = browser.grantFolder
        try browser.client.send(#"{"args":{"js":"document.title = 'started'; await new Promise(() => {})"},"cmd":"eval","id":8}"#)
        await eventually("the script runs") { browser.view.title == "started" }
        let second = try await browser.space.client()
        _ = try await second.ensure()
        try second.send(#"{"args":{"js":"fetch('/ran')"},"cmd":"eval","id":9}"#)
        await eventually("the second waits") { browser.instance.waitingCalls == 1 }
        browser.host.stop()
        XCTAssertEqual(browser.instance.waitingCalls, 0)
        for client in [browser.client, second] {
            // The line may be gone before the answer; one that comes says why.
            if let line = await client.line() { XCTAssertTrue(line.contains(#""closed""#), line) }
        }
        XCTAssertFalse(browser.proxy.contacted("/ran"), "\(browser.proxy.log)")
        XCTAssertFalse(FileManager.default.fileExists(atPath: folder))
        XCTAssertNil(browser.host.instance(for: browser.key))
    }

    func testAppQuitsWhileAResultIsWritten() async throws {
        let browser = try await fixture()
        let (folder, host) = (browser.grantFolder, browser.host)
        let written = expectation(description: "the write was tried")
        browser.host.commands.writeFile = { data, folder, name, ext in
            let stopped = DispatchSemaphore(value: 0)
            Task { @MainActor in
                host.stop()
                stopped.signal()
            }
            stopped.wait()
            defer { written.fulfill() }
            return try BrowserResultFile.write(data, folder: folder, name: name, ext: ext)
        }
        try browser.client.send(#"{"args":{},"cmd":"screenshot","id":8}"#)
        await fulfillment(of: [written], timeout: 10)
        XCTAssertFalse(FileManager.default.fileExists(atPath: folder))
    }

    /// The queue keeps them apart: the command ends on the old page, the next one
    /// finds the new grant, which has none yet.
    func testNewGrantWaitsForTheCommand() async throws {
        let browser = try await fixture()
        let call = await browser.waitingScript()
        let grant = try browser.space.grant(browser.key, instance: browser.instance.id.uuidString, granted: ["example.org"]).id
        let second = try await browser.space.client()
        _ = try await second.ensure()
        let install = Task { try await second.call("install_grant", args: #"{"grant_id":\#(grant),"cookies":[]}"#) }
        try await browser.endScript()
        let answer = try await call.value
        XCTAssertEqual(answer.text("json"), "7")
        let installed = try await install.value
        XCTAssertNil(installed.error)
        let read = try await browser.command("read")
        XCTAssertEqual(read.error?.code, .failed)
        let old = try await browser.command("open", ["url": "http://allowed.example.com/form"])
        XCTAssertEqual(old.error?.code, .outsideGrant)
    }

    func testCallThatWaitsTooLongNeverRuns() async throws {
        let browser = try await fixture()
        let gate = BrowserGate()
        let first = Task { try await browser.instance.enqueue { await gate.pass() } }
        browser.host.commands.budget = { _ in .milliseconds(300) }
        let answer = try await browser.command("eval", ["js": "document.title = 'ran'"])
        XCTAssertEqual(answer.error?.code, .timeout)
        XCTAssertTrue(answer.error?.message.contains("did not run") ?? false, answer.line)
        XCTAssertEqual(answer.error?.notRun, true, "the log has it as refused, not as unfinished")
        gate.open()
        _ = try await first.value
        try await browser.instance.enqueue {}
        XCTAssertNotEqual(browser.view.title, "ran")
    }

    // MARK: - Files

    func testFullDiskAndMissingFolder() async throws {
        let browser = try await fixture()
        browser.host.commands.writeFile = { _, _, _, _ in throw POSIXError(.ENOSPC) }
        let full = try await browser.command("screenshot")
        XCTAssertEqual(full.error?.code, .failed)
        browser.host.commands.writeFile = BrowserResultFile.write
        let folder = browser.grantFolder
        try FileManager.default.removeItem(atPath: folder)
        let gone = try await browser.command("eval", ["js": "'a'.repeat(2e6)"])
        XCTAssertEqual(gone.error?.code, .failed)
        XCTAssertFalse(FileManager.default.fileExists(atPath: folder), "the folder of a grant is the host's to make")
        let next = try await browser.command("eval", ["js": "1"])
        XCTAssertEqual(next.text("json"), "1")
    }

    func testResultFileTakesNoOthersPlace() throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("result \(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: folder) }
        let target = folder.appendingPathComponent("target")
        try Data("a".utf8).write(to: folder.appendingPathComponent("result-1.txt"))
        try FileManager.default.createSymbolicLink(at: folder.appendingPathComponent("result-2.txt"), withDestinationURL: target)
        let path = try BrowserResultFile.write(Data("b".utf8), folder: folder.path, name: "result", ext: "txt")
        XCTAssertEqual(path, folder.path + "/result-3.txt")
        XCTAssertEqual(try String(contentsOf: folder.appendingPathComponent("result-1.txt"), encoding: .utf8), "a")
        XCTAssertFalse(FileManager.default.fileExists(atPath: target.path))
    }

    // MARK: - The app's own files

    func testMissingScriptsRefuseEveryCommand() async throws {
        let browser = try await fixture()
        let before = browser.proxy.log.count
        BrowserScripts.resource = { $0 == "injectedScript" ? nil : BrowserScripts.bundled($0) }
        let calls: [(String, [String: Any])] = [
            ("eval", ["js": "document.title = 'ran'"]), ("read", [:]), ("screenshot", [:]),
            ("act", ["ref": "o1", "action": "click"]), ("open", ["url": "http://allowed.example.com/other"])
        ]
        for (cmd, args) in calls {
            let answer = try await browser.command(cmd, args)
            XCTAssertEqual(answer.error?.code, .failed, cmd)
            XCTAssertTrue(answer.error?.message.contains("missing from this copy") ?? false, answer.line)
        }
        XCTAssertNotEqual(browser.view.title, "ran")
        XCTAssertEqual(browser.proxy.log.count, before)
        // Nor does a grant go in.
        let refusal = try await browser.install(["example.org"]).error
        XCTAssertEqual(refusal?.code, .failed)
        XCTAssertTrue(refusal?.message.contains("missing from this copy") ?? false)
    }

    // MARK: - What a script leaves behind

    func testNavigationByEvalNeverLeavesTheGrant() async throws {
        let browser = try await fixture()
        var offers = 0
        try browser.boundary.onOwnerOffGrant = { _, _ in offers += 1 }
        try await browser.boundary.allowSignin(host: Self.signin)
        _ = try await browser.command("eval", ["js": "addEventListener('go', () => { location.href = 'http://other.example.net/' })"])
        // A click of the owner's does not lend it more.
        try browser.boundary.ownerGestureAt = browser.space.now
        try await browser.endScript()
        await eventually("the page is blocked") { (try? browser.boundary.blockedURL?.host()) == Self.signin }
        browser.assertNotContacted()
        XCTAssertEqual(offers, 0)
        // The next page is the owner's again.
        try await browser.open("form")
        XCTAssertFalse(try browser.boundary.isAgentTouched)
    }

    /// Whoever opens the sign-in: the panel and the wheel call the boundary.
    func testPlantedTimerIsGoneWhenTheSigninHostsOpen() async throws {
        let browser = try await fixture()
        try await browser.boundary.allowSignin(host: Self.signin)
        _ = try await browser.command("eval", ["js": """
            setInterval(() => {
                document.title = 'ticking';
                fetch('http://other.example.net/planted', { mode: 'no-cors' }).catch(() => {});
            }, 20)
            """])
        await eventually("the timer runs") { browser.view.title == "ticking" }
        try await browser.boundary.setSigninOpen(true)
        XCTAssertFalse(try browser.boundary.isAgentTouched)
        await browser.shown("http://allowed.example.com/form")
        await eventually("the page is a new one") { browser.view.title == "Order" }
        // The host is open: a request of the page itself gets there, the timer's never did.
        try await browser.run("fetch('http://other.example.net/own', { mode: 'no-cors' }).catch(() => {})")
        await eventually("the sign-in host is open") { browser.proxy.contacted(Self.signin) }
        browser.assertNotContacted("/planted")
        XCTAssertEqual(browser.view.title, "Order")
    }

    func testSigninOpensOnAPageNoScriptRanIn() async throws {
        let browser = try await fixture()
        _ = try await browser.command("eval", ["js": "document.title = 'planted'"])
        XCTAssertEqual(browser.view.title, "planted")
        let answer = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        XCTAssertNil(answer.error)
        await browser.shown("http://allowed.example.com/form")
        await eventually("the page is a new one") { browser.view.title == "Order" }
        XCTAssertFalse(try browser.boundary.isAgentTouched)
        XCTAssertEqual(browser.instance.crashes, 0)
    }

    // MARK: - While the owner signs in

    func testSigninHoldsTheAgentBack() async throws {
        let browser = try await fixture(nil)
        browser.proxy.serve("other.example.net/in", .html("<p>Password page</p>"))
        try await browser.boundary.allowSignin(host: Self.signin)
        try await browser.open(html: "<p>Outer text</p><iframe src='http://other.example.net/in'></iframe>")
        _ = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        try browser.go("http://allowed.example.com/page")
        await eventually("the sign-in frame loads") { browser.proxy.contacted(Self.signin) }
        for (cmd, args) in [("eval", ["js": "1"]), ("screenshot", [:])] as [(String, [String: Any])] {
            let answer = try await browser.command(cmd, args)
            XCTAssertEqual(answer.error?.code, .ownerWheel, cmd)
        }
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Outer text"), text)
        XCTAssertTrue(text.contains("[blocked frame: other.example.net]"), text)
        XCTAssertFalse(text.contains("Password page"), text)

        try browser.boundary.load(BoundaryFixture.url("http://other.example.net/in"), for: .owner)
        await browser.shown("http://other.example.net/in")
        for cmd in ["read", "screenshot"] {
            let answer = try await browser.command(cmd)
            XCTAssertEqual(answer.error?.code, .ownerWheel, cmd)
        }
        let eval = try await browser.command("eval", ["js": "1"])
        XCTAssertEqual(eval.error?.code, .ownerWheel)
        XCTAssertEqual(browser.files(), [])
    }

    func testSigninThatOpensDuringAScriptDropsItsResult() async throws {
        let browser = try await fixture()
        try await browser.boundary.allowSignin(host: Self.signin)
        let call = await browser.waitingScript()
        try await browser.boundary.setSigninOpen(true)
        let answer = try await call.value
        XCTAssertEqual(answer.error?.code, .ownerWheel)
        XCTAssertEqual(browser.instance.crashes, 0)
    }

    func testSigninThatOpensDuringAReadOrPictureDropsIt() async throws {
        for (cmd, args) in [
            ("read", ["mode": "text", "max_chars": 2_000_000]), ("screenshot", [:]), ("eval", ["js": "'a'.repeat(2e6)"])
        ] as [(String, [String: Any])] {
            let browser = try await fixture(nil)
            try await browser.open(html: "<script>document.write('<p>' + 'a'.repeat(1200000))</script>")
            try await browser.boundary.allowSignin(host: Self.signin)
            try signinWhileWriting(browser)
            let answer = try await browser.command(cmd, args)
            XCTAssertEqual(answer.error?.code, .ownerWheel, cmd)
            XCTAssertEqual(browser.files(), [], cmd)
        }
    }

    /// The end of a sign-in ends the page's process. That is no crash.
    func testSigninThatClosesDuringACommandAsksToRepeat() async throws {
        let browser = try await fixture()
        try await browser.boundary.allowSignin(host: Self.signin)
        let call = await browser.waitingScript()
        try await browser.boundary.setSigninOpen(true)
        try await browser.boundary.setSigninOpen(false)
        let eval = try await call.value
        // The opening ended the script's page already: which of the two it hears of
        // first is open, but neither is a crash.
        XCTAssertTrue([.ownerWheel, .failed].contains(eval.error?.code), eval.line)

        // A read is let through while one is open; the page is kept busy under it.
        await browser.shown("http://allowed.example.com/form")
        try await browser.boundary.setSigninOpen(true)
        var asked = false
        browser.host.commands.budget = { _ in
            asked = true
            return .seconds(15)
        }
        _ = browser.instance.takeDialogs()
        try await browser.run("setTimeout(() => { alert('busy'); for (;;) {} }, 0)")
        await eventually("the page is busy") { !browser.instance.takeDialogs().isEmpty }
        let read = Task { try await browser.command("read") }
        await eventually("the read began") { asked }
        for _ in 0..<50 { await Task.yield() }
        try await browser.boundary.setSigninOpen(false)
        let answer = try await read.value
        XCTAssertEqual(answer.error?.code, .failed)
        XCTAssertTrue(answer.error?.message.contains("repeat") ?? false, answer.line)
        XCTAssertEqual(browser.instance.crashes, 0)
    }

    func testPictureDuringASigninThatOpensAndCloses() async throws {
        let browser = try await fixture()
        try await browser.boundary.allowSignin(host: Self.signin)
        let boundary = try browser.boundary
        browser.host.commands.writeFile = { data, folder, name, ext in
            let closed = DispatchSemaphore(value: 0)
            Task { @MainActor in
                try? await boundary.setSigninOpen(true)
                try? await boundary.setSigninOpen(false)
                closed.signal()
            }
            closed.wait()
            return try BrowserResultFile.write(data, folder: folder, name: name, ext: ext)
        }
        let answer = try await browser.command("screenshot")
        XCTAssertEqual(answer.error?.code, .failed)
        XCTAssertTrue(answer.error?.message.contains("repeat") ?? false, answer.line)
        XCTAssertEqual(browser.files(), [])
    }

    // MARK: - login_open, login_state, cookies

    func testSigninFromOpenToCleared() async throws {
        let browser = try await fixture()
        let none = try await browser.command("login_state")
        XCTAssertEqual(none.text("state"), "none")
        XCTAssertEqual(none["ref"], .string(""))
        let opened = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        XCTAssertEqual([opened.text("host"), opened.text("ref")], ["allowed.example.com", "ask:1"])
        let second = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:2"])
        XCTAssertEqual(second.text("ref"), "ask:1")
        let open = try await browser.command("login_state")
        XCTAssertEqual(open.text("state"), "open")
        XCTAssertTrue(try browser.boundary.signinOpen)

        try await browser.instance.endSignin(.done)
        XCTAssertFalse(try browser.boundary.signinOpen)
        let other = try await browser.command("login_state", ["clear": "ask:2"])
        XCTAssertEqual(other.text("state"), "done")
        for _ in 0..<2 {
            let cleared = try await browser.command("login_state", ["clear": "ask:1"])
            XCTAssertEqual(cleared.text("state"), "none")
        }
        let outside = try await browser.command("login_open", ["host": Self.signin, "ref": "ask:3"])
        XCTAssertEqual(outside.error?.code, .outsideGrant)
        let odd = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "3"])
        XCTAssertEqual(odd.error?.code, .badArgs)
    }

    /// Each cookie alone fits the line, the two together do not. The line is a short
    /// one: each `setCookie` is a trip to WebKit's network process, and the 280 that
    /// a whole line takes needed 13 minutes on a loaded Mac.
    func testCookiesTooLargeEndTheSigninAndWriteNoFile() async throws {
        let browser = try await fixture()
        XCTAssertEqual(browser.host.commands.maxLine, BrowserWire.maxLine)
        _ = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        let jar = browser.view.configuration.websiteDataStore.httpCookieStore
        for number in 0..<2 {
            let cookie = try XCTUnwrap(BrowserCookie(
                name: "c\(number)", value: String(repeating: "a", count: 4000), domain: "allowed.example.com", path: "/", expires: -1,
                httpOnly: false, secure: false, sameSite: "Lax"
            ).http)
            await jar.setCookie(cookie)
        }
        browser.host.commands.maxLine = 6000
        let answer = try await browser.command("cookies", ["host": "allowed.example.com"])
        XCTAssertEqual(answer.error?.code, .failed)
        XCTAssertLessThan(answer.line.count, 1000)
        XCTAssertEqual(browser.files(), [])
        XCTAssertNil(browser.instance.signin)
        XCTAssertFalse(try browser.boundary.signinOpen)
    }

    // MARK: - injecting

    func testInjectingEndsWithTheEvent() async throws {
        let browser = try await fixture(nil)
        struct Broken: Error {}
        XCTAssertThrowsError(try browser.instance.inject {
            XCTAssertTrue(browser.instance.injecting)
            throw Broken()
        })
        XCTAssertFalse(browser.instance.injecting)
    }

    func testActWithoutAWindowSaysSo() async throws {
        let browser = try await fixture()
        _ = try await browser.read()
        let answer = try await browser.act("o3")
        XCTAssertEqual(answer.error?.code, .failed)
        XCTAssertFalse(browser.instance.injecting)
    }
}
